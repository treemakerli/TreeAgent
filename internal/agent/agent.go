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
	TraceID                  string // 本次任务的 trace ID，即 runs 表主键
	Steps, ToolCalls, Tokens int
	// 以下按步累加。Tokens 是输入加输出的总和，与接口返回的 total_tokens 一致。
	PromptTokens     int
	CompletionTokens int
	CacheHitTokens   int           // 输入中命中缓存的部分
	CacheMissTokens  int           // 输入中未命中缓存的部分
	ReasoningTokens  int           // 输出中属于推理的部分，已包含在 CompletionTokens 里
	Credit           float64       // 接口返回的 credit 之和
	TTFT             time.Duration // 各步首包耗时之和，均值见 AvgTTFT
	Timing           Timing        // 一次任务的耗时分布
	Stop             StopReason    // Run 返回 error 时为空
}

// Timing 是一次任务的耗时分布。没有归类的部分 = Wall - ContextBuild - LLM - Tool - Approval。
type Timing struct {
	Wall         time.Duration
	ContextBuild time.Duration // 加锁重读历史、拼 system/历史/tools
	LLM          time.Duration // 所有模型请求耗时之和，失败的请求也计入
	Tool         time.Duration // 工具实际执行耗时之和，不含等待确认
	Approval     time.Duration // 等待用户确认的耗时之和
}

// Overhead 返回没有归入已知阶段的耗时，异常时按 0 计。
func (o Outcome) Overhead() time.Duration {
	if d := o.Timing.Wall - o.Timing.ContextBuild - o.Timing.LLM - o.Timing.Tool - o.Timing.Approval; d > 0 {
		return d
	}
	return 0
}

// AvgTTFT 返回每步平均首包耗时。
func (o Outcome) AvgTTFT() time.Duration {
	if o.Steps == 0 {
		return 0
	}
	return o.TTFT / time.Duration(o.Steps)
}

// DecodeTime 返回去掉首包后的生成耗时合计，用于计算吞吐。
func (o Outcome) DecodeTime() time.Duration {
	if d := o.Timing.LLM - o.TTFT; d > 0 {
		return d
	}
	return 0
}

// Throughput 返回平均输出速度（token/秒），没有生成耗时或没有输出时为 0。
func (o Outcome) Throughput() float64 {
	decode := o.DecodeTime()
	if decode <= 0 || o.CompletionTokens <= 0 {
		return 0
	}
	return float64(o.CompletionTokens) / decode.Seconds()
}

