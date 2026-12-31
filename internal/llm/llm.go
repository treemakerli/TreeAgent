// Package llm 是 OpenAI 兼容 Chat Completions 接口的最小流式客户端。
package llm

import (
	"context"
	"encoding/json"
	"time"
)

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

type FunctionCall struct {
	Name string `json:"name"`
	// Arguments 是模型生成的 JSON 字符串，不保证合法。
	Arguments string `json:"arguments"`
}

type Tool struct {
	Type     string   `json:"type"`
	Function ToolSpec `json:"function"`
}

type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type Request struct {
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
	Tools    []Tool    `json:"tools,omitempty"`
	Stream   bool      `json:"stream"`
}

type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	// 以下字段各家接口命名不同，可能缺失。读取请用 CachedPromptTokens、UncachedPromptTokens、ReasoningTokens。
	PromptCacheHitTokens     int                      `json:"prompt_cache_hit_tokens"`  // DeepSeek
	PromptCacheMissTokens    int                      `json:"prompt_cache_miss_tokens"` // DeepSeek
	PromptTokensDetails      *PromptTokensDetails     `json:"prompt_tokens_details"`    // OpenAI 等
	CompletionTokensDetails  *CompletionTokensDetails `json:"completion_tokens_details"`
	CompletionThinkingTokens int                      `json:"completion_thinking_tokens"`
	Credit                   float64                  `json:"credit"`
}

type PromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

type CompletionTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

// CachedPromptTokens 返回输入 token 中命中缓存的部分。
// 优先用 DeepSeek 直接给出的 prompt_cache_hit_tokens，其次是 OpenAI 的
// prompt_tokens_details.cached_tokens。顶层的 cached_tokens 实测恒为 0，不用。
func (u Usage) CachedPromptTokens() int {
	if u.PromptCacheHitTokens > 0 {
		return u.PromptCacheHitTokens
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		return u.PromptTokensDetails.CachedTokens
	}
	return 0
}

// UncachedPromptTokens 返回输入 token 中未命中缓存的部分。
// 接口直接给出 prompt_cache_miss_tokens 时用它，否则用输入总数减去命中数。
func (u Usage) UncachedPromptTokens() int {
	if u.PromptCacheMissTokens > 0 {
		return u.PromptCacheMissTokens
	}
	if miss := u.PromptTokens - u.CachedPromptTokens(); miss > 0 {
		return miss
	}
	return 0
}

// ReasoningTokens 返回输出 token 中属于推理的部分，已经包含在 CompletionTokens 里。
// 优先用 OpenAI 标准的 completion_tokens_details.reasoning_tokens，其次是接口给的 completion_thinking_tokens。
func (u Usage) ReasoningTokens() int {
	if u.CompletionTokensDetails != nil && u.CompletionTokensDetails.ReasoningTokens > 0 {
		return u.CompletionTokensDetails.ReasoningTokens
	}
	if u.CompletionThinkingTokens > 0 {
		return u.CompletionThinkingTokens
	}
	return 0
}

type Response struct {
	Message      Message
	FinishReason string
	Usage        Usage
	// TTFT 是从发起请求到收到第一个非空增量（文本、推理或工具调用）的耗时，0 表示流里没有增量。
	TTFT time.Duration
}

// Client 是 agent 对模型的唯一依赖，测试里用假实现替换。
// onText 在每段文本到达时调用，可以为 nil。
type Client interface {
	Chat(ctx context.Context, req Request, onText func(string)) (Response, error)
}
