package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newTestClient(t *testing.T, h http.HandlerFunc) *OpenAI {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := NewOpenAI(srv.URL, "test-key")
	c.backoff = time.Millisecond
	return c
}

func TestChatAssemblesParallelToolCalls(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("Authorization = %q", got)
		}
		var req Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Stream {
			t.Errorf("请求必须是流式: %+v, %v", req, err)
		}
		for _, s := range []string{
			`{"choices":[{"delta":{"role":"assistant","content":"看","tool_calls":[]},"finish_reason":""}],"usage":null}`,
			`{"choices":[{"delta":{"content":"一下"},"finish_reason":null}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"c0","index":0,"function":{"name":"read","arguments":""}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"","arguments":"{\"path\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"id":"c1","index":1,"function":{"name":"bash","arguments":"{}"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a\"}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10}}`,
			"[DONE]",
		} {
			fmt.Fprintf(w, "data: %s\n\n", s)
		}
	})

	var streamed strings.Builder
	got, err := c.Chat(context.Background(), Request{Model: "m"}, func(s string) { streamed.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}
	if got.Message.Content != "看一下" || streamed.String() != "看一下" {
		t.Fatalf("文本不一致: %q / %q", got.Message.Content, streamed.String())
	}
	calls := got.Message.ToolCalls
	if len(calls) != 2 || calls[0].ID != "c0" || calls[0].Function.Arguments != `{"path":"a"}` || calls[1].Function.Name != "bash" {
		t.Fatalf("工具调用拼接错误: %+v", calls)
	}
	if got.Usage.TotalTokens != 10 || got.FinishReason != "tool_calls" {
		t.Fatalf("usage/finish 错误: %+v", got)
	}
}

func TestChatRetriesServerErrorOnly(t *testing.T) {
	for _, tc := range []struct {
		status, wantCalls int
		wantErr           bool
	}{{500, 2, false}, {400, 1, true}} {
		var calls atomic.Int32
		c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 1 {
				http.Error(w, "boom", tc.status)
				return
			}
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		})
		_, err := c.Chat(context.Background(), Request{}, nil)
		if (err != nil) != tc.wantErr || int(calls.Load()) != tc.wantCalls {
			t.Errorf("status %d: err=%v calls=%d", tc.status, err, calls.Load())
		}
	}
}

func TestChatRejectsTruncatedStream(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"half\"}}]}\n\n")
	})
	if _, err := c.Chat(context.Background(), Request{}, nil); err == nil {
		t.Fatal("没有结束标记的流应报错")
	}
}

func TestChatParsesCacheUsage(t *testing.T) {
	for _, tc := range []struct {
		name          string
		usage         string
		hit, miss     int
		total, prompt int
		completion    int
	}{
		{
			name:  "DeepSeek 直接给出命中与未命中",
			usage: `{"prompt_tokens":1083,"completion_tokens":8,"total_tokens":1091,"prompt_cache_hit_tokens":896,"prompt_cache_miss_tokens":187,"prompt_tokens_details":{"cached_tokens":896}}`,
			hit:   896, miss: 187, total: 1091, prompt: 1083, completion: 8,
		},
		{
			name:  "只有 OpenAI 的 prompt_tokens_details，未命中数由输入总数推算",
			usage: `{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"prompt_tokens_details":{"cached_tokens":64}}`,
			hit:   64, miss: 36, total: 105, prompt: 100, completion: 5,
		},
		{
			name:  "接口不返回缓存字段",
			usage: `{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}`,
			hit:   0, miss: 10, total: 12, prompt: 10, completion: 2,
		},
		{
			name:  "顶层 cached_tokens 恒为 0，不能当命中数",
			usage: `{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"cached_tokens":80}`,
			hit:   0, miss: 100, total: 105, prompt: 100, completion: 5,
		},
		{
			name:  "命中数为 0 时仍取 prompt_tokens_details",
			usage: `{"prompt_tokens":50,"completion_tokens":1,"total_tokens":51,"prompt_cache_hit_tokens":0,"prompt_cache_miss_tokens":0,"prompt_tokens_details":{"cached_tokens":32}}`,
			hit:   32, miss: 18, total: 51, prompt: 50, completion: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":null}\n\n")
				fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":%s}\n\n", tc.usage)
				io.WriteString(w, "data: [DONE]\n\n")
			})
			got, err := c.Chat(context.Background(), Request{Model: "m"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			u := got.Usage
			if u.PromptTokens != tc.prompt || u.CompletionTokens != tc.completion || u.TotalTokens != tc.total {
				t.Fatalf("token 数错误: %+v", u)
			}
			if u.CachedPromptTokens() != tc.hit || u.UncachedPromptTokens() != tc.miss {
				t.Fatalf("缓存命中/未命中 = %d/%d，期望 %d/%d", u.CachedPromptTokens(), u.UncachedPromptTokens(), tc.hit, tc.miss)
			}
		})
	}
}

func TestChatParsesReasoningAndCredit(t *testing.T) {
	for _, tc := range []struct {
		name      string
		usage     string
		reasoning int
		credit    float64
	}{
		{
			name:      "OpenAI 标准的 completion_tokens_details",
			usage:     `{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30,"completion_tokens_details":{"reasoning_tokens":8},"credit":0.02}`,
			reasoning: 8, credit: 0.02,
		},
		{
			name:      "回退到 completion_thinking_tokens",
			usage:     `{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30,"completion_tokens_details":{"reasoning_tokens":0},"completion_thinking_tokens":6,"credit":0.5}`,
			reasoning: 6, credit: 0.5,
		},
		{
			name:      "接口不返回推理字段",
			usage:     `{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}`,
			reasoning: 0, credit: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":null}\n\n")
				fmt.Fprintf(w, "data: {\"choices\":[],\"usage\":%s}\n\n", tc.usage)
				io.WriteString(w, "data: [DONE]\n\n")
			})
			got, err := c.Chat(context.Background(), Request{Model: "m"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.Usage.ReasoningTokens() != tc.reasoning {
				t.Fatalf("reasoning = %d，期望 %d", got.Usage.ReasoningTokens(), tc.reasoning)
			}
			if math.Abs(got.Usage.Credit-tc.credit) > 1e-9 {
				t.Fatalf("credit = %v，期望 %v", got.Usage.Credit, tc.credit)
			}
		})
	}
}

