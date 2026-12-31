package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treemakerli/TreeAgent/internal/agent"
	"github.com/treemakerli/TreeAgent/internal/config"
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

func TestModelsCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home", "config.json")
	var out bytes.Buffer

	if err := runModels(path, &out, []string{"models"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "* default      copilot/deepseek-v4.1-flash-ioa\n" {
		t.Fatalf("初始列表 = %q", got)
	}

	out.Reset()
	if err := runModels(path, &out, []string{"models", "set", "reviewer", "--provider", "deepseek",
		"--model", "deepseek-v4-pro", "--thinking", "enabled", "--effort", "high"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "已设置模型 reviewer：deepseek/deepseek-v4-pro（thinking=enabled, effort=high）\n" {
		t.Fatalf("set 输出 = %q", got)
	}

	// 参数校验失败。
	if err := runModels(path, &out, []string{"models", "set", "bad", "--provider", "copilot",
		"--model", "m", "--thinking", "enabled"}); err == nil || !strings.Contains(err.Error(), "不支持 thinking") {
		t.Fatalf("非法 thinking: %v", err)
	}
	if err := runModels(path, &out, []string{"models", "set", "no-flags"}); err == nil {
		t.Fatal("缺少 --provider/--model 应报错")
	}

	out.Reset()
	if err := runModels(path, &out, []string{"models", "list"}); err != nil {
		t.Fatal(err)
	}
	want := "* default      copilot/deepseek-v4.1-flash-ioa\n" +
		"  reviewer     deepseek/deepseek-v4-pro（thinking=enabled, effort=high）\n"
	if out.String() != want {
		t.Fatalf("列表 = %q，期望 %q", out.String(), want)
	}

	out.Reset()
	if err := runModels(path, &out, []string{"models", "default"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "default（copilot/deepseek-v4.1-flash-ioa）\n" {
		t.Fatalf("默认模型 = %q", out.String())
	}
	out.Reset()
	if err := runModels(path, &out, []string{"models", "default", "reviewer"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "默认模型已设为 reviewer\n" {
		t.Fatalf("设置默认模型 = %q", out.String())
	}
	out.Reset()
	if err := runModels(path, &out, []string{"models", "default"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "reviewer（deepseek/deepseek-v4-pro）\n" {
		t.Fatalf("默认模型 = %q", out.String())
	}

	// 不能删除默认模型指向的别名。
	if err := runModels(path, &out, []string{"models", "rm", "reviewer"}); err == nil || !strings.Contains(err.Error(), "默认模型") {
		t.Fatalf("删默认模型: %v", err)
	}
	if err := runModels(path, &out, []string{"models", "default", "default"}); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runModels(path, &out, []string{"models", "rm", "reviewer"}); err != nil {
		t.Fatal(err)
	}
	if out.String() != "已删除模型 reviewer\n" {
		t.Fatalf("删除输出 = %q", out.String())
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Models["reviewer"]; ok {
		t.Fatal("删除没有落盘")
	}
	if err := runModels(path, &out, []string{"models", "nope"}); err == nil {
		t.Fatal("未知子命令应报错")
	}
}

func TestKeysCommand(t *testing.T) {
	for _, p := range config.Providers() {
		t.Setenv(p.KeyEnv, "")
	}
	path := filepath.Join(t.TempDir(), "home", "config.json")
	var out bytes.Buffer

	if err := runKeys(path, strings.NewReader(""), &out, []string{"key", "list"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"copilot", "deepseek", "未设置", "COPILOT_API_KEY", "DEEPSEEK_API_KEY"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("列表缺少 %q: %s", want, out.String())
		}
	}

	// 参数传入 key，输出不回显明文。
	out.Reset()
	if err := runKeys(path, strings.NewReader(""), &out, []string{"key", "set", "deepseek", "sk-secret-123"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "sk-secret-123") {
		t.Fatalf("输出泄漏了明文 key: %q", out.String())
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if key, err := cfg.Key("deepseek"); err != nil || key != "sk-secret-123" {
		t.Fatalf("key 未保存: %q %v", key, err)
	}
	out.Reset()
	if err := runKeys(path, strings.NewReader(""), &out, []string{"key", "list"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "已设置（来自 config.json") || strings.Contains(out.String(), "sk-secret-123") {
		t.Fatalf("列表 = %q", out.String())
	}

	// 不传 key 时从标准输入读一行。
	out.Reset()
	if err := runKeys(path, strings.NewReader("  sk-copilot  \n"), &out, []string{"key", "set", "copilot"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "sk-copilot") {
		t.Fatalf("输出泄漏了明文 key: %q", out.String())
	}
	cfg, err = config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if key, err := cfg.Key("copilot"); err != nil || key != "sk-copilot" {
		t.Fatalf("stdin 的 key 未保存: %q %v", key, err)
	}

	// 空 key 删除配置文件里的项。
	out.Reset()
	if err := runKeys(path, strings.NewReader(""), &out, []string{"key", "set", "deepseek", ""}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "已删除 deepseek") {
		t.Fatalf("删除输出 = %q", out.String())
	}
	cfg, err = config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.KeySource("deepseek") != "" {
		t.Fatal("key 没有删除")
	}

	// 环境变量优先并提示，同样不回显明文。
	t.Setenv("DEEPSEEK_API_KEY", "env-secret")
	out.Reset()
	if err := runKeys(path, strings.NewReader(""), &out, []string{"key", "set", "deepseek", "cfg-secret"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "注意：环境变量 DEEPSEEK_API_KEY 已设置") ||
		strings.Contains(out.String(), "cfg-secret") || strings.Contains(out.String(), "env-secret") {
		t.Fatalf("环境变量提示 = %q", out.String())
	}

	if err := runKeys(path, strings.NewReader(""), &out, []string{"key", "set", "openai", "k"}); err == nil {
		t.Fatal("未知 provider 应报错")
	}
	if err := runKeys(path, strings.NewReader(""), &out, []string{"key", "nope"}); err == nil {
		t.Fatal("未知子命令应报错")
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