// Run 执行一个任务。用户中断是正常结果，不是 error；error 只表示出了故障。
//
// 任务记两套数据：runs、api_turns、tool_calls 是汇总和业务结果；spans 是耗时单元的时间线，
// 层级为 run 根 span -> step（每一轮）-> context_build / llm / approval / tool。
func (a *Agent) Run(ctx context.Context, s *session.Session, prompt string) (out Outcome, err error) {
	runStarted := time.Now()
	ctxStarted := runStarted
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
	initialBuild := time.Since(ctxStarted)
	out.Timing.ContextBuild += initialBuild

	traceID, rootSpanID, err := s.StartRun()
	if err != nil {
		return out, err
	}
	out.TraceID = traceID
	rec := &spanRecorder{s: s, trace: traceID, root: rootSpanID, start: runStarted}

	defer func() {
		out.Timing.Wall = time.Since(runStarted)
		stop, status := string(out.Stop), "ok"
		if err != nil {
			stop, status = "error", "error"
		} else if out.Stop == Cancelled {
			status = "cancelled"
		}
		finishErr := s.FinishRun(traceID, session.RunResult{
			StopReason: stop, Status: status, StartedAt: runStarted, RootSpanID: rootSpanID,
			Wall: out.Timing.Wall, ContextBuild: out.Timing.ContextBuild,
			LLM: out.Timing.LLM, Tool: out.Timing.Tool, Approval: out.Timing.Approval,
		})
		if err == nil && finishErr != nil {
			err = finishErr
		}
	}()

	// 加锁、重读历史、写入用户消息算第一次上下文准备，挂在根 span 下。
	if err := rec.add(session.NewSpanID(), "", "context_build", "context_build", ctxStarted, initialBuild, "ok"); err != nil {
		return out, err
	}

	// 模型快照整个任务内不变：中途切换模型从下一个任务生效。
	provider, model := llm.SplitModel(s.Meta.Model)
	thinking, effort := s.Meta.ModelParams.RequestOptions()

	for out.Steps < a.MaxSteps {
		out.Steps++
		stepStarted := time.Now()
		stepID := session.NewSpanID()

		// 1. 每轮都发送 system prompt 和全部历史，模型本身没有记忆。
		ctxStarted := time.Now()
		messages := append([]llm.Message{{Role: "system", Content: s.Meta.SystemPrompt}}, s.Messages...)
		specs := tools.Specs()
		build := time.Since(ctxStarted)
		out.Timing.ContextBuild += build
		if err := rec.add(session.NewSpanID(), stepID, "context_build", "context_build", ctxStarted, build, "ok"); err != nil {
			return out, err
		}

		started := time.Now()
		resp, err := a.Client.Chat(ctx, llm.Request{
			Provider: provider, Model: model, Messages: messages, Tools: specs,
			Thinking: thinking, ReasoningEffort: effort,
		}, a.Hooks.OnText)
		latency := time.Since(started)
		out.Timing.LLM += latency

		llmSpanID := session.NewSpanID()
		llmStatus := "ok"
		if err != nil {
			llmStatus = "error"
			if ctx.Err() != nil {
				llmStatus = "cancelled"
			}
		}
		if recErr := rec.add(llmSpanID, stepID, "llm", s.Meta.Model, started, latency, llmStatus); recErr != nil {
			return out, recErr
		}
		if err != nil {
			status := "error"
			if ctx.Err() != nil {
				status = "cancelled"
				out.Stop = Cancelled
			}
			if recErr := rec.endStep(stepID, stepStarted, status); recErr != nil {
				return out, recErr
			}
			if ctx.Err() != nil {
				return out, nil
			}
			return out, err
		}
		out.Tokens += resp.Usage.TotalTokens
		out.PromptTokens += resp.Usage.PromptTokens
		out.CompletionTokens += resp.Usage.CompletionTokens
		out.CacheHitTokens += resp.Usage.CachedPromptTokens()
		out.CacheMissTokens += resp.Usage.UncachedPromptTokens()
		out.ReasoningTokens += resp.Usage.ReasoningTokens()
		out.Credit += resp.Usage.Credit
		out.TTFT += resp.TTFT

		// 2. 先保存模型消息，再执行工具。
		calls := resp.Message.ToolCalls
		badArgs := sanitizeArgs(calls)
		if err := s.AppendReply(resp.Message, session.Turn{
			TraceID: traceID, SpanID: llmSpanID,
			FinishReason: resp.FinishReason, Usage: resp.Usage, Latency: latency, TTFT: resp.TTFT,
		}); err != nil {
			return out, err
		}

		// 3. 没有工具调用就是结束。不看 finish_reason，各家接口的取值不可靠。
		if len(calls) == 0 {
			out.Stop = EndTurn
			if resp.FinishReason == "length" {
				out.Stop = MaxTokens
			}
			if err := rec.endStep(stepID, stepStarted, "ok"); err != nil {
				return out, err
			}
			return out, nil
		}

		// 4. 按顺序执行，每个调用都必须有一条对应的 tool 消息。
		for i, call := range calls {
			out.ToolCalls++
			toolSpanID := session.NewSpanID()
			result, elapsed, approval, recErr := a.runTool(ctx, rec, stepID, toolSpanID, s.Meta.CWD, call, badArgs[i])
			if recErr != nil {
				return out, recErr
			}
			out.Timing.Tool += elapsed
			out.Timing.Approval += approval
			content := result.Output
			if result.IsError {
				content = "ERROR: " + content
			}
			if err := s.AppendToolResult(session.ToolRun{
				TraceID: traceID, SpanID: toolSpanID,
				Call: call, Output: content, IsError: result.IsError, Duration: elapsed,
			}); err != nil {
				return out, err
			}
		}
		status := "ok"
		if ctx.Err() != nil {
			out.Stop = Cancelled
			status = "cancelled"
		}
		if err := rec.endStep(stepID, stepStarted, status); err != nil {
			return out, err
		}
		if out.Stop == Cancelled {
			return out, nil
		}
	}
	out.Stop = MaxSteps
	return out, nil
}

