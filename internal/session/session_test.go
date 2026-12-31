package session

import (
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

func TestRunStatsAndTraces(t *testing.T) {
	st := openStore(t, filepath.Join(t.TempDir(), "a.db"))
	s := newSession(t, st)
	started := time.Now()

	// 第一次任务：有步、模型请求和工具调用，正常结束。
	if err := s.Append(llm.Message{Role: "user", Content: "one"}); err != nil {
		t.Fatal(err)
	}
	trace1, root1, err := s.StartRun()
	if err != nil {
		t.Fatal(err)
	}
	stepID, llmSpanID, toolID, errSpanID := NewSpanID(), NewSpanID(), NewSpanID(), NewSpanID()
	for _, sp := range []Span{
		{SpanID: stepID, TraceID: trace1, ParentSpanID: root1, Kind: "step", Name: "step",
			StartedAt: started, OffsetMs: 1, DurationMs: 100, Status: "ok"},
		{SpanID: llmSpanID, TraceID: trace1, ParentSpanID: stepID, Kind: "llm", Name: "m",
			StartedAt: started, OffsetMs: 2, DurationMs: 50, Status: "ok"},
		{SpanID: toolID, TraceID: trace1, ParentSpanID: stepID, Kind: "tool", Name: "read",
			StartedAt: started, OffsetMs: 60, DurationMs: 1.5, Status: "ok"},
		{SpanID: errSpanID, TraceID: trace1, ParentSpanID: stepID, Kind: "tool", Name: "read",
			StartedAt: started, OffsetMs: 70, DurationMs: 0, Status: "error"},
		{SpanID: NewSpanID(), TraceID: trace1, ParentSpanID: stepID, Kind: "tool", Name: "bash",
			StartedAt: started, OffsetMs: 10, DurationMs: 2.5, Status: "ok"},
	} {
		if err := s.AppendSpan(sp); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AppendReply(llm.Message{Role: "assistant", Content: "ok"}, Turn{
		TraceID: trace1, SpanID: llmSpanID, FinishReason: "stop", TTFT: 250 * time.Millisecond,
		Latency: 900 * time.Millisecond,
		Usage: llm.Usage{PromptTokens: 20, CompletionTokens: 4, TotalTokens: 24,
			PromptCacheHitTokens: 16, PromptCacheMissTokens: 4,
			CompletionTokensDetails: &llm.CompletionTokensDetails{ReasoningTokens: 3}, Credit: 0.25},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishRun(trace1, RunResult{
		StopReason: "end_turn", Status: "ok", StartedAt: started, RootSpanID: root1,
		Wall: 2 * time.Second, ContextBuild: 10 * time.Millisecond,
		LLM: time.Second, Tool: 5 * time.Millisecond, Approval: 20 * time.Millisecond,
	}); err != nil {
		t.Fatal(err)
	}

	stats, err := st.RunStats(s.Meta.ID, trace1)
	if err != nil {
		t.Fatal(err)
	}
	if stats.TraceID != trace1 || stats.SessionID != s.Meta.ID || stats.Model != "m" ||
		stats.StopReason != "end_turn" || stats.Status != "ok" ||
		stats.StartedAt == "" || stats.FinishedAt == "" ||
		stats.WallMs != 2000 || stats.ContextBuildMs != 10 || stats.LLMMs != 1000 ||
		stats.ToolMs != 5 || stats.ApprovalMs != 20 {
		t.Fatalf("RunStats = %+v", stats)
	}
	if len(stats.Rounds) != 1 {
		t.Fatalf("rounds = %+v", stats.Rounds)
	}
	r := stats.Rounds[0]
	if r.SpanID != llmSpanID || r.LatencyMs != 900 || r.TTFTMs != 250 ||
		r.PromptTokens != 20 || r.CompletionTokens != 4 || r.TotalTokens != 24 ||
		r.CacheHitTokens != 16 || r.CacheMissTokens != 4 || r.ReasoningTokens != 3 ||
		r.Credit != 0.25 || r.FinishReason != "stop" {
		t.Fatalf("round = %+v", r)
	}
	// 工具按首次调用顺序聚合：bash 的 offset 最小，排在 read 前。
	if len(stats.Tools) != 2 ||
		stats.Tools[0] != (ToolStats{Name: "bash", Calls: 1, Errors: 0, TotalMs: 2.5, MaxMs: 2.5}) ||
		stats.Tools[1] != (ToolStats{Name: "read", Calls: 2, Errors: 1, TotalMs: 1.5, MaxMs: 1.5}) {
		t.Fatalf("tools = %+v", stats.Tools)
	}
	// spans 按 offset 排序，根 span 的 parent 为空。
	if len(stats.Spans) != 6 {
		t.Fatalf("spans = %+v", stats.Spans)
	}
	if root := stats.Spans[0]; root.Kind != "run" || root.ParentSpanID != "" || root.OffsetMs != 0 || root.DurationMs != 2000 {
		t.Fatalf("根 span = %+v", root)
	}
	if llm := stats.Spans[2]; llm.SpanID != llmSpanID || llm.ParentSpanID != stepID || llm.DurationMs != 50 {
		t.Fatalf("llm span = %+v", llm)
	}

	// 属于别的会话或不存在、还没收尾的任务都查不到统计。
	if _, err := st.RunStats("00000000", trace1); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("别的会话: %v", err)
	}
	if _, err := st.RunStats(s.Meta.ID, strings.Repeat("0", 32)); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("不存在的任务: %v", err)
	}

	// 第二次任务：只开始没结束，统计不可用。
	if err := s.Append(llm.Message{Role: "user", Content: "two"}); err != nil {
		t.Fatal(err)
	}
	trace2, _, err := s.StartRun()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.RunStats(s.Meta.ID, trace2); !errors.Is(err, ErrRunUnfinished) {
		t.Fatalf("未结束任务: %v", err)
	}

	// 重放历史时用：用户消息 seq → 任务 ID。消息依次是 user(1)、assistant(2)、user(3)。
	traces, err := st.RunTraces(s.Meta.ID)
	if err != nil || len(traces) != 2 || traces[1] != trace1 || traces[3] != trace2 {
		t.Fatalf("RunTraces = %v, %v", traces, err)
	}
}

func TestLoadUnknownSession(t *testing.T) {
	st := openStore(t, filepath.Join(t.TempDir(), "a.db"))
	if _, err := st.Load("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestReasoningContentAndModelParamsRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	st := openStore(t, path)
	params := llm.ModelParams{Thinking: "enabled", Effort: "high"}
	s, err := st.Create(Meta{Title: "t", Model: "deepseek/deepseek-v4-pro", ModelParams: params,
		CWD: "/w", SystemPrompt: "sys"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(llm.Message{Role: "user", Content: "问"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendReply(llm.Message{Role: "assistant", Content: "答", ReasoningContent: "先想再答"}, Turn{}); err != nil {
		t.Fatal(err)
	}
	st.Close()

	st = openStore(t, path)
	got, err := st.Load(s.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Meta.Model != "deepseek/deepseek-v4-pro" || got.Meta.ModelParams != params {
		t.Fatalf("model 快照 = %q %+v", got.Meta.Model, got.Meta.ModelParams)
	}
	if got.Messages[0].ReasoningContent != "" || got.Messages[1].ReasoningContent != "先想再答" {
		t.Fatalf("reasoning_content 未恢复: %+v", got.Messages)
	}

	// 切换模型后落库，重新打开沿用新快照。
	if err := got.UpdateModel("copilot/m", llm.ModelParams{}); err != nil {
		t.Fatal(err)
	}
	var modelParams sql.NullString
	if err := st.db.QueryRow("SELECT model_params FROM sessions WHERE id = ?", got.Meta.ID).Scan(&modelParams); err != nil || modelParams.Valid {
		t.Fatalf("没有参数时应存 NULL: %v %v", modelParams, err)
	}
	st.Close()

	st = openStore(t, path)
	defer st.Close()
	again, err := st.Load(s.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.Meta.Model != "copilot/m" || !again.Meta.ModelParams.IsZero() {
		t.Fatalf("UpdateModel 未生效: %q %+v", again.Meta.Model, again.Meta.ModelParams)
	}

	// 还没落库的新会话也能切换，首次保存时写入新快照。
	fresh, err := st.Create(Meta{Title: "t", Model: "copilot/m", CWD: "/w", SystemPrompt: "sys"})
	if err != nil {
		t.Fatal(err)
	}
	if err := fresh.UpdateModel("deepseek/deepseek-v4-pro", params); err != nil {
		t.Fatal(err)
	}
	if err := fresh.Append(llm.Message{Role: "user", Content: "hi"}); err != nil {
		t.Fatal(err)
	}
	saved, err := st.Load(fresh.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Meta.Model != "deepseek/deepseek-v4-pro" || saved.Meta.ModelParams != params {
		t.Fatalf("首次保存没有写入新快照: %q %+v", saved.Meta.Model, saved.Meta.ModelParams)
	}
}

func TestOpenStoreRejectsOldSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// 改造前的表结构：sessions 没有 model_params，messages 没有 reasoning_content。
	if _, err := db.Exec(`
		CREATE TABLE sessions (id TEXT PRIMARY KEY, title TEXT NOT NULL, model TEXT NOT NULL,
			cwd TEXT NOT NULL, system_prompt TEXT NOT NULL, created_at TEXT NOT NULL);
		CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT NOT NULL, seq INTEGER NOT NULL,
			role TEXT NOT NULL, content TEXT NOT NULL, tool_calls TEXT, tool_call_id TEXT,
			created_at TEXT NOT NULL, UNIQUE (session_id, seq));`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	st, err := OpenStore(path)
	if err == nil {
		st.Close()
		t.Fatal("旧库应报错")
	}
	if !strings.Contains(err.Error(), "会话库结构已更新") || !strings.Contains(err.Error(), path) {
		t.Fatalf("报错应提示删库路径: %v", err)
	}
}
