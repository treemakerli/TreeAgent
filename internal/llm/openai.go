package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	maxAttempts  = 3
	maxToolCalls = 128
)

type OpenAI struct {
	baseURL     string
	apiKey      string
	http        *http.Client
	idleTimeout time.Duration // 连续这么久收不到数据就放弃
	backoff     time.Duration // 首次重试等待，之后翻倍
}

func NewOpenAI(baseURL, apiKey string) *OpenAI {
	return &OpenAI{
		baseURL:     strings.TrimRight(baseURL, "/"),
		apiKey:      apiKey,
		http:        &http.Client{},
		idleTimeout: 2 * time.Minute,
		backoff:     time.Second,
	}
}

// Chat 只在流开始之前重试。流中断时直接报错，避免重复输出文本。
func (c *OpenAI) Chat(ctx context.Context, req Request, onText func(string)) (Response, error) {
	req.Stream = true
	body, err := json.Marshal(req)
	if err != nil {
		return Response{}, err
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(c.idleTimeout, func() {
		cancel(fmt.Errorf("模型接口 %s 内没有返回数据", c.idleTimeout))
	})
	defer idle.Stop()

	wait := c.backoff
	for attempt := 1; ; attempt++ {
		idle.Reset(c.idleTimeout)
		started := time.Now() // 首包耗时从最后一次尝试发出请求时算起
		resp, retry, err := c.open(ctx, body)
		if err == nil {
			defer resp.Body.Close()
			out, err := readStream(resp.Body, onText, started, func() { idle.Reset(c.idleTimeout) })
			if err != nil && ctx.Err() != nil {
				err = context.Cause(ctx)
			}
			return out, err
		}
		if ctx.Err() != nil {
			return Response{}, context.Cause(ctx)
		}
		if !retry || attempt == maxAttempts {
			return Response{}, err
		}
		select {
		case <-ctx.Done():
			return Response{}, context.Cause(ctx)
		case <-time.After(wait):
			wait *= 2
		}
	}
}

func (c *OpenAI) open(ctx context.Context, body []byte) (resp *http.Response, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)

	resp, err = c.http.Do(req)
	if err != nil {
		return nil, true, err
	}
	if resp.StatusCode == http.StatusOK {
		return resp, false, nil
	}
	defer resp.Body.Close()
	detail, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	retry = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
	return nil, retry, fmt.Errorf("模型接口返回 HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(detail))
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"` // 推理模型的思考内容，按块累计到 Message.ReasoningContent
			ToolCalls        []struct {
				Index    int          `json:"index"`
				ID       string       `json:"id"`
				Function FunctionCall `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage          `json:"usage"`
	Error json.RawMessage `json:"error"`
	Msg   string          `json:"msg"`
}

// readStream 解析 SSE，把文本和按 index 分片的工具调用拼成一条完整消息。
// started 是本次请求发出的时间，用来计算首包耗时。
func readStream(r io.Reader, onText func(string), started time.Time, onData func()) (Response, error) {
	out := Response{Message: Message{Role: "assistant"}}
	var text strings.Builder
	var reasoning strings.Builder
	done := false
	firstToken := false

	// 用 Reader 而不是 Scanner：单行数据可能超过 Scanner 的默认上限。
	reader := bufio.NewReader(r)
	for !done {
		line, readErr := reader.ReadString('\n')
		onData()
		if payload, ok := strings.CutPrefix(strings.TrimSpace(line), "data:"); ok {
			payload = strings.TrimSpace(payload)
			if payload == "[DONE]" {
				done = true
			} else if payload != "" {
				hasDelta, err := applyChunk(payload, &out, &text, &reasoning, onText)
				if err != nil {
					return Response{}, err
				}
				if hasDelta && !firstToken {
					firstToken = true
					out.TTFT = time.Since(started)
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return Response{}, fmt.Errorf("读取模型流失败: %w", readErr)
		}
	}

	// 没有任何结束标记说明连接提前断开，此时工具参数可能只有一半，不能执行。
	if !done && out.FinishReason == "" {
		return Response{}, errors.New("模型流提前中断")
	}
	out.Message.Content = text.String()
	out.Message.ReasoningContent = reasoning.String()
	return out, nil
}

// applyChunk 处理一个流事件，返回其中是否带有非空增量。
func applyChunk(payload string, out *Response, text, reasoning *strings.Builder, onText func(string)) (bool, error) {
	var chunk streamChunk
	if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
		return false, fmt.Errorf("无法解析模型流: %w", err)
	}
	if len(chunk.Error) > 0 && string(chunk.Error) != "null" {
		return false, fmt.Errorf("模型流返回错误: %s", chunk.Error)
	}
	if len(chunk.Choices) == 0 && chunk.Msg != "" {
		return false, fmt.Errorf("模型流返回错误: %s", chunk.Msg)
	}
	if chunk.Usage != nil {
		out.Usage = *chunk.Usage
	}
	if len(chunk.Choices) == 0 {
		return false, nil
	}

	choice := chunk.Choices[0]
	if choice.FinishReason != "" {
		out.FinishReason = choice.FinishReason
	}
	// 推理内容往往比正文先到，也算首包。
	hasDelta := choice.Delta.Content != "" || choice.Delta.ReasoningContent != "" || len(choice.Delta.ToolCalls) > 0
	if s := choice.Delta.Content; s != "" {
		text.WriteString(s)
		if onText != nil {
			onText(s)
		}
	}
	if s := choice.Delta.ReasoningContent; s != "" {
		reasoning.WriteString(s)
	}
	for _, part := range choice.Delta.ToolCalls {
		if part.Index < 0 || part.Index >= maxToolCalls {
			return false, fmt.Errorf("工具调用 index 越界: %d", part.Index)
		}
		for len(out.Message.ToolCalls) <= part.Index {
			out.Message.ToolCalls = append(out.Message.ToolCalls, ToolCall{Type: "function"})
		}
		call := &out.Message.ToolCalls[part.Index]
		if part.ID != "" {
			call.ID = part.ID
		}
		call.Function.Name += part.Function.Name
		call.Function.Arguments += part.Function.Arguments
	}
	return hasDelta, nil
}
