package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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
