// Package acp 让图形客户端驱动 agent。客户端把 treeagent 作为子进程启动，
// 双方通过 stdin/stdout 交换 JSON-RPC 消息，格式遵循 ACP（Agent Client Protocol）。
// 协议说明见 docs/protocol.md。
package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/treemakerli/TreeAgent/internal/agent"
	"github.com/treemakerli/TreeAgent/internal/llm"
	"github.com/treemakerli/TreeAgent/internal/session"
	"github.com/treemakerli/TreeAgent/internal/tools"
)

const version = "0.1.0"

// Server 处理一个客户端连接，可以同时打开多个会话。
type Server struct {
	Store       *session.Store
	Client      llm.Client
	ConfigPath  string // ~/.treeagent/config.json，每次操作重新读取
	MaxSteps    int
	AutoApprove bool

	conn     *conn
	turns    sync.WaitGroup // 正在执行的任务
	mu       sync.Mutex
	sessions map[string]*openSession
}

type openSession struct {
	*session.Session
	cancel context.CancelFunc // 正在执行任务时非空
}

// Serve 一直运行到 in 关闭或 ctx 取消，返回前中断所有任务并等它们收尾。
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s.conn = newConn(out)
	s.sessions = map[string]*openSession{}
	ctx, cancel := context.WithCancel(ctx)
	defer s.turns.Wait()
	defer cancel()

	lines := make(chan []byte)
	var readErr error
	go func() {
		defer close(lines)
		reader := bufio.NewReader(in) // 不用 Scanner：它有单行长度上限
		for {
			line, err := reader.ReadBytes('\n')
			if line = bytes.TrimSpace(line); len(line) > 0 {
				select {
				case lines <- line:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				if err != io.EOF {
					readErr = err
				}
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case line, ok := <-lines:
			if !ok {
				return readErr
			}
			s.handle(ctx, line)
		}
	}
}

func (s *Server) handle(ctx context.Context, line []byte) {
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		s.conn.reply(json.RawMessage("null"), nil, errorf(codeParse, "无法解析消息: %v", err))
		return
	}
	switch {
	case m.Method == "":
		s.conn.resolve(m)
	case m.ID == nil:
		if m.Method == "session/cancel" { // 其他通知按协议忽略
			s.cancel(m.Params)
		}
	case m.Method == "session/prompt":
		// 任务可能执行很久，放到后台并由它自己回复，这里才能继续接收中断和确认。
		if err := s.prompt(ctx, m.ID, m.Params); err != nil {
			s.conn.reply(m.ID, nil, err)
		}
	default:
		result, err := s.dispatch(m)
		s.conn.reply(m.ID, result, err)
	}
}

func (s *Server) dispatch(m message) (any, *rpcError) {
	switch m.Method {
	case "initialize":
		// 客户端的版本更高时也回复 1，由客户端决定是否继续。
		return initializeResult{
			ProtocolVersion:   protocolVersion,
			AgentCapabilities: agentCapabilities{LoadSession: true},
			AgentInfo:         agentInfo{Name: "treeagent", Title: "TreeAgent", Version: version},
			AuthMethods:       []any{},
		}, nil
	case "session/new":
		return s.newSession(m.Params)
	case "session/load":
		return s.loadSession(m.Params)
	case "session/list":
		return s.listSessions(m.Params)
	case "session/stats":
		return s.stats(m.Params)
	case "session/set_config_option":
		return s.setConfigOption(m.Params)
	case "_treeagent/models/list":
		return s.modelsList(m.Params)
	case "_treeagent/models/set":
		return s.modelsSet(m.Params)
	case "_treeagent/models/delete":
		return s.modelsDelete(m.Params)
	case "_treeagent/models/set_default":
		return s.modelsSetDefault(m.Params)
	case "_treeagent/keys/list":
		return s.keysList(m.Params)
	case "_treeagent/keys/set":
		return s.keysSet(m.Params)
	default:
		return nil, errorf(codeMethodNotFound, "不支持的方法 %q", m.Method)
	}
}

