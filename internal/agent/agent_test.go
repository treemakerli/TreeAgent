package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treemakerli/TreeAgent/internal/llm"
	"github.com/treemakerli/TreeAgent/internal/session"
)

// scripted 按顺序返回预设回复，并记录每次收到的请求。
type scripted struct {
	replies  []llm.Message
	requests []llm.Request
	finish   string
	usage    []llm.Usage // 为空或超出长度时每轮固定 10 tokens
}

func (c *scripted) Chat(_ context.Context, req llm.Request, _ func(string)) (llm.Response, error) {
	c.requests = append(c.requests, req)
	if len(c.requests) > len(c.replies) {
		return llm.Response{}, errors.New("脚本已用完")
	}
	usage := llm.Usage{TotalTokens: 10}
	if i := len(c.requests) - 1; i < len(c.usage) {
		usage = c.usage[i]
	}
	return llm.Response{Message: c.replies[len(c.requests)-1], FinishReason: c.finish, Usage: usage}, nil
}

func call(id, name, args string) llm.ToolCall {
	return llm.ToolCall{ID: id, Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args}}
}

func assistant(text string, calls ...llm.ToolCall) llm.Message {
	return llm.Message{Role: "assistant", Content: text, ToolCalls: calls}
}

func newSession(t *testing.T) *session.Session {
	t.Helper()
	store, err := session.OpenStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	s, err := store.Create(session.Meta{Model: "m", CWD: t.TempDir(), SystemPrompt: "sys"})
	if err != nil {
		t.Fatal(err)
	}
	return s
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
	want := Outcome{
		Steps: 2, ToolCalls: 1, Tokens: 330,
		PromptTokens: 300, CompletionTokens: 30, CacheHitTokens: 128, CacheMissTokens: 172,
		Stop: EndTurn,
	}
	if out != want {
		t.Fatalf("out = %+v，期望 %+v", out, want)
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
