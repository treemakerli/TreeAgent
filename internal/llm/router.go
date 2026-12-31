package llm

import (
	"context"
	"errors"
	"sync"
)

// Target 是一个模型接口的地址和密钥。
type Target struct {
	BaseURL string
	APIKey  string
}

// Router 按请求里的 Provider 选择接口，实现 Client。
// 可以同时被多个会话共用；lookup 每次请求前都会调用，改了密钥或配置立即生效。
type Router struct {
	lookup  func(provider string) (Target, error)
	mu      sync.Mutex
	clients map[string]routerClient
}

type routerClient struct {
	target Target
	client *OpenAI
}

// NewRouter 用 lookup 按 provider 查接口配置。
func NewRouter(lookup func(provider string) (Target, error)) *Router {
	return &Router{lookup: lookup, clients: map[string]routerClient{}}
}

// Chat 把请求转给 provider 对应的接口。请求里的 Provider 由 agent 从模型快照拆出。
func (r *Router) Chat(ctx context.Context, req Request, onText func(string)) (Response, error) {
	if req.Provider == "" {
		return Response{}, errors.New("请求缺少模型接口 provider")
	}
	target, err := r.lookup(req.Provider)
	if err != nil {
		return Response{}, err
	}
	c := r.client(req.Provider, target)
	return c.Chat(ctx, req, onText)
}

// client 复用同一个接口的 HTTP 客户端，配置变化时重建。
func (r *Router) client(provider string, target Target) *OpenAI {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cached, ok := r.clients[provider]; ok && cached.target == target {
		return cached.client
	}
	c := NewOpenAI(target.BaseURL, target.APIKey)
	r.clients[provider] = routerClient{target: target, client: c}
	return c
}