func TestChatMeasuresTTFT(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		flush := w.(http.Flusher)
		// 只带 role 的包不算首包。
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"role":"assistant"},"finish_reason":""}]}`)
		flush.Flush()
		time.Sleep(30 * time.Millisecond)
		// 推理内容比正文先到，应当算首包。
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"reasoning_content":"想"},"finish_reason":""}]}`)
		flush.Flush()
		time.Sleep(40 * time.Millisecond)
		fmt.Fprintln(w, `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`)
		fmt.Fprintln(w, "data: [DONE]")
	})
	start := time.Now()
	got, err := c.Chat(context.Background(), Request{Model: "m"}, nil)
	total := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if got.Message.Content != "ok" {
		t.Fatalf("文本 = %q", got.Message.Content)
	}
	// 首包应在 role 包之后、正文之前出现；按正文计时的实现会接近 total。
	if got.TTFT < 15*time.Millisecond || got.TTFT > total-20*time.Millisecond {
		t.Fatalf("TTFT = %v，total = %v", got.TTFT, total)
	}
}

func TestChatNoDeltaMeansNoTTFT(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	})
	got, err := c.Chat(context.Background(), Request{Model: "m"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.TTFT != 0 {
		t.Fatalf("没有增量时 TTFT 应为 0，实际 %v", got.TTFT)
	}
}

func TestChatAccumulatesReasoningContent(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		for _, s := range []string{
			`{"choices":[{"delta":{"role":"assistant","reasoning_content":"先想"},"finish_reason":""}]}`,
			`{"choices":[{"delta":{"reasoning_content":"再想"},"finish_reason":null}]}`,
			`{"choices":[{"delta":{"content":"答"},"finish_reason":""}]}`,
			`{"choices":[{"delta":{"content":"案"},"finish_reason":"stop"}]}`,
			`[DONE]`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", s)
		}
	})
	var text strings.Builder
	got, err := c.Chat(context.Background(), Request{Model: "m"}, func(s string) { text.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}
	if got.Message.ReasoningContent != "先想再想" {
		t.Fatalf("reasoning_content = %q", got.Message.ReasoningContent)
	}
	// 思考内容不推给界面，只累计在消息里。
	if got.Message.Content != "答案" || text.String() != "答案" {
		t.Fatalf("content = %q, text = %q", got.Message.Content, text.String())
	}
}

func TestRequestJSONOmitsEmptyFields(t *testing.T) {
	data, err := json.Marshal(Request{
		Provider: "deepseek",
		Model:    "deepseek-v4-pro",
		Messages: []Message{
			{Role: "assistant", Content: "x", ReasoningContent: "想法"},
			{Role: "user", Content: "y"},
		},
		Thinking:        &Thinking{Type: "enabled"},
		ReasoningEffort: "high",
	})
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	// Provider 只在本地用来选接口，不能发给模型接口。
	if _, ok := body["provider"]; ok {
		t.Fatalf("请求体不应包含 provider: %s", data)
	}
	if body["thinking"].(map[string]any)["type"] != "enabled" || body["reasoning_effort"] != "high" {
		t.Fatalf("thinking/effort 缺失: %s", data)
	}
	msgs := body["messages"].([]any)
	if msgs[0].(map[string]any)["reasoning_content"] != "想法" {
		t.Fatalf("assistant 消息缺少 reasoning_content: %s", data)
	}
	if _, ok := msgs[1].(map[string]any)["reasoning_content"]; ok {
		t.Fatalf("没有推理内容的用户消息不应带该字段: %s", data)
	}

	plain, err := json.Marshal(Request{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"thinking", "reasoning_effort", "provider"} {
		if strings.Contains(string(plain), `"`+key+`"`) {
			t.Fatalf("未配置时不应出现 %s: %s", key, plain)
		}
	}
}

func TestSplitModelSnapshot(t *testing.T) {
	for _, tc := range []struct{ snapshot, provider, model string }{
		{"deepseek/deepseek-v4-pro", "deepseek", "deepseek-v4-pro"},
		{"copilot/deepseek-v4.1-flash-ioa", "copilot", "deepseek-v4.1-flash-ioa"},
		{"openrouter/meta/llama-3", "openrouter", "meta/llama-3"},
		{"m", "", "m"},
	} {
		provider, model := SplitModel(tc.snapshot)
		if provider != tc.provider || model != tc.model {
			t.Errorf("SplitModel(%q) = %q, %q", tc.snapshot, provider, model)
		}
		if got := ModelSnapshot(tc.provider, tc.model); got != tc.snapshot {
			t.Errorf("ModelSnapshot(%q, %q) = %q", tc.provider, tc.model, got)
		}
	}
}

func TestChatIdleTimeout(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	c.idleTimeout = 30 * time.Millisecond
	_, err := c.Chat(context.Background(), Request{}, nil)
	if err == nil || !strings.Contains(err.Error(), "没有返回数据") {
		t.Fatalf("err = %v", err)
	}
}
