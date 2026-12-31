package llm

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// newFixedClient 返回一个只回固定文本的假接口，同时记录收到的 Authorization 和模型名。
func newFixedClient(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `data: {"choices":[{"delta":{"content":%q},"finish_reason":"stop"}]}`+"\n\n", r.Header.Get("Authorization"))
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRouterDispatchesByProvider(t *testing.T) {
	a, b := newFixedClient(t), newFixedClient(t)
	targets := map[string]Target{
		"a": {BaseURL: a.URL, APIKey: "key-a"},
		"b": {BaseURL: b.URL, APIKey: "key-b"},
	}
	var mu sync.Mutex
	lookups := []string{}
	router := NewRouter(func(provider string) (Target, error) {
		mu.Lock()
		lookups = append(lookups, provider)
		mu.Unlock()
		target, ok := targets[provider]
		if !ok {
			return Target{}, fmt.Errorf("未知的 provider %q", provider)
		}
		return target, nil
	})

	for provider, want := range map[string]string{"a": "Bearer key-a", "b": "Bearer key-b"} {
		resp, err := router.Chat(context.Background(), Request{Provider: provider, Model: "m"}, nil)
		if err != nil {
			t.Fatalf("%s: %v", provider, err)
		}
		if resp.Message.Content != want {
			t.Fatalf("%s 请求打到了别的接口: %q", provider, resp.Message.Content)
		}
	}

	// 改密钥后复用 Router 也应立即生效。
	targets["a"] = Target{BaseURL: a.URL, APIKey: "new-key"}
	resp, err := router.Chat(context.Background(), Request{Provider: "a", Model: "m"}, nil)
	if err != nil || resp.Message.Content != "Bearer new-key" {
		t.Fatalf("新密钥未生效: %+v, %v", resp, err)
	}

	if _, err := router.Chat(context.Background(), Request{Provider: "c", Model: "m"}, nil); err == nil || !strings.Contains(err.Error(), "未知") {
		t.Fatalf("未知 provider: %v", err)
	}
	if _, err := router.Chat(context.Background(), Request{Model: "m"}, nil); err == nil {
		t.Fatal("缺少 provider 应报错")
	}
	if len(lookups) != 4 {
		t.Fatalf("lookups = %v", lookups)
	}
}

func TestRouterConcurrent(t *testing.T) {
	a := newFixedClient(t)
	router := NewRouter(func(string) (Target, error) {
		return Target{BaseURL: a.URL, APIKey: "k"}, nil
	})
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Go(func() {
			resp, err := router.Chat(context.Background(), Request{Provider: "a", Model: "m"}, nil)
			if err == nil && resp.Message.Content != "Bearer k" {
				err = fmt.Errorf("响应不对: %q", resp.Message.Content)
			}
			if err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
