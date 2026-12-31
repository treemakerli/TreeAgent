package agent

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treemakerli/TreeAgent/internal/llm"
	"github.com/treemakerli/TreeAgent/internal/session"
)

// scripted 按顺序返回预设回复，并记录每次收到的请求。
type scripted struct {
	replies  []llm.Message
	requests []llm.Request
	finish   string
	usage    []llm.Usage     // 为空或超出长度时每轮固定 10 tokens
	ttft     []time.Duration // 为空或超出长度时首包耗时为 0
}

func (c *scripted) Chat(_ context.Context, req llm.Request, _ func(string)) (llm.Response, error) {
	c.requests = append(c.requests, req)
	if len(c.requests) > len(c.replies) {
		return llm.Response{}, errors.New("脚本已用完")
	}
	i := len(c.requests) - 1
	usage := llm.Usage{TotalTokens: 10}
	if i < len(c.usage) {
		usage = c.usage[i]
	}
	ttft := time.Duration(0)
	if i < len(c.ttft) {
		ttft = c.ttft[i]
	}
	return llm.Response{Message: c.replies[i], FinishReason: c.finish, Usage: usage, TTFT: ttft}, nil
}

func call(id, name, args string) llm.ToolCall {
	return llm.ToolCall{ID: id, Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args}}
}

func assistant(text string, calls ...llm.ToolCall) llm.Message {
	return llm.Message{Role: "assistant", Content: text, ToolCalls: calls}
}

func newSession(t *testing.T) *session.Session {
	s, _ := newSessionAndPath(t)
	return s
}