// spanRecorder 把耗时单元写进 spans 表。trace 是任务 ID，root 是根 span，start 是任务开始时间。
type spanRecorder struct {
	s     *session.Session
	trace string
	root  string
	start time.Time
}

// add 记录一个 span。parent 为空表示挂在根 span 下。
func (rec *spanRecorder) add(spanID, parent, kind, name string, started time.Time, d time.Duration, status string) error {
	if parent == "" {
		parent = rec.root
	}
	return rec.s.AppendSpan(session.Span{
		SpanID: spanID, TraceID: rec.trace, ParentSpanID: parent,
		Kind: kind, Name: name, StartedAt: started,
		OffsetMs: ms(started.Sub(rec.start)), DurationMs: ms(d), Status: status,
	})
}

// endStep 记录一轮的 step span：从这一轮开始到全部工具执行完。stepID 与这轮子 span 的 parent 一致。
func (rec *spanRecorder) endStep(stepID string, started time.Time, status string) error {
	return rec.add(stepID, "", "step", "step", started, time.Since(started), status)
}

// ms 把时长换算成毫秒，保留小数。
func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// runTool 执行一次工具调用，同时记录 approval 和 tool 两个 span。
// 返回结果、实际执行耗时和等待确认耗时，没有执行的阶段耗时为 0。
func (a *Agent) runTool(ctx context.Context, rec *spanRecorder, stepID, toolSpanID, cwd string, call llm.ToolCall, badArgs string) (tools.Result, time.Duration, time.Duration, error) {
	fn := call.Function
	spanStart := time.Now() // tool span 的开始时间：执行时是实际执行开始，未执行时是开始处理的时刻
	var result tools.Result
	var elapsed, approval time.Duration
	status := "ok"

	switch {
	case ctx.Err() != nil:
		result = tools.Result{Output: "interrupted by user before running", IsError: true}
	default:
		if a.Hooks.OnToolCall != nil {
			a.Hooks.OnToolCall(call)
		}
		if badArgs != "" {
			result = tools.Result{Output: "arguments were not valid JSON: " + badArgs, IsError: true}
			break
		}
		if tools.NeedsApproval(fn.Name) {
			approvalStarted := time.Now()
			allowed := a.approve(ctx, call)
			approval = time.Since(approvalStarted)
			approvalStatus := "ok"
			if !allowed {
				approvalStatus = "error"
				if ctx.Err() != nil {
					approvalStatus = "cancelled"
				}
			}
			if err := rec.add(session.NewSpanID(), stepID, "approval", fn.Name, approvalStarted, approval, approvalStatus); err != nil {
				return result, 0, 0, err
			}
			if !allowed {
				result = tools.Result{Output: "user declined to run this tool", IsError: true}
				break
			}
		}
		spanStart = time.Now() // 不计入等待确认的时间
		result = tools.Execute(ctx, cwd, fn.Name, fn.Arguments)
		elapsed = time.Since(spanStart)
	}
	if result.IsError {
		status = toolStatus(ctx, result)
	}
	if a.Hooks.OnToolResult != nil {
		a.Hooks.OnToolResult(call, result, elapsed)
	}
	if err := rec.add(toolSpanID, stepID, "tool", fn.Name, spanStart, elapsed, status); err != nil {
		return result, elapsed, approval, err
	}
	return result, elapsed, approval, nil
}

// toolStatus 决定 tool span 的状态：用户中断算 cancelled，其他失败算 error。
func toolStatus(ctx context.Context, result tools.Result) string {
	if ctx.Err() != nil {
		return "cancelled"
	}
	if result.IsError {
		return "error"
	}
	return "ok"
}

// approve 调用确认回调。回调为 nil 时按拒绝处理。
func (a *Agent) approve(ctx context.Context, call llm.ToolCall) bool {
	if a.Hooks.Approve == nil {
		return false
	}
	return a.Hooks.Approve(ctx, call)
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