func (s *Server) newSession(raw json.RawMessage) (any, *rpcError) {
	var p newSessionParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	cfg, rpcErr := s.loadConfig()
	if rpcErr != nil {
		return nil, rpcErr
	}
	// 新会话使用当前配置里的默认模型；之后会用快照存在 sessions.model 里。
	resolved, err := cfg.Resolve("")
	if err != nil {
		return nil, errorf(codeInternal, "%v", err)
	}
	cwd := filepath.Clean(p.CWD)
	created, err := s.Store.Create(session.Meta{
		Model: resolved.Snapshot(), ModelParams: resolved.Params(),
		CWD: cwd, SystemPrompt: agent.SystemPrompt(cwd),
	})
	if err != nil {
		return nil, errorf(codeInternal, "%v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[created.Meta.ID] = &openSession{Session: created}
	return newSessionResult{
		SessionID:     created.Meta.ID,
		ConfigOptions: s.configOptions(cfg, created.Meta.Model, created.Meta.ModelParams, resolved.Alias),
	}, nil
}

// loadSession 打开历史会话，并在回复之前把全部历史重放给客户端。
func (s *Server) loadSession(raw json.RawMessage) (any, *rpcError) {
	var p loadSessionParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if err := p.validate(); err != nil {
		return nil, err
	}
	loaded, err := s.Store.Load(p.SessionID)
	if errors.Is(err, session.ErrNotFound) {
		return nil, errorf(codeNotFound, "%v", err)
	}
	if err != nil {
		return nil, errorf(codeInternal, "%v", err)
	}
	// 工作目录写在 system prompt 里，创建后不能换。
	if !sameDir(p.CWD, loaded.Meta.CWD) {
		return nil, errorf(codeInvalidParams, "会话的工作目录是 %s，不能换成 %s", loaded.Meta.CWD, p.CWD)
	}
	cfg, rpcErr := s.loadConfig()
	if rpcErr != nil {
		return nil, rpcErr
	}

	s.mu.Lock()
	if open := s.sessions[p.SessionID]; open != nil && open.cancel != nil {
		s.mu.Unlock()
		return nil, errorf(codeInvalidRequest, "会话正在执行任务，结束后才能重新加载")
	}
	s.sessions[p.SessionID] = &openSession{Session: loaded}
	s.mu.Unlock()

	traces, err := s.Store.RunTraces(p.SessionID)
	if err != nil {
		return nil, errorf(codeInternal, "%v", err)
	}
	for _, update := range replay(loaded, traces) {
		s.update(p.SessionID, update)
	}
	return loadSessionResult{
		ConfigOptions: s.configOptions(cfg, loaded.Meta.Model, loaded.Meta.ModelParams, ""),
	}, nil
}

// stats 返回一次已结束任务的统计，参数是 sessionId 和 traceId。
func (s *Server) stats(raw json.RawMessage) (any, *rpcError) {
	var p statsParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if p.SessionID == "" || p.TraceID == "" {
		return nil, errorf(codeInvalidParams, "缺少 sessionId 或 traceId")
	}
	st, err := s.Store.RunStats(p.SessionID, p.TraceID)
	switch {
	case errors.Is(err, session.ErrRunNotFound):
		return nil, errorf(codeNotFound, "%v", err)
	case errors.Is(err, session.ErrRunUnfinished):
		return nil, errorf(codeInvalidRequest, "%v", err)
	case err != nil:
		return nil, errorf(codeInternal, "%v", err)
	}
	return runStatsOf(st), nil
}

func (s *Server) listSessions(raw json.RawMessage) (any, *rpcError) {
	var p listSessionsParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	metas, err := s.Store.List()
	if err != nil {
		return nil, errorf(codeInternal, "%v", err)
	}
	result := listSessionsResult{Sessions: []sessionInfo{}}
	for _, m := range metas {
		if p.CWD == "" || sameDir(p.CWD, m.CWD) {
			result.Sessions = append(result.Sessions, sessionInfo{SessionID: m.ID, CWD: m.CWD, Title: m.Title})
		}
	}
	return result, nil
}

// prompt 检查参数后在后台执行任务。返回错误表示任务没有开始。
func (s *Server) prompt(ctx context.Context, id, raw json.RawMessage) *rpcError {
	var p promptParams
	if err := decode(raw, &p); err != nil {
		return err
	}
	text, rpcErr := promptText(p.Prompt)
	if rpcErr != nil {
		return rpcErr
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	open := s.sessions[p.SessionID]
	if open == nil {
		return errorf(codeNotFound, "会话 %q 没有打开，请先调用 session/new 或 session/load", p.SessionID)
	}
	if open.cancel != nil {
		return errorf(codeInvalidRequest, "会话正在执行任务，一次只能执行一个")
	}
	if open.Meta.Title == "" {
		open.Meta.Title = titleOf(text)
	}
	ctx, open.cancel = context.WithCancel(ctx)

	s.turns.Go(func() {
		a := &agent.Agent{Client: s.Client, MaxSteps: s.MaxSteps, Hooks: s.hooks(p.SessionID, open.Meta.CWD)}
		out, err := a.Run(ctx, open.Session, text)

		// 先标记空闲再回复，客户端收到回复后可以马上发下一个任务。
		s.mu.Lock()
		open.cancel()
		open.cancel = nil
		s.mu.Unlock()

		if errors.Is(err, session.ErrBusy) {
			s.conn.reply(id, nil, errorf(codeInvalidRequest, "%v", err))
			return
		}
		if err != nil {
			s.conn.reply(id, nil, errorf(codeInternal, "%v", err))
			return
		}
		s.conn.reply(id, promptResult{
			StopReason: string(out.Stop),
			Meta:       promptMeta{Stats: turnStatsOf(out)},
		}, nil)
	})
	return nil
}

func (s *Server) cancel(raw json.RawMessage) {
	var p cancelParams
	if decode(raw, &p) != nil {
		return // 通知没有回复，无法报告错误
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if open := s.sessions[p.SessionID]; open != nil && open.cancel != nil {
		open.cancel()
	}
}

func (s *Server) update(sessionID string, update any) {
	s.conn.notify("session/update", sessionNotification{SessionID: sessionID, Update: update})
}

// hooks 把 agent 循环里发生的事转成发给客户端的消息。
func (s *Server) hooks(sessionID, cwd string) agent.Hooks {
	needsApproval := func(call llm.ToolCall) bool {
		return !s.AutoApprove && tools.NeedsApproval(call.Function.Name)
	}
	return agent.Hooks{
		OnText: func(text string) { s.update(sessionID, textChunk("agent_message_chunk", text)) },
		OnToolCall: func(call llm.ToolCall) {
			t := describe(cwd, call, true)
			t.SessionUpdate, t.Status = "tool_call", "in_progress"
			if needsApproval(call) {
				t.Status = "pending"
			}
			s.update(sessionID, t)
		},
		Approve: func(ctx context.Context, call llm.ToolCall) bool {
			if !needsApproval(call) {
				return true
			}
			if !s.askPermission(ctx, sessionID, describe(cwd, call, true)) {
				return false
			}
			s.update(sessionID, toolCall{SessionUpdate: "tool_call_update", ToolCallID: call.ID, Status: "in_progress"})
			return true
		},
		OnToolResult: func(call llm.ToolCall, r tools.Result, _ time.Duration) {
			t := outcome(call, r.Output, r.IsError)
			t.SessionUpdate = "tool_call_update"
			s.update(sessionID, t)
		},
	}
}

// turnStatsOf 把 agent 的结果转成 _meta.treeagent 的统计字段。
func turnStatsOf(out agent.Outcome) turnStats {
	return turnStats{
		TraceID: out.TraceID,
		Steps:   out.Steps, ToolCalls: out.ToolCalls, Tokens: out.Tokens,
		PromptTokens: out.PromptTokens, CompletionTokens: out.CompletionTokens,
		CacheHitTokens: out.CacheHitTokens, CacheMissTokens: out.CacheMissTokens,
		ReasoningTokens: out.ReasoningTokens,
		Credit:          out.Credit,
		TTFTMs:          out.AvgTTFT().Milliseconds(),
		Throughput:      math.Round(out.Throughput()*10) / 10,
		WallMs:          out.Timing.Wall.Milliseconds(),
		ContextBuildMs:  out.Timing.ContextBuild.Milliseconds(),
		LLMMs:           out.Timing.LLM.Milliseconds(),
		ToolMs:          out.Timing.Tool.Milliseconds(),
		ApprovalMs:      out.Timing.Approval.Milliseconds(),
		OverheadMs:      out.Overhead().Milliseconds(),
	}
}

// runStatsOf 把库里的任务统计转成 session/stats 的返回。汇总字段与 _meta.treeagent 同名同义，
// 由各轮记录现算；落库都是整毫秒，和 prompt 回复里的精确值可能差 1ms 量级。
func runStatsOf(st *session.RunStats) runStats {
	out := runStats{
		turnStats:  turnStats{TraceID: st.TraceID},
		SessionID:  st.SessionID,
		Model:      st.Model,
		StartedAt:  st.StartedAt,
		FinishedAt: st.FinishedAt,
		StopReason: st.StopReason,
		Status:     st.Status,
		Rounds:     []roundStats{},
		Tools:      []toolStats{},
		Spans:      []spanStats{},
	}
	if out.Status == "" { // 正常结束的任务都有根 span，这里兜底
		out.Status = "ok"
		if st.StopReason == "error" {
			out.Status = "error"
		} else if st.StopReason == "cancelled" {
			out.Status = "cancelled"
		}
	}

	var ttftSum int64
	for i, r := range st.Rounds {
		out.Rounds = append(out.Rounds, roundStats{
			Index: i + 1, SpanID: r.SpanID, LatencyMs: r.LatencyMs, TTFTMs: r.TTFTMs,
			PromptTokens: r.PromptTokens, CompletionTokens: r.CompletionTokens, TotalTokens: r.TotalTokens,
			CacheHitTokens: r.CacheHitTokens, CacheMissTokens: r.CacheMissTokens,
			ReasoningTokens: r.ReasoningTokens, Credit: r.Credit, FinishReason: r.FinishReason,
		})
		out.Steps++
		out.Tokens += r.TotalTokens
		out.PromptTokens += r.PromptTokens
		out.CompletionTokens += r.CompletionTokens
		out.CacheHitTokens += r.CacheHitTokens
		out.CacheMissTokens += r.CacheMissTokens
		out.ReasoningTokens += r.ReasoningTokens
		out.Credit += r.Credit
		ttftSum += r.TTFTMs
	}
	if out.Steps > 0 {
		out.TTFTMs = ttftSum / int64(out.Steps)
	}
	if decode := st.LLMMs - ttftSum; decode > 0 && out.CompletionTokens > 0 {
		out.Throughput = math.Round(float64(out.CompletionTokens)/(float64(decode)/1000)*10) / 10
	}
	for _, t := range st.Tools {
		out.ToolCalls += t.Calls
		avg := 0.0
		if t.Calls > 0 {
			avg = t.TotalMs / float64(t.Calls)
		}
		out.Tools = append(out.Tools, toolStats{
			Name: t.Name, Calls: t.Calls, Errors: t.Errors,
			TotalMs: t.TotalMs, AvgMs: avg, MaxMs: t.MaxMs,
		})
	}
	out.WallMs = st.WallMs
	out.ContextBuildMs = st.ContextBuildMs
	out.LLMMs = st.LLMMs
	out.ToolMs = st.ToolMs
	out.ApprovalMs = st.ApprovalMs
	if overhead := st.WallMs - st.ContextBuildMs - st.LLMMs - st.ToolMs - st.ApprovalMs; overhead > 0 {
		out.OverheadMs = overhead
	}
	for _, sp := range st.Spans {
		var parent *string
		if sp.ParentSpanID != "" {
			p := sp.ParentSpanID
			parent = &p
		}
		out.Spans = append(out.Spans, spanStats{
			SpanID: sp.SpanID, ParentSpanID: parent, Kind: sp.Kind, Name: sp.Name,
			OffsetMs: sp.OffsetMs, DurationMs: sp.DurationMs, Status: sp.Status,
		})
	}
	return out
}

// askPermission 只有收到明确的允许才返回 true，出错、中断和无法识别的回答都算拒绝。
func (s *Server) askPermission(ctx context.Context, sessionID string, t toolCall) bool {
	raw, err := s.conn.call(ctx, "session/request_permission", permissionParams{
		SessionID: sessionID,
		ToolCall:  t,
		Options: []permissionOption{
			{OptionID: "allow", Name: "允许", Kind: "allow_once"},
			{OptionID: "reject", Name: "拒绝", Kind: "reject_once"},
		},
	})
	var answer permissionResult
	return err == nil && json.Unmarshal(raw, &answer) == nil &&
		answer.Outcome.Outcome == "selected" && answer.Outcome.OptionID == "allow"
}

func decode(raw json.RawMessage, v any) *rpcError {
	if len(raw) == 0 {
		return nil // params 可以省略，必填字段由各方法检查
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return errorf(codeInvalidParams, "参数格式错误: %v", err)
	}
	return nil
}

func (p newSessionParams) validate() *rpcError {
	if !filepath.IsAbs(p.CWD) {
		return errorf(codeInvalidParams, "cwd 必须是绝对路径")
	}
	if info, err := os.Stat(p.CWD); err != nil || !info.IsDir() {
		return errorf(codeInvalidParams, "工作目录 %s 不存在", p.CWD)
	}
	if len(p.MCPServers) > 0 {
		return errorf(codeInvalidParams, "TreeAgent 暂不支持 MCP，请去掉客户端里的 MCP 配置")
	}
	return nil
}

// sameDir 识别同一目录的不同写法，比如 macOS 上的 /tmp 和 /private/tmp。
func sameDir(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ai, errA := os.Stat(a)
	bi, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}
