package acp

import "encoding/json"

// 以下类型只包含 TreeAgent 用到的字段，完整定义见
// https://github.com/agentclientprotocol/agent-client-protocol/blob/main/schema/v1/schema.json

const protocolVersion = 1

type initializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentCapabilities agentCapabilities `json:"agentCapabilities"`
	AgentInfo         agentInfo         `json:"agentInfo"`
	AuthMethods       []any             `json:"authMethods"`
}

type agentCapabilities struct {
	LoadSession         bool                `json:"loadSession"`
	SessionCapabilities sessionCapabilities `json:"sessionCapabilities"`
}

type sessionCapabilities struct {
	List struct{} `json:"list"` // 空对象表示支持
}

type agentInfo struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Version string `json:"version"`
}

type newSessionParams struct {
	CWD        string            `json:"cwd"`
	MCPServers []json.RawMessage `json:"mcpServers"`
}

type newSessionResult struct {
	SessionID string `json:"sessionId"`
}

type loadSessionParams struct {
	SessionID string `json:"sessionId"`
	newSessionParams
}

type listSessionsParams struct {
	CWD string `json:"cwd"`
}

type listSessionsResult struct {
	Sessions []sessionInfo `json:"sessions"`
}

type sessionInfo struct {
	SessionID string `json:"sessionId"`
	CWD       string `json:"cwd"`
	Title     string `json:"title"`
}

type promptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []contentBlock `json:"prompt"`
}

type promptResult struct {
	StopReason string     `json:"stopReason"`
	Meta       promptMeta `json:"_meta"`
}

// promptMeta 放在 _meta 里，这是 ACP 留给各实现的扩展位置。
type promptMeta struct {
	Stats turnStats `json:"treeagent"`
}

// turnStats 是任务结束时的统计。已有字段不改名不删，新字段只增，客户端不认识可以忽略。
type turnStats struct {
	TraceID          string  `json:"traceId"` // 本次任务的 trace，32 位十六进制，对应 runs 表主键
	Steps            int     `json:"steps"`
	ToolCalls        int     `json:"toolCalls"`
	Tokens           int     `json:"tokens"`
	PromptTokens     int     `json:"promptTokens"`
	CompletionTokens int     `json:"completionTokens"`
	CacheHitTokens   int     `json:"cacheHitTokens"`  // 输入中命中缓存的部分
	CacheMissTokens  int     `json:"cacheMissTokens"` // 输入中未命中缓存的部分
	ReasoningTokens  int     `json:"reasoningTokens"` // 输出中属于推理的部分，已包含在 completionTokens 里
	Credit           float64 `json:"credit"`
	TTFTMs           int64   `json:"ttftMs"` // 每步首包耗时均值，毫秒
	Throughput       float64 `json:"throughput"`
	WallMs           int64   `json:"wallMs"`         // 任务总耗时
	ContextBuildMs   int64   `json:"contextBuildMs"` // 加锁重读历史、拼 system/历史/tools
	LLMMs            int64   `json:"llmMs"`          // 模型请求耗时之和
	ToolMs           int64   `json:"toolMs"`         // 工具实际执行耗时之和
	ApprovalMs       int64   `json:"approvalMs"`     // 等待用户确认的耗时之和
	OverheadMs       int64   `json:"overheadMs"`     // 未归类的耗时
}

type cancelParams struct {
	SessionID string `json:"sessionId"`
}

type contentBlock struct {
	Type string `json:"type"` // text | resource_link
	Text string `json:"text"`
	Name string `json:"name,omitempty"`
	URI  string `json:"uri,omitempty"`
}

type sessionNotification struct {
	SessionID string `json:"sessionId"`
	Update    any    `json:"update"` // messageChunk 或 toolCall
}

type messageChunk struct {
	SessionUpdate string       `json:"sessionUpdate"` // user_message_chunk | agent_message_chunk
	Content       contentBlock `json:"content"`
}

// toolCall 兼作 tool_call（新出现）和 tool_call_update（只带变化的字段）。
type toolCall struct {
	SessionUpdate string          `json:"sessionUpdate,omitempty"`
	ToolCallID    string          `json:"toolCallId"`
	Title         string          `json:"title,omitempty"`
	Name          string          `json:"name,omitempty"`
	Kind          string          `json:"kind,omitempty"`   // read | edit | execute | other
	Status        string          `json:"status,omitempty"` // pending | in_progress | completed | failed
	Content       []toolContent   `json:"content,omitempty"`
	Locations     []location      `json:"locations,omitempty"`
	RawInput      json.RawMessage `json:"rawInput,omitempty"`
}

type toolContent struct {
	Type string `json:"type"` // content | diff

	Content *contentBlock `json:"content,omitempty"` // type=content

	Path    string  `json:"path,omitempty"` // type=diff
	OldText *string `json:"oldText,omitempty"`
	NewText *string `json:"newText,omitempty"`
}

type location struct {
	Path string `json:"path"`
}

type permissionParams struct {
	SessionID string             `json:"sessionId"`
	ToolCall  toolCall           `json:"toolCall"`
	Options   []permissionOption `json:"options"`
}

type permissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

type permissionResult struct {
	Outcome struct {
		Outcome  string `json:"outcome"` // selected | cancelled
		OptionID string `json:"optionId"`
	} `json:"outcome"`
}
