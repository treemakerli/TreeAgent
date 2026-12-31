package main

import (
	"testing"

	"github.com/treemakerli/TreeAgent/internal/agent"
)

func TestFormatSummary(t *testing.T) {
	for _, tc := range []struct {
		name string
		out  agent.Outcome
		want string
	}{
		{
			name: "接口没有返回分项时只显示总数",
			out:  agent.Outcome{Steps: 1, Tokens: 12},
			want: "[1 步 | 0 次工具调用 | 12 tokens]",
		},
		{
			name: "有输入输出和缓存命中",
			out: agent.Outcome{Steps: 2, ToolCalls: 1, Tokens: 1937, PromptTokens: 1500, CompletionTokens: 437,
				CacheHitTokens: 1024, CacheMissTokens: 476},
			want: "[2 步 | 1 次工具调用 | 1937 tokens（输入 1500 / 输出 437，缓存命中 1024 · 68%）]",
		},
		{
			name: "首次请求未命中缓存",
			out:  agent.Outcome{Steps: 1, Tokens: 110, PromptTokens: 100, CompletionTokens: 10, CacheMissTokens: 100},
			want: "[1 步 | 0 次工具调用 | 110 tokens（输入 100 / 输出 10，缓存命中 0 · 0%）]",
		},
		{
			name: "接口不返回缓存字段",
			out:  agent.Outcome{Steps: 1, Tokens: 12, PromptTokens: 10, CompletionTokens: 2},
			want: "[1 步 | 0 次工具调用 | 12 tokens（输入 10 / 输出 2）]",
		},
		{
			name: "命中率四舍五入",
			out:  agent.Outcome{Steps: 1, Tokens: 3, PromptTokens: 3, CacheHitTokens: 1, CacheMissTokens: 2},
			want: "[1 步 | 0 次工具调用 | 3 tokens（输入 3 / 输出 0，缓存命中 1 · 33%）]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatSummary(tc.out); got != tc.want {
				t.Fatalf("得到 %s，期望 %s", got, tc.want)
			}
		})
	}
}
