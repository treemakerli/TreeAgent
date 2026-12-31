package agent

import (
	"context"
	"database/sql"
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
	var runID, wallMs, approvalMs int64
	var stop string
	var finishedAt sql.NullString
	if err := db.QueryRow(`SELECT id, stop_reason, finished_at, wall_ms, approval_ms FROM runs`).
		Scan(&runID, &stop, &finishedAt, &wallMs, &approvalMs); err != nil {
		t.Fatal(err)
	}
	if stop != "end_turn" || !finishedAt.Valid || approvalMs < 15 || wallMs < approvalMs {
		t.Fatalf("runs 记录不对: stop=%q finished=%v wall=%d approval=%d", stop, finishedAt, wallMs, approvalMs)
	}

	var turns, tools int
	if err := db.QueryRow(`SELECT COUNT(*) FROM api_turns WHERE run_id = ?`, runID).Scan(&turns); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM tool_calls WHERE run_id = ?`, runID).Scan(&tools); err != nil {
		t.Fatal(err)
	}
	if turns != 2 || tools != 1 {
		t.Fatalf("run 关联的轮次 %d、工具 %d", turns, tools)
	}
	var ttftMs, reasoning int
	var credit float64
	if err := db.QueryRow(`SELECT ttft_ms, reasoning_tokens, credit FROM api_turns WHERE run_id = ? ORDER BY id LIMIT 1`, runID).
		Scan(&ttftMs, &reasoning, &credit); err != nil {
		t.Fatal(err)
	}
	if ttftMs != 30 || reasoning != 4 || math.Abs(credit-0.01) > 1e-9 {
		t.Fatalf("第一轮落库: ttft=%d reasoning=%d credit=%v", ttftMs, reasoning, credit)
	}
}

func TestFailedRunIsStillRecorded(t *testing.T) {
	s, path := newSessionAndPath(t)
	if _, err := (&Agent{Client: &scripted{}, MaxSteps: 5}).Run(context.Background(), s, "go"); err == nil {
		t.Fatal("应报错")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var stop string
	var finishedAt sql.NullString
	if err := db.QueryRow(`SELECT stop_reason, finished_at FROM runs`).Scan(&stop, &finishedAt); err != nil {
		t.Fatal(err)
	}
	if stop != "error" || !finishedAt.Valid {
		t.Fatalf("stop=%q finished=%v", stop, finishedAt)
	}
}

func TestSideEffectsNeedApproval(t *testing.T) {
	s := newSession(t)
	c := &scripted{replies: []llm.Message{
		assistant("", call("w", "write", `{"path":"a.txt","content":"hi"}`)), assistant("好"),
	}}
	if _, err := (&Agent{Client: c, MaxSteps: 5}).Run(context.Background(), s, "go"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Meta.CWD, "a.txt")); !os.IsNotExist(err) {
		t.Fatal("未批准的写入被执行了")
	}
	if got := s.Messages[2].Content; !strings.Contains(got, "declined") {
		t.Fatalf("%q", got)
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
