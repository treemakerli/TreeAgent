package acp

import (
	"encoding/json"
	"errors"
)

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
	SessionID     string                `json:"sessionId"`
	ConfigOptions []sessionConfigOption `json:"configOptions"`
}

type loadSessionParams struct {
	SessionID string `json:"sessionId"`
	newSessionParams
}

type loadSessionResult struct {
	ConfigOptions []sessionConfigOption `json:"configOptions"`
}

// sessionConfigOption 是 ACP 的会话配置项，目前只暴露「模型」一个下拉选项。
type sessionConfigOption struct {
	ID           string                      `json:"id"`
	Name         string                      `json:"name"`
	Category     string                      `json:"category,omitempty"` // model
	Type         string                      `json:"type"`               // select
	CurrentValue string                      `json:"currentValue"`
	Options      []sessionConfigSelectOption `json:"options"`
}

type sessionConfigSelectOption struct {
	Value string `json:"value"` // 模型别名，或 provider/model 快照
	Name  string `json:"name"`
}

// setConfigOptionParams 是 session/set_config_option 的参数。
// 按 ACP schema，value 是字符串（select 值）；也兼容 {"type":"select","value":"..."} 对象写法。
type setConfigOptionParams struct {
	SessionID string            `json:"sessionId"`
	ConfigID  string            `json:"configId"`
	Type      string            `json:"type,omitempty"` // 不稳定 schema 的顶层 type，目前只支持 select
	Value     configOptionValue `json:"value"`
}

// configOptionValue 解出配置项的值和类型，接受字符串或 {type, value} 两种写法。
type configOptionValue struct {
	Type  string
	Value string
}

func (v *configOptionValue) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		v.Type, v.Value = "", s
		return nil
	}
	var obj struct {
		Type  string `json:"type"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return errors.New("value 必须是字符串或 {type, value} 对象")
	}
	v.Type, v.Value = obj.Type, obj.Value
	return nil
}

type setConfigOptionResult struct {
	ConfigOptions []sessionConfigOption `json:"configOptions"`
}

// configOptionUpdate 是配置项变化时推给客户端的 session/update。
type configOptionUpdate struct {
	SessionUpdate string                `json:"sessionUpdate"` // config_option_update
	ConfigOptions []sessionConfigOption `json:"configOptions"`
}

// 以下是 TreeAgent 的扩展方法 _treeagent/* 的参数和返回。

type treeagentModelsResult struct {
	DefaultModel string                `json:"defaultModel"`
	Models       []treeagentModelEntry `json:"models"`
}

type treeagentModelEntry struct {
	Alias    string `json:"alias"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Thinking string `json:"thinking,omitempty"`
	Effort   string `json:"effort,omitempty"`
	Default  bool   `json:"default"`
}

type treeagentModelParams struct {
	Alias    string `json:"alias"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Thinking string `json:"thinking"`
	Effort   string `json:"effort"`
}

type treeagentAliasParams struct {
	Alias string `json:"alias"`
}

type treeagentKeysResult struct {
	Keys []treeagentKeyEntry `json:"keys"`
}

type treeagentKeyEntry struct {
	Provider string `json:"provider"`
	Env      string `json:"env"`
	Source   string `json:"source"` // env | config | 空（未配置），不返回明文
}

type treeagentKeySetParams struct {
	Provider string `json:"provider"`
	Key      string `json:"key"` // 空表示删除 config.json 里的密钥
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

// statsParams 是 session/stats 的参数。traceId 必须属于 sessionId。
type statsParams struct {
	SessionID string `json:"sessionId"`
	TraceID   string `json:"traceId"`
}

// runStats 是 session/stats 的返回。汇总字段与 _meta.treeagent 同名同义，直接复用 turnStats。
type runStats struct {
	turnStats
	SessionID  string       `json:"sessionId"`
	Model      string       `json:"model"`
	StartedAt  string       `json:"startedAt"`
	FinishedAt string       `json:"finishedAt"`
	StopReason string       `json:"stopReason"`
	Status     string       `json:"status"` // 根 span 的状态：ok | error | cancelled
	Rounds     []roundStats `json:"rounds"` // 每次模型请求一条，按请求顺序
	Tools      []toolStats  `json:"tools"`  // 按工具名聚合，按首次调用顺序
	Spans      []spanStats  `json:"spans"`  // 整条时间线，按 offsetMs 升序
}

type roundStats struct {
	Index            int     `json:"index"` // 第几轮，从 1 开始
	SpanID           string  `json:"spanId"`
	LatencyMs        int64   `json:"latencyMs"`
	TTFTMs           int64   `json:"ttftMs"`
	PromptTokens     int     `json:"promptTokens"`
	CompletionTokens int     `json:"completionTokens"`
	TotalTokens      int     `json:"totalTokens"`
	CacheHitTokens   int     `json:"cacheHitTokens"`
	CacheMissTokens  int     `json:"cacheMissTokens"`
	ReasoningTokens  int     `json:"reasoningTokens"`
	Credit           float64 `json:"credit"`
	FinishReason     string  `json:"finishReason"`
}

type toolStats struct {
	Name    string  `json:"name"`
	Calls   int     `json:"calls"`
	Errors  int     `json:"errors"` // 状态不是 ok 的调用，含被拒绝和中断
	TotalMs float64 `json:"totalMs"`
	AvgMs   float64 `json:"avgMs"`
	MaxMs   float64 `json:"maxMs"`
}

type spanStats struct {
	SpanID       string  `json:"spanId"`
	ParentSpanID *string `json:"parentSpanId"` // null 表示根 span
	Kind         string  `json:"kind"`
	Name         string  `json:"name"`
	OffsetMs     float64 `json:"offsetMs"`
	DurationMs   float64 `json:"durationMs"`
	Status       string  `json:"status"`
}

// updateMeta 是 session/update 里 update 对象的 _meta。重放历史时标出消息所属任务的 traceId。
type updateMeta struct {
	TreeAgent updateTrace `json:"treeagent"`
}

type updateTrace struct {
	TraceID string `json:"traceId"`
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
	Meta          *updateMeta  `json:"_meta,omitempty"`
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
	Meta          *updateMeta     `json:"_meta,omitempty"`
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
