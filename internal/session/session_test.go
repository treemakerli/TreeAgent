package session

import (
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/treemakerli/TreeAgent/internal/llm"
)

func openStore(t *testing.T, path string) *Store {
	t.Helper()
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func newSession(t *testing.T, st *Store) *Session {
	t.Helper()
	s, err := st.Create(Meta{Title: "t", Model: "m", CWD: "/w", SystemPrompt: "sys"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestReopenRestoresSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "含 空格?#%.db")
	st := openStore(t, path)
	s := newSession(t, st)

	call := llm.ToolCall{ID: "c1", Type: "function", Function: llm.FunctionCall{Name: "read", Arguments: "{}"}}
	for _, err := range []error{
		s.Append(llm.Message{Role: "user", Content: "你好\n'); DROP TABLE messages; --"}),
		s.AppendReply(llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{call}},
			Turn{FinishReason: "tool_calls", Usage: llm.Usage{
				PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10,
				PromptCacheHitTokens: 4, PromptCacheMissTokens: 3,
			}, Latency: time.Second}),
		s.AppendToolResult(ToolRun{Call: call, Output: "ok", Duration: 5 * time.Millisecond}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	st = openStore(t, path)
	got, err := st.Load(s.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Messages, s.Messages) || !reflect.DeepEqual(got.Meta, s.Meta) {
		t.Fatalf("恢复结果不一致:\n%+v\n%+v", got, s)
	}
	if metas, err := st.List(); err != nil || len(metas) != 1 {
		t.Fatalf("List = %v, %v", metas, err)
	}

	// 两张记录表都应指向那条 assistant 消息。
	var name, role string
	var tokens, duration, hit, miss int
	var apiTrace, apiSpan, toolTrace, toolSpan sql.NullString
	err = st.db.QueryRow(`
		SELECT m.role, c.name, c.duration_ms, a.total_tokens, a.cache_hit_tokens, a.cache_miss_tokens,
		       a.trace_id, a.span_id, c.trace_id, c.span_id
		FROM messages m JOIN tool_calls c ON c.message_id = m.id JOIN api_turns a ON a.message_id = m.id`,
	).Scan(&role, &name, &duration, &tokens, &hit, &miss, &apiTrace, &apiSpan, &toolTrace, &toolSpan)
	if err != nil || role != "assistant" || name != "read" || duration != 5 || tokens != 10 || hit != 4 || miss != 3 {
		t.Fatalf("%s %s %d %d %d %d %v", role, name, duration, tokens, hit, miss, err)
	}
	if apiTrace.Valid || apiSpan.Valid || toolTrace.Valid || toolSpan.Valid {
		t.Fatalf("没有关联任务时应存 NULL: %v %v %v %v", apiTrace, apiSpan, toolTrace, toolSpan)
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("数据库权限应为 0600: %v %v", info, err)
	}
}

func TestFailedWriteLeavesNothing(t *testing.T) {
	st := openStore(t, filepath.Join(t.TempDir(), "a.db"))
	s := newSession(t, st)
	if _, err := st.db.Exec("DROP TABLE api_turns"); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendReply(llm.Message{Role: "assistant", Content: "x"}, Turn{}); err == nil {
		t.Fatal("应报错")
	}
	var rows int
	if err := st.db.QueryRow("SELECT (SELECT COUNT(*) FROM sessions) + (SELECT COUNT(*) FROM messages)").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || len(s.Messages) != 0 {
		t.Fatalf("留下了写到一半的数据: 数据库 %d 条，内存 %d 条", rows, len(s.Messages))
	}
}

func TestConcurrentProcessesCanWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	var wg sync.WaitGroup
	for range 4 {
		s := newSession(t, openStore(t, path)) // 各自打开数据库，相当于多个进程
		wg.Go(func() {
			for range 25 {
				if err := s.Append(llm.Message{Role: "user", Content: "x"}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestLockAlternatesBetweenProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	a := newSession(t, openStore(t, path))
	unlock, err := a.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Append(llm.Message{Role: "user", Content: "1"}); err != nil {
		t.Fatal(err)
	}

	b, err := openStore(t, path).Load(a.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Lock(); !errors.Is(err, ErrBusy) {
		t.Fatalf("另一边执行期间应拒绝: %v", err)
	}
	if err := a.Append(llm.Message{Role: "assistant", Content: "2"}); err != nil {
		t.Fatal(err)
	}
	unlock()

	// b 打开得早，加锁后应能看到 a 后来写的消息。
	unlock, err = b.Lock()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if len(b.Messages) != 2 {
		t.Fatalf("加锁后没有读到最新历史: %+v", b.Messages)
	}
}

func TestRunAndSpansPersist(t *testing.T) {
	st := openStore(t, filepath.Join(t.TempDir(), "a.db"))
	s := newSession(t, st)
	if err := s.Append(llm.Message{Role: "user", Content: "go"}); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	traceID, rootSpanID, err := s.StartRun()
	if err != nil {
		t.Fatal(err)
	}
	if !isHex(traceID, 32) || !isHex(rootSpanID, 16) || traceID == rootSpanID {
		t.Fatalf("ID 格式不对: trace=%q root=%q", traceID, rootSpanID)
	}

	stepID, llmSpanID, toolSpanID := NewSpanID(), NewSpanID(), NewSpanID()
	for _, sp := range []Span{
		{SpanID: stepID, TraceID: traceID, ParentSpanID: rootSpanID, Kind: "step", Name: "step",
			StartedAt: started, OffsetMs: 1.5, DurationMs: 90, Status: "ok"},
		{SpanID: llmSpanID, TraceID: traceID, ParentSpanID: stepID, Kind: "llm", Name: "m",
			StartedAt: started, OffsetMs: 2, DurationMs: 50, Status: "ok"},
		{SpanID: toolSpanID, TraceID: traceID, ParentSpanID: stepID, Kind: "tool", Name: "read",
			StartedAt: started, OffsetMs: 60, DurationMs: 0, Status: "error"},
	} {
		if err := s.AppendSpan(sp); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.AppendReply(llm.Message{Role: "assistant", Content: "ok"}, Turn{
		TraceID: traceID, SpanID: llmSpanID, FinishReason: "stop", TTFT: 250 * time.Millisecond,
		Usage: llm.Usage{PromptTokens: 20, CompletionTokens: 4, TotalTokens: 24,
			PromptCacheHitTokens: 16, PromptCacheMissTokens: 4,
			CompletionTokensDetails: &llm.CompletionTokensDetails{ReasoningTokens: 3}, Credit: 0.25},
	}); err != nil {
		t.Fatal(err)
	}
	call := llm.ToolCall{ID: "c2", Type: "function", Function: llm.FunctionCall{Name: "read", Arguments: "{}"}}
	if err := s.AppendToolResult(ToolRun{TraceID: traceID, SpanID: toolSpanID, Call: call, Output: "ok", Duration: time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRun(traceID, RunResult{
		StopReason: "end_turn", Status: "ok", StartedAt: started, RootSpanID: rootSpanID,
		Wall: 2 * time.Second, ContextBuild: 10 * time.Millisecond,
		LLM: time.Second, Tool: 5 * time.Millisecond, Approval: 20 * time.Millisecond,
	}); err != nil {
		t.Fatal(err)
	}

	// api_turns 和 tool_calls 都指向所属任务和对应的 span。
	var apiTrace, apiSpan, toolTrace, toolSpan string
	var hit, miss, reasoning, ttft int
	var credit float64
	if err := st.db.QueryRow(`SELECT trace_id, span_id, cache_hit_tokens, cache_miss_tokens,
		reasoning_tokens, credit, ttft_ms FROM api_turns WHERE session_id = ? ORDER BY id DESC LIMIT 1`, s.Meta.ID).
		Scan(&apiTrace, &apiSpan, &hit, &miss, &reasoning, &credit, &ttft); err != nil {
		t.Fatal(err)
	}
	if apiTrace != traceID || apiSpan != llmSpanID || hit != 16 || miss != 4 || reasoning != 3 || credit != 0.25 || ttft != 250 {
		t.Fatalf("api_turns = trace %q span %q hit %d miss %d reasoning %d credit %v ttft %d",
			apiTrace, apiSpan, hit, miss, reasoning, credit, ttft)
	}
	if err := st.db.QueryRow(`SELECT trace_id, span_id FROM tool_calls WHERE session_id = ? ORDER BY id DESC LIMIT 1`, s.Meta.ID).
		Scan(&toolTrace, &toolSpan); err != nil || toolTrace != traceID || toolSpan != toolSpanID {
		t.Fatalf("tool_calls = %q %q %v", toolTrace, toolSpan, err)
	}

	// runs 以 trace_id 为主键，FinishRun 补上收尾统计。
	var stop string
	var finished sql.NullString
	var wall, contextMs, llmMs, toolMs, approvalMs int
	if err := st.db.QueryRow(`SELECT stop_reason, finished_at, wall_ms, context_build_ms, llm_ms, tool_ms, approval_ms
		FROM runs WHERE trace_id = ?`, traceID).Scan(&stop, &finished, &wall, &contextMs, &llmMs, &toolMs, &approvalMs); err != nil {
		t.Fatal(err)
	}
	if stop != "end_turn" || !finished.Valid || wall != 2000 || contextMs != 10 || llmMs != 1000 || toolMs != 5 || approvalMs != 20 {
		t.Fatalf("runs = stop %q finished %v wall %d context %d llm %d tool %d approval %d",
			stop, finished, wall, contextMs, llmMs, toolMs, approvalMs)
	}

	// spans：根 span 由 FinishRun 写入，parent 为 NULL，offset 为 0；其余 span 挂在根或 step 下。
	var spans int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM spans WHERE trace_id = ?`, traceID).Scan(&spans); err != nil || spans != 4 {
		t.Fatalf("spans 数量 = %d, %v", spans, err)
	}
	var parent sql.NullString
	var kind, name, status string
	var offsetMs, durationMs float64
	if err := st.db.QueryRow(`SELECT parent_span_id, kind, name, offset_ms, duration_ms, status
		FROM spans WHERE span_id = ?`, rootSpanID).Scan(&parent, &kind, &name, &offsetMs, &durationMs, &status); err != nil {
		t.Fatal(err)
	}
	if parent.Valid || kind != "run" || name != "run" || offsetMs != 0 || durationMs != 2000 || status != "ok" {
		t.Fatalf("根 span = parent %v kind %q name %q offset %v duration %v status %q",
			parent, kind, name, offsetMs, durationMs, status)
	}
	if err := st.db.QueryRow(`SELECT parent_span_id, offset_ms, duration_ms, status FROM spans WHERE span_id = ?`, llmSpanID).
		Scan(&parent, &offsetMs, &durationMs, &status); err != nil {
		t.Fatal(err)
	}
	if parent.String != stepID || offsetMs != 2 || durationMs != 50 || status != "ok" {
		t.Fatalf("llm span = parent %v offset %v duration %v status %q", parent, offsetMs, durationMs, status)
	}
	if err := st.db.QueryRow(`SELECT parent_span_id, duration_ms, status FROM spans WHERE span_id = ?`, toolSpanID).
		Scan(&parent, &durationMs, &status); err != nil {
		t.Fatal(err)
	}
	if parent.String != stepID || durationMs != 0 || status != "error" {
		t.Fatalf("tool span = parent %v duration %v status %q", parent, durationMs, status)
	}

	// 删掉任务会级联删掉它的 spans。
	if _, err := st.db.Exec(`DELETE FROM runs WHERE trace_id = ?`, traceID); err != nil {
		t.Fatal(err)
	}
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM spans`).Scan(&spans); err != nil || spans != 0 {
		t.Fatalf("级联删除后 spans = %d, %v", spans, err)
	}
}

func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func TestLoadUnknownSession(t *testing.T) {
	st := openStore(t, filepath.Join(t.TempDir(), "a.db"))
	if _, err := st.Load("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}