func newSessionAndPath(t *testing.T) (*session.Session, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	store, err := session.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	s, err := store.Create(session.Meta{Model: "m", CWD: t.TempDir(), SystemPrompt: "sys"})
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func allow(context.Context, llm.ToolCall) bool { return true }

func TestLoopFeedsToolResultsBack(t *testing.T) {
	s := newSession(t)
	c := &scripted{replies: []llm.Message{
		assistant("", call("w", "write", `{"path":"a.txt","content":"hi"}`), call("r", "read", `{"path":"a.txt"}`)),
		assistant("完成"),
	}}
	out, err := (&Agent{Client: c, MaxSteps: 5, Hooks: Hooks{Approve: allow}}).Run(context.Background(), s, "go")
	if err != nil || out.Stop != EndTurn || out.Steps != 2 || out.ToolCalls != 2 || out.Tokens != 20 {
		t.Fatalf("out=%+v err=%v", out, err)
	}

	second := c.requests[1].Messages
	var roles []string
	for _, m := range second {
		roles = append(roles, m.Role)
	}
	if got := strings.Join(roles, ","); got != "system,user,assistant,tool,tool" {
		t.Fatalf("roles = %s", got)
	}
	if last := second[4]; last.ToolCallID != "r" || last.Content != "1: hi\n" {
		t.Fatalf("%+v", last)
	}
}

func TestRunUsageTimingAndPersistence(t *testing.T) {
	s, path := newSessionAndPath(t)
	c := &scripted{
		replies: []llm.Message{
			assistant("", call("w", "write", `{"path":"a.txt","content":"hi"}`)),
			assistant("完成"),
		},
		usage: []llm.Usage{
			{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110, PromptCacheMissTokens: 100,
				CompletionTokensDetails: &llm.CompletionTokensDetails{ReasoningTokens: 4}, Credit: 0.01},
			{PromptTokens: 200, CompletionTokens: 20, TotalTokens: 220,
				PromptCacheHitTokens: 128, PromptCacheMissTokens: 72, CompletionThinkingTokens: 6, Credit: 0.02},
		},
		ttft: []time.Duration{30 * time.Millisecond, 50 * time.Millisecond},
	}
	a := &Agent{Client: c, MaxSteps: 5, Hooks: Hooks{Approve: func(context.Context, llm.ToolCall) bool {
		time.Sleep(20 * time.Millisecond)
		return true
	}}}
	out, err := a.Run(context.Background(), s, "go")
	if err != nil || out.Stop != EndTurn {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if out.ReasoningTokens != 10 || math.Abs(out.Credit-0.03) > 1e-9 {
		t.Fatalf("reasoning=%d credit=%v", out.ReasoningTokens, out.Credit)
	}
	if out.TTFT != 80*time.Millisecond || out.AvgTTFT() != 40*time.Millisecond {
		t.Fatalf("ttft=%v avg=%v", out.TTFT, out.AvgTTFT())
	}
	if out.Timing.Wall <= 0 || out.Timing.LLM <= 0 || out.Timing.Tool <= 0 || out.Timing.ContextBuild <= 0 {
		t.Fatalf("timing 不完整: %+v", out.Timing)
	}
	if out.Timing.Approval < 15*time.Millisecond {
		t.Fatalf("等待确认应计入 approval: %+v", out.Timing)
	}
	if out.Overhead() < 0 || out.Overhead() > out.Timing.Wall {
		t.Fatalf("overhead=%v wall=%v", out.Overhead(), out.Timing.Wall)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var traceID, stop string
	var wallMs, approvalMs int64
	var finishedAt sql.NullString
	if err := db.QueryRow(`SELECT trace_id, stop_reason, finished_at, wall_ms, approval_ms FROM runs`).
		Scan(&traceID, &stop, &finishedAt, &wallMs, &approvalMs); err != nil {
		t.Fatal(err)
	}
	if traceID != out.TraceID || stop != "end_turn" || !finishedAt.Valid || approvalMs < 15 || wallMs < approvalMs {
		t.Fatalf("runs 记录不对: trace=%q stop=%q finished=%v wall=%d approval=%d", traceID, stop, finishedAt, wallMs, approvalMs)
	}

	var turns, tools int
	if err := db.QueryRow(`SELECT COUNT(*) FROM api_turns WHERE trace_id = ?`, out.TraceID).Scan(&turns); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM tool_calls WHERE trace_id = ?`, out.TraceID).Scan(&tools); err != nil {
		t.Fatal(err)
	}
	if turns != 2 || tools != 1 {
		t.Fatalf("run 关联的轮次 %d、工具 %d", turns, tools)
	}
	var ttftMs, reasoning int
	var credit float64
	if err := db.QueryRow(`SELECT ttft_ms, reasoning_tokens, credit FROM api_turns WHERE trace_id = ? ORDER BY id LIMIT 1`, out.TraceID).
		Scan(&ttftMs, &reasoning, &credit); err != nil {
		t.Fatal(err)
	}
	if ttftMs != 30 || reasoning != 4 || math.Abs(credit-0.01) > 1e-9 {
		t.Fatalf("第一轮落库: ttft=%d reasoning=%d credit=%v", ttftMs, reasoning, credit)
	}
}

// spanRow 是从 spans 表读出来的一行。
type spanRow struct {
	ID       string
	Parent   sql.NullString
	Kind     string
	Name     string
	Offset   float64
	Duration float64
	Status   string
}

func spansOf(t *testing.T, db *sql.DB, traceID string) []spanRow {
	t.Helper()
	rows, err := db.Query(`SELECT span_id, parent_span_id, kind, name, offset_ms, duration_ms, status
		FROM spans WHERE trace_id = ? ORDER BY offset_ms, id`, traceID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var spans []spanRow
	for rows.Next() {
		var s spanRow
		if err := rows.Scan(&s.ID, &s.Parent, &s.Kind, &s.Name, &s.Offset, &s.Duration, &s.Status); err != nil {
			t.Fatal(err)
		}
		spans = append(spans, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return spans
}

func isHexID(s string, n int) bool {
	if len(s) != n {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func TestRunSpansHierarchy(t *testing.T) {
	s, path := newSessionAndPath(t)
	c := &scripted{replies: []llm.Message{
		assistant("", call("w", "write", `{"path":"a.txt","content":"hi"}`), call("r", "read", `{"path":"a.txt"}`)),
		assistant("完成"),
	}}
	a := &Agent{Client: c, MaxSteps: 5, Hooks: Hooks{Approve: func(context.Context, llm.ToolCall) bool {
		time.Sleep(20 * time.Millisecond)
		return true
	}}}
	out, err := a.Run(context.Background(), s, "go")
	if err != nil || out.Stop != EndTurn {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if !isHexID(out.TraceID, 32) {
		t.Fatalf("traceId = %q", out.TraceID)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	spans := spansOf(t, db, out.TraceID)

	counts := map[string]int{}
	byID := map[string]spanRow{}
	var root spanRow
	for _, sp := range spans {
		counts[sp.Kind]++
		byID[sp.ID] = sp
		if sp.Kind == "run" {
			root = sp
		}
		if !isHexID(sp.ID, 16) {
			t.Fatalf("span_id 格式不对: %+v", sp)
		}
	}
	// 初始 context_build 一次，每轮各一个 step、context_build 和 llm；step 1 有一次确认和两次工具调用。
	for kind, want := range map[string]int{"run": 1, "step": 2, "context_build": 3, "llm": 2, "approval": 1, "tool": 2} {
		if counts[kind] != want {
			t.Fatalf("%s span 数量 = %d，期望 %d: %+v", kind, counts[kind], want, spans)
		}
	}
	if root.Parent.Valid || root.Offset != 0 || root.Status != "ok" {
		t.Fatalf("根 span = %+v", root)
	}

	// step 挂在根下，其余 span 挂在某个 step 下，且不超出上层 span 的时间范围。
	steps := map[string]bool{}
	for _, sp := range spans {
		if sp.Kind == "step" {
			steps[sp.ID] = true
			if sp.Parent.String != root.ID {
				t.Fatalf("step 的 parent = %v", sp.Parent)
			}
		}
	}
	for _, sp := range spans {
		if sp.Kind == "run" {
			continue
		}
		if sp.Kind != "step" && !steps[sp.Parent.String] {
			// 初始的 context_build 直接挂在根 span 下，其余都挂在某个 step 下。
			if sp.Kind != "context_build" || sp.Parent.String != root.ID {
				t.Fatalf("%s span 的 parent %v 不是 step: %+v", sp.Kind, sp.Parent, sp)
			}
		}
		parent, ok := byID[sp.Parent.String]
		if !ok {
			t.Fatalf("%s span 的 parent %q 不存在", sp.Kind, sp.Parent.String)
		}
		if sp.Offset < parent.Offset-0.001 || sp.Offset+sp.Duration > parent.Offset+parent.Duration+0.01 {
			t.Fatalf("%s span 超出 parent 的范围: %+v, parent %+v", sp.Kind, sp, parent)
		}
	}

	for _, sp := range spans {
		switch sp.Kind {
		case "llm":
			if sp.Name != "m" || sp.Status != "ok" || sp.Duration <= 0 {
				t.Fatalf("llm span = %+v", sp)
			}
		case "approval":
			if sp.Name != "write" || sp.Status != "ok" || sp.Duration < 20 {
				t.Fatalf("approval span = %+v", sp)
			}
		case "tool":
			if (sp.Name != "write" && sp.Name != "read") || sp.Status != "ok" {
				t.Fatalf("tool span = %+v", sp)
			}
		}
	}

	// api_turns 指向 llm span，tool_calls 指向 tool span。
	spanIDs := func(query string) []string {
		rows, err := db.Query(query, out.TraceID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if ids := spanIDs(`SELECT span_id FROM api_turns WHERE trace_id = ? ORDER BY id`); len(ids) != 2 ||
		byID[ids[0]].Kind != "llm" || byID[ids[1]].Kind != "llm" || ids[0] == ids[1] {
		t.Fatalf("api_turns.span_id = %v", ids)
	}
	if ids := spanIDs(`SELECT span_id FROM tool_calls WHERE trace_id = ? ORDER BY id`); len(ids) != 2 ||
		byID[ids[0]].Kind != "tool" || byID[ids[1]].Kind != "tool" || ids[0] == ids[1] {
		t.Fatalf("tool_calls.span_id = %v", ids)
	}
}

func TestCancelledRunRecordsSpanStatus(t *testing.T) {
	s, path := newSessionAndPath(t)
	ctx, cancel := context.WithCancel(context.Background())
	out, err := (&Agent{Client: cancelling{cancel}, MaxSteps: 5}).Run(ctx, s, "go")
	if err != nil || out.Stop != Cancelled {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	statuses := map[string]string{}
	for _, sp := range spansOf(t, db, out.TraceID) {
		statuses[sp.Kind] = sp.Status
	}
	if statuses["run"] != "cancelled" || statuses["step"] != "cancelled" || statuses["llm"] != "cancelled" || statuses["context_build"] != "ok" {
		t.Fatalf("statuses = %v", statuses)
	}
}

func TestFailedRunIsStillRecorded(t *testing.T) {
	s, path := newSessionAndPath(t)
	out, err := (&Agent{Client: &scripted{}, MaxSteps: 5}).Run(context.Background(), s, "go")
	if err == nil {
		t.Fatal("应报错")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var traceID, stop string
	var finishedAt sql.NullString
	if err := db.QueryRow(`SELECT trace_id, stop_reason, finished_at FROM runs`).
		Scan(&traceID, &stop, &finishedAt); err != nil {
		t.Fatal(err)
	}
	if traceID != out.TraceID || stop != "error" || !finishedAt.Valid {
		t.Fatalf("trace=%q stop=%q finished=%v", traceID, stop, finishedAt)
	}
	// 故障时根、step、llm 三个 span 都是 error。
	statuses := map[string]string{}
	for _, sp := range spansOf(t, db, out.TraceID) {
		statuses[sp.Kind] = sp.Status
	}
	if statuses["run"] != "error" || statuses["step"] != "error" || statuses["llm"] != "error" || statuses["context_build"] != "ok" {
		t.Fatalf("statuses = %v", statuses)
	}
}

func TestSideEffectsNeedApproval(t *testing.T) {
	s, path := newSessionAndPath(t)
	c := &scripted{replies: []llm.Message{
		assistant("", call("w", "write", `{"path":"a.txt","content":"hi"}`)), assistant("好"),
	}}
	out, err := (&Agent{Client: c, MaxSteps: 5}).Run(context.Background(), s, "go")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Meta.CWD, "a.txt")); !os.IsNotExist(err) {
		t.Fatal("未批准的写入被执行了")
	}
	if got := s.Messages[2].Content; !strings.Contains(got, "declined") {
		t.Fatalf("%q", got)
	}
	// 被拒绝的工具没有执行：tool span 耗时为 0，approval 和 tool 都是 error。
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, sp := range spansOf(t, db, out.TraceID) {
		if (sp.Kind == "approval" || sp.Kind == "tool") && sp.Status != "error" {
			t.Fatalf("被拒绝调用的 %s span = %+v", sp.Kind, sp)
		}
		if sp.Kind == "tool" && sp.Duration != 0 {
			t.Fatalf("未执行的 tool span 耗时应为 0: %+v", sp)
		}
	}
}

func TestInvalidArgsDoNotPoisonHistory(t *testing.T) {
	s := newSession(t)
	c := &scripted{replies: []llm.Message{assistant("", call("x", "read", `{"path":`)), assistant("好")}}
	if _, err := (&Agent{Client: c, MaxSteps: 5}).Run(context.Background(), s, "go"); err != nil {
		t.Fatal(err)
	}
	if got := s.Messages[1].ToolCalls[0].Function.Arguments; got != "{}" {
		t.Fatalf("历史里仍有坏参数: %q", got)
	}
	if !strings.Contains(s.Messages[2].Content, "not valid JSON") {
		t.Fatalf("%q", s.Messages[2].Content)
	}
}

func TestUsageAccumulatesAcrossSteps(t *testing.T) {
	s := newSession(t)
	c := &scripted{
		replies: []llm.Message{
			assistant("", call("r", "read", `{"path":"."}`)),
			assistant("完成"),
		},
		usage: []llm.Usage{
			{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110, PromptCacheHitTokens: 0, PromptCacheMissTokens: 100},
			{PromptTokens: 200, CompletionTokens: 20, TotalTokens: 220, PromptCacheHitTokens: 128, PromptTokensDetails: &llm.PromptTokensDetails{CachedTokens: 128}},
		},
	}
	out, err := (&Agent{Client: c, MaxSteps: 5}).Run(context.Background(), s, "go")
	if err != nil || out.Stop != EndTurn {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if out.Steps != 2 || out.ToolCalls != 1 || out.Tokens != 330 || out.Stop != EndTurn ||
		out.PromptTokens != 300 || out.CompletionTokens != 30 || out.CacheHitTokens != 128 || out.CacheMissTokens != 172 {
		t.Fatalf("out = %+v", out)
	}
	if out.Timing.Wall <= 0 {
		t.Fatalf("应记录任务耗时: %+v", out.Timing)
	}
}

func TestMaxStepsIsReported(t *testing.T) {
	s := newSession(t)
	again := assistant("", call("r", "read", `{"path":"."}`))
	out, err := (&Agent{Client: &scripted{replies: []llm.Message{again, again}}, MaxSteps: 2}).Run(context.Background(), s, "go")
	if err != nil || out.Stop != MaxSteps {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestInterruptAndCrashLeaveUsableHistory(t *testing.T) {
	s := newSession(t)
	ctx, cancel := context.WithCancel(context.Background())
	a := &Agent{MaxSteps: 5, Client: &scripted{replies: []llm.Message{
		assistant("", call("a", "write", `{"path":"a","content":""}`), call("b", "read", `{"path":"."}`)),
	}}}
	a.Hooks.Approve = func(context.Context, llm.ToolCall) bool { cancel(); return false }
	if out, err := a.Run(ctx, s, "go"); err != nil || out.Stop != Cancelled {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if len(s.Messages) != 4 {
		t.Fatalf("每个调用都应有结果: %+v", s.Messages)
	}

	// 只保存了调用、没有保存结果，相当于执行期间进程崩溃。
	crashed := assistant("", call("c", "read", `{"path":"."}`))
	if err := s.AppendReply(crashed, session.Turn{}); err != nil {
		t.Fatal(err)
	}
	a.Client = &scripted{replies: []llm.Message{assistant("继续")}}
	if _, err := a.Run(context.Background(), s, "继续"); err != nil {
		t.Fatal(err)
	}
	if m := s.Messages[5]; m.Role != "tool" || m.ToolCallID != "c" {
		t.Fatalf("没有补上缺失的结果: %+v", m)
	}
}

// cancelling 模拟请求模型期间用户中断。
type cancelling struct{ cancel context.CancelFunc }

func (c cancelling) Chat(ctx context.Context, _ llm.Request, _ func(string)) (llm.Response, error) {
	c.cancel()
	return llm.Response{}, ctx.Err()
}

func TestReasoningContentIsReplayedAcrossSteps(t *testing.T) {
	s := newSession(t)
	thinking := assistant("", call("r", "read", `{"path":"."}`))
	thinking.ReasoningContent = "先看一下目录"
	c := &scripted{replies: []llm.Message{thinking, assistant("完成")}}
	out, err := (&Agent{Client: c, MaxSteps: 5}).Run(context.Background(), s, "go")
	if err != nil || out.Stop != EndTurn {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	// 第一步的请求里还没有推理内容，第二步必须原样带上历史 assistant 的 reasoning_content。
	if got := c.requests[0].Messages[1].ReasoningContent; got != "" {
		t.Fatalf("第一步不该有 reasoning_content: %q", got)
	}
	second := c.requests[1].Messages
	if second[2].Role != "assistant" || second[2].ReasoningContent != "先看一下目录" {
		t.Fatalf("第二步没有回传 reasoning_content: %+v", second[2])
	}
	if s.Messages[1].ReasoningContent != "先看一下目录" {
		t.Fatalf("内存历史里没有保存 reasoning_content: %+v", s.Messages[1])
	}
}

func TestRequestUsesModelSnapshotAndParams(t *testing.T) {
	s, path := newSessionAndPath(t)
	s.Meta.Model = "deepseek/deepseek-v4-pro"
	s.Meta.ModelParams = llm.ModelParams{Thinking: "enabled", Effort: "high"}
	c := &scripted{replies: []llm.Message{assistant("好")}}
	out, err := (&Agent{Client: c, MaxSteps: 3}).Run(context.Background(), s, "go")
	if err != nil || out.Stop != EndTurn {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	req := c.requests[0]
	if req.Provider != "deepseek" || req.Model != "deepseek-v4-pro" ||
		req.Thinking == nil || req.Thinking.Type != "enabled" || req.ReasoningEffort != "high" {
		t.Fatalf("请求没按快照构造: %+v", req)
	}

	// llm span 的名字用整个快照，方便看历史时区分模型。
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var names []string
	for _, sp := range spansOf(t, db, out.TraceID) {
		if sp.Kind == "llm" {
			names = append(names, sp.Name)
		}
	}
	if len(names) != 1 || names[0] != "deepseek/deepseek-v4-pro" {
		t.Fatalf("llm span 名字 = %v", names)
	}
}

func TestRequestOmitsDefaultParams(t *testing.T) {
	s := newSession(t)
	s.Meta.Model = "copilot/deepseek-v4.1-flash-ioa"
	c := &scripted{replies: []llm.Message{assistant("好")}}
	if _, err := (&Agent{Client: c, MaxSteps: 3}).Run(context.Background(), s, "go"); err != nil {
		t.Fatal(err)
	}
	req := c.requests[0]
	if req.Provider != "copilot" || req.Model != "deepseek-v4.1-flash-ioa" ||
		req.Thinking != nil || req.ReasoningEffort != "" {
		t.Fatalf("没配置参数时不该发 thinking/effort: %+v", req)
	}

	// thinking=disabled 时不发 reasoning_effort。
	params := llm.ModelParams{Thinking: "disabled", Effort: "high"}
	thinking, effort := params.RequestOptions()
	if thinking == nil || thinking.Type != "disabled" || effort != "" {
		t.Fatalf("thinking=%+v effort=%q", thinking, effort)
	}
}

func TestStopReasons(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	if out, err := (&Agent{Client: cancelling{cancel}, MaxSteps: 5}).Run(ctx, newSession(t), "go"); err != nil || out.Stop != Cancelled {
		t.Fatalf("中断: out=%+v err=%v", out, err)
	}

	c := &scripted{replies: []llm.Message{assistant("说到一半")}, finish: "length"}
	if out, err := (&Agent{Client: c, MaxSteps: 5}).Run(context.Background(), newSession(t), "go"); err != nil || out.Stop != MaxTokens {
		t.Fatalf("截断: out=%+v err=%v", out, err)
	}

	if out, err := (&Agent{Client: &scripted{}, MaxSteps: 5}).Run(context.Background(), newSession(t), "go"); err == nil || out.Stop != "" {
		t.Fatalf("故障: out=%+v err=%v", out, err)
	}
}
