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
}

func (c *scripted) Chat(_ context.Context, req llm.Request, _ func(string)) (llm.Response, error) {
	c.requests = append(c.requests, req)
	if len(c.requests) > len(c.replies) {
		return llm.Response{}, errors.New("脚本已用完")
	}
	return llm.Response{Message: c.replies[len(c.requests)-1], Usage: llm.Usage{TotalTokens: 10}}, nil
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

func allow(context.Context, string, string) bool { return true }

func TestLoopFeedsToolResultsBack(t *testing.T) {
	s := newSession(t)
	c := &scripted{replies: []llm.Message{
		assistant("", call("w", "write", `{"path":"a.txt","content":"hi"}`), call("r", "read", `{"path":"a.txt"}`)),
		assistant("完成"),
	}}
	out, err := (&Agent{Client: c, MaxSteps: 5, Hooks: Hooks{Approve: allow}}).Run(context.Background(), s, "go")
	if err != nil || out.Incomplete != "" || out.Steps != 2 || out.ToolCalls != 2 || out.Tokens != 20 {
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

func TestMaxStepsIsReported(t *testing.T) {
	s := newSession(t)
	again := assistant("", call("r", "read", `{"path":"."}`))
	out, err := (&Agent{Client: &scripted{replies: []llm.Message{again, again}}, MaxSteps: 2}).Run(context.Background(), s, "go")
	if err != nil || out.Incomplete == "" {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

func TestInterruptAndCrashLeaveUsableHistory(t *testing.T) {
	s := newSession(t)
	ctx, cancel := context.WithCancel(context.Background())
	c := &scripted{replies: []llm.Message{
		assistant("", call("a", "write", `{"path":"a","content":""}`), call("b", "read", `{"path":"."}`)),
		assistant("继续"),
	}}
	a := &Agent{Client: c, MaxSteps: 5, Hooks: Hooks{Approve: func(context.Context, string, string) bool { cancel(); return false }}}
	if _, err := a.Run(ctx, s, "go"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if len(s.Messages) != 4 {
		t.Fatalf("每个调用都应有结果: %+v", s.Messages)
	}

	// 去掉最后一条结果，模拟执行期间进程崩溃。
	s.Messages = s.Messages[:3]
	if _, err := a.Run(context.Background(), s, "继续"); err != nil {
		t.Fatal(err)
	}
	if m := s.Messages[3]; m.Role != "tool" || m.ToolCallID != "b" {
		t.Fatalf("没有补上缺失的结果: %+v", m)
	}
}
