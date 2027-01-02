package acp

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treemakerli/TreeAgent/internal/config"
	"github.com/treemakerli/TreeAgent/internal/llm"
	"github.com/treemakerli/TreeAgent/internal/session"
)

// scripted 按顺序返回预设回复，全程离线。
type scripted struct {
	replies  []llm.Message
	usage    []llm.Usage // 为空或超出长度时每轮固定 10 tokens
	n        int
	requests []llm.Request // 按顺序记录收到的请求
}

// defaultTestModel 是默认配置里 default 别名的模型快照。
const defaultTestModel = "copilot/deepseek-v4.1-flash-ioa"

func (c *scripted) Chat(ctx context.Context, req llm.Request, onText func(string)) (llm.Response, error) {
	c.requests = append(c.requests, req)
	if len(c.replies) == 0 {
		return llm.Response{}, errors.New("模型接口故障")
	}
	m := c.replies[0]
	c.replies = c.replies[1:]
	usage := llm.Usage{TotalTokens: 10}
	if c.n < len(c.usage) {
		usage = c.usage[c.n]
	}
	c.n++
	if m.Content != "" {
		onText(m.Content)
	}
	return llm.Response{Message: m, Usage: usage}, nil
}

func say(text string) llm.Message { return llm.Message{Role: "assistant", Content: text} }

func use(id, name, args string) llm.Message {
	return llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{
		{ID: id, Type: "function", Function: llm.FunctionCall{Name: name, Arguments: args}},
	}}
}

// client 扮演图形客户端，像真实进程一样只通过两根管道和 Server 通信。
type client struct {
	t    *testing.T
	in   *io.PipeWriter
	msgs chan message
	done chan error
}

func start(t *testing.T, dbPath string, replies ...llm.Message) *client {
	t.Helper()
	return startWith(t, dbPath, &scripted{replies: replies})
}

func startWith(t *testing.T, dbPath string, model llm.Client) *client {
	t.Helper()
	store, err := session.OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// 没有指定配置时用默认配置（copilot 的 deepseek-v4.1-flash-ioa）。
	configPath := filepath.Join(filepath.Dir(dbPath), "config.json")
	if _, err := config.Load(configPath); err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &client{t: t, in: inW, msgs: make(chan message, 100), done: make(chan error, 1)}
	server := &Server{Store: store, Client: model, ConfigPath: configPath, MaxSteps: 3}
	go func() {
		err := server.Serve(context.Background(), inR, outW)
		store.Close()
		outW.Close()
		c.done <- err
	}()
	go func() {
		defer close(c.msgs)
		reader := bufio.NewReader(outR)
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return
			}
			var m message
			if err := json.Unmarshal(line, &m); err != nil || m.JSONRPC != "2.0" {
				t.Errorf("stdout 出现了非协议内容: %s", line)
			}
			c.msgs <- m
		}
	}()
	t.Cleanup(c.close)
	return c
}

// close 模拟客户端退出，Server 应当自行结束。
func (c *client) close() {
	c.in.Close()
	select {
	case err := <-c.done:
		if err != nil {
			c.t.Error(err)
		}
		c.done <- nil // 允许重复调用
	case <-time.After(5 * time.Second):
		c.t.Error("客户端退出后 Server 没有结束")
	}
}

func (c *client) send(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, line+"\n"); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) next() message {
	c.t.Helper()
	select {
	case m, ok := <-c.msgs:
		if !ok {
			c.t.Fatal("连接已关闭")
		}
		return m
	case <-time.After(5 * time.Second):
		c.t.Fatal("等待消息超时")
	}
	panic("unreachable")
}

func (c *client) request(id, method string, params any) {
	c.t.Helper()
	c.send(string(encode(message{JSONRPC: "2.0", ID: json.RawMessage(id), Method: method, Params: encode(params)})))
}

