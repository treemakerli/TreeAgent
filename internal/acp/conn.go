package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"sync"
)

// message 是一条 JSON-RPC 2.0 消息，三种用途靠字段区分：
//
//	请求  有 method 和 id，对方必须回复
//	通知  有 method 没有 id，不需要回复
//	回复  没有 method，id 对应之前的请求，result 和 error 二选一
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"` // 可以是数字或字符串，回复时原样带回
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Message }

const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
	codeNotFound       = -32002 // ACP 定义：资源不存在
)

func errorf(code int, format string, args ...any) *rpcError {
	return &rpcError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// conn 负责往外写消息，并把客户端的回复交给等待它的 call。
type conn struct {
	mu      sync.Mutex
	out     io.Writer
	nextID  int
	waiting map[string]chan message // 已发出、还没收到回复的请求
}

func newConn(out io.Writer) *conn {
	return &conn{out: out, waiting: map[string]chan message{}}
}

// send 写一条消息，一条一行。多个会话会同时写，所以要加锁。
func (c *conn) send(m message) {
	m.JSONRPC = "2.0"
	data := append(encode(m), '\n')
	c.mu.Lock()
	defer c.mu.Unlock()
	// 写失败说明客户端已经退出，读取端会随之收到 EOF 并负责收尾。
	c.out.Write(data)
}

func (c *conn) notify(method string, params any) {
	c.send(message{Method: method, Params: encode(params)})
}

func (c *conn) reply(id json.RawMessage, result any, err *rpcError) {
	if err != nil {
		c.send(message{ID: id, Error: err})
		return
	}
	c.send(message{ID: id, Result: encode(result)})
}

// call 向客户端发请求并等待回复，ctx 取消时放弃等待。
func (c *conn) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	answer := make(chan message, 1)
	c.mu.Lock()
	c.nextID++
	id := strconv.Itoa(c.nextID)
	c.waiting[id] = answer
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.waiting, id)
		c.mu.Unlock()
	}()

	c.send(message{ID: json.RawMessage(id), Method: method, Params: encode(params)})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case m := <-answer:
		if m.Error != nil {
			return nil, m.Error
		}
		return m.Result, nil
	}
}

// resolve 处理客户端的回复。没有人在等的回复直接丢弃，比如中断之后才到的确认。
func (c *conn) resolve(m message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if answer, ok := c.waiting[string(m.ID)]; ok {
		delete(c.waiting, string(m.ID))
		answer <- m
	}
}

// encode 只用于本包定义的类型，失败说明代码有错。
func encode(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}
