// Package agent 实现核心循环：请求模型，执行工具，把结果交回模型，直到模型不再调用工具。
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/treemakerli/TreeAgent/internal/llm"
	"github.com/treemakerli/TreeAgent/internal/session"
	"github.com/treemakerli/TreeAgent/internal/tools"
)

type Agent struct {
	Client   llm.Client
	MaxSteps int
	Hooks    Hooks
}

// Hooks 把界面和循环解耦。除 Approve 外都可以为 nil。
// 同一次工具调用在各个回调里的 call.ID 相同。
type Hooks struct {
	OnText       func(text string)
	OnToolCall   func(call llm.ToolCall)
	OnToolResult func(call llm.ToolCall, result tools.Result, elapsed time.Duration)
	// Approve 决定是否执行有副作用的工具。为 nil 时一律拒绝。
	Approve func(ctx context.Context, call llm.ToolCall) bool
}

// StopReason 说明循环为什么停下，取值沿用 ACP 的 StopReason。
type StopReason string

const (
	EndTurn   StopReason = "end_turn"          // 模型正常答完
	MaxTokens StopReason = "max_tokens"        // 回答达到长度上限，被截断
	MaxSteps  StopReason = "max_turn_requests" // 请求模型的次数达到上限
	Cancelled StopReason = "cancelled"         // 用户中断
)

type Outcome struct {
	Steps, ToolCalls, Tokens int
	// 以下按步累加。Tokens 是输入加输出的总和，与接口返回的 total_tokens 一致。
	PromptTokens     int
	CompletionTokens int
	CacheHitTokens   int        // 输入中命中缓存的部分
	CacheMissTokens  int        // 输入中未命中缓存的部分
	Stop             StopReason // Run 返回 error 时为空
}

// Run 执行一个任务。用户中断是正常结果，不是 error；error 只表示出了故障。
func (a *Agent) Run(ctx context.Context, s *session.Session, prompt string) (Outcome, error) {
	var out Outcome
	unlock, err := s.Lock()
	if err != nil {
		return out, err
	}
	defer unlock()

	if err := closeDanglingCalls(s); err != nil {
		return out, err
	}
	if err := s.Append(llm.Message{Role: "user", Content: prompt}); err != nil {
		return out, err
	}

	for out.Steps < a.MaxSteps {
		out.Steps++

		// 1. 每轮都发送 system prompt 和全部历史，模型本身没有记忆。
		messages := append([]llm.Message{{Role: "system", Content: s.Meta.SystemPrompt}}, s.Messages...)
		started := time.Now()
		resp, err := a.Client.Chat(ctx, llm.Request{
			Model: s.Meta.Model, Messages: messages, Tools: tools.Specs(),
		}, a.Hooks.OnText)
		if err != nil && ctx.Err() != nil {
			out.Stop = Cancelled
			return out, nil
		}
		if err != nil {
			return out, err
		}
		latency := time.Since(started)
		out.Tokens += resp.Usage.TotalTokens
		out.PromptTokens += resp.Usage.PromptTokens
		out.CompletionTokens += resp.Usage.CompletionTokens
		out.CacheHitTokens += resp.Usage.CachedPromptTokens()
		out.CacheMissTokens += resp.Usage.UncachedPromptTokens()

		// 2. 先保存模型消息，再执行工具。
		calls := resp.Message.ToolCalls
		badArgs := sanitizeArgs(calls)
		if err := s.AppendReply(resp.Message, session.Turn{
			FinishReason: resp.FinishReason, Usage: resp.Usage, Latency: latency,
		}); err != nil {
			return out, err
		}

		// 3. 没有工具调用就是结束。不看 finish_reason，各家接口的取值不可靠。
		if len(calls) == 0 {
			out.Stop = EndTurn
			if resp.FinishReason == "length" {
				out.Stop = MaxTokens
			}
			return out, nil
		}

		// 4. 按顺序执行，每个调用都必须有一条对应的 tool 消息。
		for i, call := range calls {
			out.ToolCalls++
			result, elapsed := a.runTool(ctx, s.Meta.CWD, call, badArgs[i])
			content := result.Output
			if result.IsError {
				content = "ERROR: " + content
			}
			if err := s.AppendToolResult(session.ToolRun{
				Call: call, Output: content, IsError: result.IsError, Duration: elapsed,
			}); err != nil {
				return out, err
			}
		}
		if ctx.Err() != nil {
			out.Stop = Cancelled
			return out, nil
		}
	}
	out.Stop = MaxSteps
	return out, nil
}

// runTool 返回结果和执行耗时，没有执行时耗时为 0。
func (a *Agent) runTool(ctx context.Context, cwd string, call llm.ToolCall, badArgs string) (tools.Result, time.Duration) {
	if ctx.Err() != nil {
		return tools.Result{Output: "interrupted by user before running", IsError: true}, 0
	}
	if a.Hooks.OnToolCall != nil {
		a.Hooks.OnToolCall(call)
	}
	fn := call.Function
	var result tools.Result
	var elapsed time.Duration
	switch {
	case badArgs != "":
		result = tools.Result{Output: "arguments were not valid JSON: " + badArgs, IsError: true}
	case tools.NeedsApproval(fn.Name) && (a.Hooks.Approve == nil || !a.Hooks.Approve(ctx, call)):
		result = tools.Result{Output: "user declined to run this tool", IsError: true}
	default:
		started := time.Now() // 不计入等待确认的时间
		result = tools.Execute(ctx, cwd, fn.Name, fn.Arguments)
		elapsed = time.Since(started)
	}
	if a.Hooks.OnToolResult != nil {
		a.Hooks.OnToolResult(call, result, elapsed)
	}
	return result, elapsed
}

// sanitizeArgs 把不合法的参数换成 {}，返回每个调用的原始坏参数。
// 坏 JSON 一旦进入历史，之后每次请求都会带上它，可能让整个会话被接口拒绝。
func sanitizeArgs(calls []llm.ToolCall) []string {
	bad := make([]string, len(calls))
	for i := range calls {
		args := &calls[i].Function.Arguments
		if *args != "" && !json.Valid([]byte(*args)) {
			bad[i] = fmt.Sprintf("%.500q", *args)
		}
		if *args == "" || bad[i] != "" {
			*args = "{}"
		}
	}
	return bad
}

// closeDanglingCalls 为上次崩溃时没来得及执行完的调用补上结果，否则接口会拒绝这段历史。
func closeDanglingCalls(s *session.Session) error {
	answered := map[string]bool{}
	for i := len(s.Messages) - 1; i >= 0; i-- {
		m := s.Messages[i]
		if m.Role == "tool" {
			answered[m.ToolCallID] = true
			continue
		}
		for _, call := range m.ToolCalls {
			if answered[call.ID] {
				continue
			}
			if err := s.AppendToolResult(session.ToolRun{
				Call: call, IsError: true,
				Output: "ERROR: the agent stopped during this call; it may or may not have taken effect",
			}); err != nil {
				return err
			}
		}
		return nil
	}
	return nil
}