// until 读到指定请求的回复为止，返回回复和途中的更新摘要。
func (c *client) until(id string) (message, []string) {
	c.t.Helper()
	var seen []string
	for {
		m := c.next()
		switch {
		case m.Method == "session/update":
			seen = append(seen, summary(c.t, m))
		case string(m.ID) == id && m.Method == "":
			return m, seen
		default:
			c.t.Fatalf("意外的消息: %s", encode(m))
		}
	}
}

func summary(t *testing.T, m message) string {
	t.Helper()
	var p struct {
		Update struct {
			SessionUpdate, ToolCallID, Status string
			Content                           json.RawMessage
		}
	}
	if err := json.Unmarshal(m.Params, &p); err != nil {
		t.Fatal(err)
	}
	u := p.Update
	if strings.HasSuffix(u.SessionUpdate, "_chunk") {
		var block contentBlock
		json.Unmarshal(u.Content, &block)
		return u.SessionUpdate + " " + block.Text
	}
	return u.SessionUpdate + " " + u.ToolCallID + " " + u.Status
}

// untilRaw 读到指定请求的回复为止，返回回复和期间的原始 session/update 参数。
func (c *client) untilRaw(id string) (message, []json.RawMessage) {
	c.t.Helper()
	var updates []json.RawMessage
	for {
		m := c.next()
		switch {
		case m.Method == "session/update":
			updates = append(updates, m.Params)
		case string(m.ID) == id && m.Method == "":
			return m, updates
		default:
			c.t.Fatalf("意外的消息: %s", encode(m))
		}
	}
}

