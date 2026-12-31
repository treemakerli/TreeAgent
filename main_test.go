package main

import (
	"testing"
	"time"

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
		{
			name: "有推理 token 和 credit",
			out: agent.Outcome{Steps: 2, ToolCalls: 1, Tokens: 1937, PromptTokens: 1500, CompletionTokens: 437,
				CacheHitTokens: 1024, CacheMissTokens: 476, ReasoningTokens: 120, Credit: 0.02},
			want: "[2 步 | 1 次工具调用 | 1937 tokens（输入 1500 / 输出 437，缓存命中 1024 · 68%，推理 120，credit 0.02）]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatSummary(tc.out); got != tc.want {
				t.Fatalf("得到 %s，期望 %s", got, tc.want)
			}
		})
	}
}

func TestFormatTiming(t *testing.T) {
	for _, tc := range []struct {
		name string
		out  agent.Outcome
		want string
	}{
		{
			name: "各阶段和吞吐",
			out: agent.Outcome{
				Steps: 2, CompletionTokens: 500, TTFT: time.Second,
				Timing: agent.Timing{
					Wall: 10 * time.Second, ContextBuild: time.Second, LLM: 5 * time.Second,
					Tool: 3 * time.Second, Approval: 500 * time.Millisecond,
				},
			},
			want: "[耗时 10.00s | 上下文 1.00s | 模型 5.00s | 工具 3.00s | 确认 0.50s | 其他 0.50s | 首包均值 0.50s | 吞吐 125.0 tok/s]",
		},
		{
			name: "分项超过总耗时时其他按 0 计",
			out: agent.Outcome{
				Timing: agent.Timing{Wall: time.Second, ContextBuild: 600 * time.Millisecond, LLM: 600 * time.Millisecond},
			},
			want: "[耗时 1.00s | 上下文 0.60s | 模型 0.60s | 工具 0ms | 确认 0ms | 其他 0ms | 首包均值 0ms | 吞吐 0.0 tok/s]",
		},
		{
			name: "百毫秒以内用毫秒显示",
			out: agent.Outcome{
				Steps: 1, CompletionTokens: 50, TTFT: 50 * time.Millisecond,
				Timing: agent.Timing{Wall: 300 * time.Millisecond, ContextBuild: 2 * time.Millisecond,
					LLM: 200 * time.Millisecond, Tool: 4 * time.Millisecond, Approval: 90 * time.Millisecond},
			},
			want: "[耗时 0.30s | 上下文 2ms | 模型 0.20s | 工具 4ms | 确认 90ms | 其他 4ms | 首包均值 50ms | 吞吐 333.3 tok/s]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatTiming(tc.out); got != tc.want {
				t.Fatalf("得到 %s，期望 %s", got, tc.want)
			}
		})
	}
}