// updateTraceID 取出 session/update 的 update._meta.treeagent.traceId，没有时返回空串。
func updateTraceID(t *testing.T, params json.RawMessage) string {
	t.Helper()
	var p struct {
		Update struct {
			Meta *struct {
				TreeAgent struct {
					TraceID string `json:"traceId"`
				} `json:"treeagent"`
			} `json:"_meta"`
		} `json:"update"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		t.Fatal(err)
	}
	if p.Update.Meta == nil {
		return ""
	}
	return p.Update.Meta.TreeAgent.TraceID
}

func (c *client) newSession(cwd string) string {
	c.t.Helper()
	c.request("1", "session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
	m, _ := c.until("1")
	var r newSessionResult
	if m.Error != nil || json.Unmarshal(m.Result, &r) != nil || r.SessionID == "" {
		c.t.Fatalf("新建会话失败: %s", encode(m))
	}
	return r.SessionID
}

func (c *client) prompt(id, sessionID, text string) {
	c.t.Helper()
	c.request(id, "session/prompt", promptParams{SessionID: sessionID, Prompt: []contentBlock{{Type: "text", Text: text}}})
}

func (c *client) wantStop(id, reason string) []string {
	c.t.Helper()
	m, seen := c.until(id)
	var r promptResult
	if m.Error != nil || json.Unmarshal(m.Result, &r) != nil || r.StopReason != reason {
		c.t.Fatalf("应以 %s 结束: %s", reason, encode(m))
	}
	return seen
}

func (c *client) wantError(id string, code int) {
	c.t.Helper()
	if m, _ := c.until(id); m.Error == nil || m.Error.Code != code {
		c.t.Fatalf("应返回错误 %d: %s", code, encode(m))
	}
}

func equal(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("得到:\n%s\n期望:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// waitPermission 读到权限请求为止。
func (c *client) waitPermission() (message, permissionParams) {
	c.t.Helper()
	for {
		m := c.next()
		if m.Method == "session/update" {
			continue
		}
		var p permissionParams
		if m.Method != "session/request_permission" || json.Unmarshal(m.Params, &p) != nil {
			c.t.Fatalf("应请求权限: %s", encode(m))
		}
		return m, p
	}
}

func (c *client) answer(m message, outcome string) {
	c.t.Helper()
	c.send(string(encode(message{JSONRPC: "2.0", ID: m.ID, Result: json.RawMessage(`{"outcome":` + outcome + `}`)})))
}

func TestInitialize(t *testing.T) {
	c := start(t, filepath.Join(t.TempDir(), "a.db"))
	c.request(`"字符串 id"`, "initialize", map[string]any{"protocolVersion": 99})
	m, _ := c.until(`"字符串 id"`)
	var r initializeResult
	if json.Unmarshal(m.Result, &r) != nil || r.ProtocolVersion != 1 || !r.AgentCapabilities.LoadSession {
		t.Fatalf("%s", encode(m))
	}
}

func TestApproveThenReload(t *testing.T) {
	db, cwd := filepath.Join(t.TempDir(), "a.db"), t.TempDir()
	file := filepath.Join(cwd, "a.txt")
	if err := os.WriteFile(file, []byte("旧"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := start(t, db, use("w", "write", `{"path":"a.txt","content":"新"}`), say("改好了"))
	id := c.newSession(cwd)
	c.prompt("2", id, "改一下")

	m, p := c.waitPermission()
	diff := p.ToolCall.Content[0]
	if diff.Path != file || *diff.OldText != "旧" || *diff.NewText != "新" {
		t.Fatalf("确认前应看到完整改动: %s", encode(p))
	}
	if data, _ := os.ReadFile(file); string(data) != "旧" {
		t.Fatal("确认之前就写了文件")
	}
	c.answer(m, `{"outcome":"selected","optionId":"allow"}`)
	equal(t, c.wantStop("2", "end_turn"),
		"tool_call_update w in_progress", "tool_call_update w completed", "agent_message_chunk 改好了")
	if data, _ := os.ReadFile(file); string(data) != "新" {
		t.Fatalf("允许后没有写入: %q", data)
	}
	c.close()

	// 换一个进程重新打开，历史应当一致。
	c = start(t, db)
	c.request("1", "session/list", map[string]any{"cwd": cwd})
	listed, _ := c.until("1")
	var list listSessionsResult
	if json.Unmarshal(listed.Result, &list) != nil || len(list.Sessions) != 1 || list.Sessions[0].Title != "改一下" {
		t.Fatalf("%s", encode(listed))
	}
	c.request("2", "session/load", map[string]any{"sessionId": id, "cwd": cwd, "mcpServers": []any{}})
	loaded, seen := c.until("2")
	if loaded.Error != nil {
		t.Fatal(loaded.Error)
	}
	equal(t, seen, "user_message_chunk 改一下", "tool_call w completed", "agent_message_chunk 改好了")
}

func TestOnlyExplicitAllowExecutes(t *testing.T) {
	for _, outcome := range []string{
		`{"outcome":"selected","optionId":"reject"}`,
		`{"outcome":"selected","optionId":"没见过的选项"}`,
		`{"outcome":"cancelled"}`,
		`"格式不对"`,
	} {
		cwd := t.TempDir()
		c := start(t, filepath.Join(t.TempDir(), "a.db"), use("b", "bash", `{"command":"touch x"}`), say("好"))
		c.prompt("2", c.newSession(cwd), "go")
		m, p := c.waitPermission()
		if p.ToolCall.Title != "touch x" {
			t.Fatalf("应展示完整命令: %s", encode(p))
		}
		c.answer(m, outcome)
		equal(t, c.wantStop("2", "end_turn"), "tool_call_update b failed", "agent_message_chunk 好")
		if _, err := os.Stat(filepath.Join(cwd, "x")); err == nil {
			t.Fatalf("%s 不应执行", outcome)
		}
	}
}

func TestCancelWhileWaitingForPermission(t *testing.T) {
	c := start(t, filepath.Join(t.TempDir(), "a.db"), use("b", "bash", `{"command":"true"}`), say("继续"))
	id := c.newSession(t.TempDir())
	c.prompt("2", id, "go")
	m, _ := c.waitPermission()

	c.prompt("3", id, "插队")
	c.wantError("3", codeInvalidRequest)

	c.send(`{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"` + id + `"}}`)
	c.wantStop("2", "cancelled")
	c.answer(m, `{"outcome":"cancelled"}`) // 迟到的回复不应有影响

	c.prompt("4", id, "继续")
	equal(t, c.wantStop("4", "end_turn"), "agent_message_chunk 继续")
}

func TestClientExitStopsRunningCommand(t *testing.T) {
	cwd := t.TempDir()
	c := start(t, filepath.Join(t.TempDir(), "a.db"), use("b", "bash", `{"command":"touch started; sleep 3; touch finished"}`))
	c.prompt("2", c.newSession(cwd), "go")
	m, _ := c.waitPermission()
	c.answer(m, `{"outcome":"selected","optionId":"allow"}`)
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(cwd, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("命令没有开始")
		}
	}

	began := time.Now()
	c.close()
	if time.Since(began) > 2*time.Second {
		t.Fatal("没有中断正在执行的命令")
	}
}

func TestFailuresAreErrorsNotStopReasons(t *testing.T) {
	c := start(t, filepath.Join(t.TempDir(), "a.db"))
	id := c.newSession(t.TempDir())
	c.prompt("2", id, "go")
	c.wantError("2", codeInternal)

	loop := use("r", "read", `{"path":"."}`)
	c = start(t, filepath.Join(t.TempDir(), "b.db"), loop, loop, loop)
	c.prompt("2", c.newSession(t.TempDir()), "go")
	c.wantStop("2", "max_turn_requests")
}

func TestRejectsBadInput(t *testing.T) {
	c := start(t, filepath.Join(t.TempDir(), "a.db"))
	cwd := t.TempDir()
	for _, tc := range []struct {
		method string
		params any
		code   int
	}{
		{"session/new", map[string]any{"cwd": "relative"}, codeInvalidParams},
		{"session/new", map[string]any{"cwd": filepath.Join(cwd, "没有")}, codeInvalidParams},
		{"session/new", map[string]any{"cwd": cwd, "mcpServers": []any{map[string]any{"name": "x"}}}, codeInvalidParams},
		{"session/new", []int{1}, codeInvalidParams},
		{"session/load", map[string]any{"cwd": cwd, "sessionId": "没有"}, codeNotFound},
		{"session/prompt", promptParams{SessionID: "没有", Prompt: []contentBlock{{Type: "text", Text: "x"}}}, codeNotFound},
		{"session/prompt", promptParams{SessionID: "没有"}, codeInvalidParams},
		{"session/prompt", promptParams{Prompt: []contentBlock{{Type: "image"}}}, codeInvalidParams},
		{"session/fork", nil, codeMethodNotFound},
	} {
		c.request("7", tc.method, tc.params)
		c.wantError("7", tc.code)
	}

	c.send(`{坏的`)
	c.wantError("null", codeParse)
	c.send(`{"jsonrpc":"2.0","method":"没听过的通知"}`)
	c.newSession(cwd) // 出错之后连接仍然可用
}

func TestPromptMetaReportsCacheUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	c := startWith(t, path, &scripted{
		replies: []llm.Message{use("r", "read", `{"path":"."}`), say("好")},
		usage: []llm.Usage{
			{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110, PromptCacheHitTokens: 0, PromptCacheMissTokens: 100,
				CompletionTokensDetails: &llm.CompletionTokensDetails{ReasoningTokens: 4}, Credit: 0.01},
			{PromptTokens: 200, CompletionTokens: 20, TotalTokens: 220, PromptCacheHitTokens: 192, PromptCacheMissTokens: 8,
				CompletionThinkingTokens: 6, Credit: 0.02},
		},
	})
	c.prompt("2", c.newSession(t.TempDir()), "go")
	m, _ := c.until("2")
	if m.Error != nil {
		t.Fatalf("%s", encode(m))
	}
	var r promptResult
	if err := json.Unmarshal(m.Result, &r); err != nil {
		t.Fatal(err)
	}
	if r.StopReason != "end_turn" {
		t.Fatalf("stopReason = %q", r.StopReason)
	}
	stats := r.Meta.Stats
	if stats.Steps != 2 || stats.ToolCalls != 1 || stats.Tokens != 330 ||
		stats.PromptTokens != 300 || stats.CompletionTokens != 30 ||
		stats.CacheHitTokens != 192 || stats.CacheMissTokens != 108 ||
		stats.ReasoningTokens != 10 || stats.TTFTMs != 0 || math.Abs(stats.Credit-0.03) > 1e-9 {
		t.Fatalf("stats = %+v", stats)
	}
	if !isHexID(stats.TraceID, 32) {
		t.Fatalf("traceId = %q", stats.TraceID)
	}

	// traceId 就是落库的任务 ID，根 span 也在这个 trace 下。
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var runs, rootSpans int
	if err := db.QueryRow(`SELECT COUNT(*) FROM runs WHERE trace_id = ?`, stats.TraceID).Scan(&runs); err != nil || runs != 1 {
		t.Fatalf("runs trace = %d, %v", runs, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM spans WHERE trace_id = ? AND kind = 'run'`, stats.TraceID).Scan(&rootSpans); err != nil || rootSpans != 1 {
		t.Fatalf("root spans = %d, %v", rootSpans, err)
	}

	// 时间类字段值随机器不同，只检查字段齐全且能解析成数字。
	var raw struct {
		Meta struct {
			TreeAgent map[string]json.RawMessage `json:"treeagent"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(m.Result, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"steps", "toolCalls", "tokens", "promptTokens", "completionTokens", "cacheHitTokens", "cacheMissTokens",
		"reasoningTokens", "credit", "ttftMs", "throughput",
		"wallMs", "contextBuildMs", "llmMs", "toolMs", "approvalMs", "overheadMs",
	} {
		var v float64
		if data, ok := raw.Meta.TreeAgent[key]; !ok || json.Unmarshal(data, &v) != nil {
			t.Errorf("_meta.treeagent 缺少数字字段 %s: %s", key, encode(m))
		}
	}
	if len(raw.Meta.TreeAgent) != 18 {
		t.Errorf("_meta.treeagent 字段数 = %d，期望 18: %s", len(raw.Meta.TreeAgent), encode(m))
	}
}

func TestLoadReplaysTraceMeta(t *testing.T) {
	db, cwd := filepath.Join(t.TempDir(), "a.db"), t.TempDir()
	c := start(t, db, say("一"), use("r", "read", `{"path":"."}`), say("二"))
	id := c.newSession(cwd)

	// 实时任务的 update 不带 _meta，traceId 在 prompt 回复里。
	c.prompt("2", id, "第一次")
	m, live := c.untilRaw("2")
	if m.Error != nil {
		t.Fatalf("%s", encode(m))
	}
	var pr promptResult
	if err := json.Unmarshal(m.Result, &pr); err != nil {
		t.Fatal(err)
	}
	trace1 := pr.Meta.Stats.TraceID
	if len(live) != 1 {
		t.Fatalf("实时 update 数 = %d", len(live))
	}
	for _, u := range live {
		if got := updateTraceID(t, u); got != "" {
			t.Fatalf("实时 update 不应带 traceId: %s", u)
		}
	}

	c.prompt("3", id, "第二次")
	m, _ = c.untilRaw("3")
	if m.Error != nil {
		t.Fatalf("%s", encode(m))
	}
	if err := json.Unmarshal(m.Result, &pr); err != nil {
		t.Fatal(err)
	}
	trace2 := pr.Meta.Stats.TraceID
	if !isHexID(trace1, 32) || !isHexID(trace2, 32) || trace1 == trace2 {
		t.Fatalf("traceId = %q %q", trace1, trace2)
	}
	c.close()

	// 换一个进程加载历史：回复带 configOptions，重放的每条 update 带上所属任务的 traceId。
	c = start(t, db)
	c.request("2", "session/load", map[string]any{"sessionId": id, "cwd": cwd, "mcpServers": []any{}})
	loaded, replayed := c.untilRaw("2")
	if loaded.Error != nil {
		t.Fatalf("%s", encode(loaded))
	}
	var loadedResult loadSessionResult
	if err := json.Unmarshal(loaded.Result, &loadedResult); err != nil || len(loadedResult.ConfigOptions) != 1 {
		t.Fatalf("session/load 回复 = %s", loaded.Result)
	}
	want := []string{trace1, trace1, trace2, trace2, trace2}
	if len(replayed) != len(want) {
		t.Fatalf("重放 update 数 = %d，期望 %d", len(replayed), len(want))
	}
	for i, u := range replayed {
		if got := updateTraceID(t, u); got != want[i] {
			t.Fatalf("第 %d 条 update 的 traceId = %q，期望 %q: %s", i+1, got, want[i], u)
		}
	}
}

func TestSessionStats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	c := startWith(t, path, &scripted{
		replies: []llm.Message{use("r", "read", `{"path":"."}`), say("好")},
		usage: []llm.Usage{
			{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110, PromptCacheHitTokens: 0, PromptCacheMissTokens: 100,
				CompletionTokensDetails: &llm.CompletionTokensDetails{ReasoningTokens: 4}, Credit: 0.01},
			{PromptTokens: 200, CompletionTokens: 20, TotalTokens: 220, PromptCacheHitTokens: 192, PromptCacheMissTokens: 8,
				CompletionThinkingTokens: 6, Credit: 0.02},
		},
	})
	id := c.newSession(t.TempDir())
	c.prompt("2", id, "go")
	m, _ := c.until("2")
	var pr promptResult
	if m.Error != nil || json.Unmarshal(m.Result, &pr) != nil {
		t.Fatalf("%s", encode(m))
	}
	promptStats := pr.Meta.Stats

	c.request("3", "session/stats", map[string]any{"sessionId": id, "traceId": promptStats.TraceID})
	m, _ = c.until("3")
	if m.Error != nil {
		t.Fatalf("%s", encode(m))
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(m.Result, &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"traceId", "sessionId", "model", "startedAt", "finishedAt", "stopReason", "status",
		"steps", "toolCalls", "tokens", "promptTokens", "completionTokens", "cacheHitTokens", "cacheMissTokens",
		"reasoningTokens", "credit", "ttftMs", "throughput",
		"wallMs", "contextBuildMs", "llmMs", "toolMs", "approvalMs", "overheadMs",
		"rounds", "tools", "spans",
	} {
		if _, ok := raw[key]; !ok {
			t.Errorf("session/stats 缺少字段 %s: %s", key, m.Result)
		}
	}
	if len(raw) != 27 {
		t.Errorf("session/stats 字段数 = %d，期望 27: %s", len(raw), m.Result)
	}

	var st runStats
	if err := json.Unmarshal(m.Result, &st); err != nil {
		t.Fatal(err)
	}
	if st.TraceID != promptStats.TraceID || st.SessionID != id || st.Model != defaultTestModel ||
		st.StopReason != "end_turn" || st.Status != "ok" || st.StartedAt == "" || st.FinishedAt == "" {
		t.Fatalf("stats = %+v", st)
	}
	// 汇总字段与 prompt 回复里的 _meta.treeagent 一致。
	if st.Steps != promptStats.Steps || st.ToolCalls != promptStats.ToolCalls || st.Tokens != promptStats.Tokens ||
		st.PromptTokens != 300 || st.CompletionTokens != 30 || st.CacheHitTokens != 192 || st.CacheMissTokens != 108 ||
		st.ReasoningTokens != 10 || math.Abs(st.Credit-0.03) > 1e-9 || st.TTFTMs != promptStats.TTFTMs {
		t.Fatalf("汇总 = %+v", st)
	}
	if st.WallMs != st.ContextBuildMs+st.LLMMs+st.ToolMs+st.ApprovalMs+st.OverheadMs {
		t.Fatalf("耗时 = %+v", st.turnStats)
	}

	if len(st.Rounds) != 2 {
		t.Fatalf("rounds = %+v", st.Rounds)
	}
	r1, r2 := st.Rounds[0], st.Rounds[1]
	if r1.Index != 1 || r1.TotalTokens != 110 || r1.PromptTokens != 100 || r1.CompletionTokens != 10 ||
		r1.CacheHitTokens != 0 || r1.CacheMissTokens != 100 || r1.ReasoningTokens != 4 || math.Abs(r1.Credit-0.01) > 1e-9 {
		t.Fatalf("round 1 = %+v", r1)
	}
	if r2.Index != 2 || r2.TotalTokens != 220 || r2.CacheHitTokens != 192 || r2.CacheMissTokens != 8 ||
		r2.ReasoningTokens != 6 || math.Abs(r2.Credit-0.02) > 1e-9 || !isHexID(r1.SpanID, 16) || r1.SpanID == r2.SpanID {
		t.Fatalf("round 2 = %+v", r2)
	}

	if len(st.Tools) != 1 || st.Tools[0].Name != "read" || st.Tools[0].Calls != 1 || st.Tools[0].Errors != 0 ||
		st.Tools[0].TotalMs != st.Tools[0].MaxMs || st.Tools[0].AvgMs != st.Tools[0].TotalMs {
		t.Fatalf("tools = %+v", st.Tools)
	}

	kinds := map[string]int{}
	llmSpans := map[string]bool{}
	var root *spanStats
	for i := range st.Spans {
		sp := st.Spans[i]
		kinds[sp.Kind]++
		if sp.Kind == "llm" {
			llmSpans[sp.SpanID] = true
		}
		if sp.Kind == "run" {
			root = &st.Spans[i]
		}
	}
	if kinds["run"] != 1 || kinds["step"] != 2 || kinds["llm"] != 2 || kinds["tool"] != 1 || kinds["context_build"] != 3 {
		t.Fatalf("spans kinds = %v", kinds)
	}
	if root == nil || root.ParentSpanID != nil || root.OffsetMs != 0 || root.Status != "ok" {
		t.Fatalf("根 span = %+v", root)
	}
	if !llmSpans[r1.SpanID] || !llmSpans[r2.SpanID] {
		t.Fatalf("rounds 的 spanId 应对应 llm span: %+v", st.Rounds)
	}
	var rawSpans []map[string]json.RawMessage
	if err := json.Unmarshal(raw["spans"], &rawSpans); err != nil || len(rawSpans) != len(st.Spans) {
		t.Fatalf("spans 元素格式不对: %s", raw["spans"])
	}
	foundRoot := false
	for _, sp := range rawSpans {
		if len(sp) != 7 {
			t.Fatalf("span 字段数 = %d，期望 7: %v", len(sp), sp)
		}
		if string(sp["kind"]) == `"run"` {
			foundRoot = true
			if string(sp["parentSpanId"]) != "null" {
				t.Fatalf("根 span 的 parentSpanId 应为 null: %v", sp)
			}
		}
	}
	if !foundRoot {
		t.Fatalf("spans 里没有根 span: %s", raw["spans"])
	}

	// 参数缺失、任务不存在、任务不属于该会话。
	c.request("4", "session/stats", map[string]any{"sessionId": id})
	c.wantError("4", codeInvalidParams)
	c.request("5", "session/stats", map[string]any{"sessionId": id, "traceId": strings.Repeat("0", 32)})
	c.wantError("5", codeNotFound)
	c.request("6", "session/stats", map[string]any{"sessionId": "00000000", "traceId": promptStats.TraceID})
	c.wantError("6", codeNotFound)

	// 未收尾的任务（比如进程被杀）没有统计。
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	unfinished := strings.Repeat("a", 32)
	if _, err := db.Exec(`INSERT INTO runs (trace_id, session_id, user_seq, created_at) VALUES (?, ?, 0, ?)`,
		unfinished, id, "2026-12-31T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	c.request("7", "session/stats", map[string]any{"sessionId": id, "traceId": unfinished})
	c.wantError("7", codeInvalidRequest)
}

func isHexID(s string, n int) bool {
	if len(s) != n {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func TestPromptText(t *testing.T) {
	got, err := promptText([]contentBlock{
		{Type: "text", Text: "看看 "},
		{Type: "resource_link", Name: "main.go", URI: "file:///w/%E7%9B%AE%E5%BD%95/main.go#L1:9"},
	})
	if err != nil || got != "看看 [main.go](/w/目录/main.go#L1:9)" {
		t.Fatalf("%q %v", got, err)
	}
}
