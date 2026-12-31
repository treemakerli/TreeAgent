package acp

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/treemakerli/TreeAgent/internal/config"
	"github.com/treemakerli/TreeAgent/internal/llm"
)

// writeModelConfig 在临时目录建一份带 default 和 reviewer 两个别名的配置。
func writeModelConfig(t *testing.T, dbPath string) string {
	t.Helper()
	configPath := filepath.Join(filepath.Dir(dbPath), "config.json")
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	err = cfg.SetModel("reviewer", config.Model{
		Provider: "deepseek", Model: "deepseek-v4-pro", Thinking: "enabled", Effort: "high",
	})
	if err != nil {
		t.Fatal(err)
	}
	return configPath
}

func TestConfigOptionsAndSwitchModel(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "a.db")
	writeModelConfig(t, dbPath)
	cwd := t.TempDir()
	fake := &scripted{replies: []llm.Message{say("第一轮"), say("第二轮")}}
	c := startWith(t, dbPath, fake)

	// session/new 返回模型下拉，当前值是默认模型的别名。
	c.request("1", "session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
	m, _ := c.until("1")
	var created newSessionResult
	if m.Error != nil || json.Unmarshal(m.Result, &created) != nil || created.SessionID == "" {
		t.Fatalf("session/new = %s", encode(m))
	}
	if len(created.ConfigOptions) != 1 {
		t.Fatalf("configOptions = %+v", created.ConfigOptions)
	}
	opt := created.ConfigOptions[0]
	if opt.ID != "model" || opt.Name != "模型" || opt.Category != "model" || opt.Type != "select" || opt.CurrentValue != "default" {
		t.Fatalf("配置项 = %+v", opt)
	}
	wantOptions := []sessionConfigSelectOption{
		{Value: "default", Name: "default（copilot/deepseek-v4.1-flash-ioa）"},
		{Value: "reviewer", Name: "reviewer（deepseek/deepseek-v4-pro · thinking=enabled, effort=high）"},
	}
	if !reflect.DeepEqual(opt.Options, wantOptions) {
		t.Fatalf("选项 = %+v", opt.Options)
	}

	// 默认模型是 copilot 的模型，没有显式参数。
	c.prompt("2", created.SessionID, "你好")
	c.wantStop("2", "end_turn")
	req := fake.requests[len(fake.requests)-1]
	if req.Provider != "copilot" || req.Model != "deepseek-v4.1-flash-ioa" || req.Thinking != nil || req.ReasoningEffort != "" {
		t.Fatalf("默认模型请求 = %+v", req)
	}

	// 切到 reviewer：回复里返回更新后的配置项，库里的快照同步更新，下一轮生效。
	c.request("3", "session/set_config_option", map[string]any{
		"sessionId": created.SessionID, "configId": "model",
		"value": map[string]any{"type": "select", "value": "reviewer"},
	})
	m, _ = c.until("3")
	var switched setConfigOptionResult
	if m.Error != nil || json.Unmarshal(m.Result, &switched) != nil || len(switched.ConfigOptions) != 1 ||
		switched.ConfigOptions[0].CurrentValue != "reviewer" {
		t.Fatalf("set_config_option = %s", encode(m))
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var model, rawParams string
	if err := db.QueryRow("SELECT model, COALESCE(model_params, '') FROM sessions WHERE id = ?", created.SessionID).
		Scan(&model, &rawParams); err != nil {
		t.Fatal(err)
	}
	var params llm.ModelParams
	if model != "deepseek/deepseek-v4-pro" || json.Unmarshal([]byte(rawParams), &params) != nil ||
		params != (llm.ModelParams{Thinking: "enabled", Effort: "high"}) {
		t.Fatalf("会话快照 = %q %s", model, rawParams)
	}

	c.prompt("4", created.SessionID, "第二轮")
	c.wantStop("4", "end_turn")
	req = fake.requests[len(fake.requests)-1]
	if req.Provider != "deepseek" || req.Model != "deepseek-v4-pro" ||
		req.Thinking == nil || req.Thinking.Type != "enabled" || req.ReasoningEffort != "high" {
		t.Fatalf("切换后的请求 = %+v", req)
	}

	// value 也接受 provider/model 快照，能匹配回别名；type 可以省略。
	c.request("5", "session/set_config_option", map[string]any{
		"sessionId": created.SessionID, "configId": "model",
		"value": map[string]any{"value": "copilot/deepseek-v4.1-flash-ioa"},
	})
	m, _ = c.until("5")
	if m.Error != nil || json.Unmarshal(m.Result, &switched) != nil || switched.ConfigOptions[0].CurrentValue != "default" {
		t.Fatalf("按快照切换 = %s", encode(m))
	}

	for _, tc := range []struct {
		name   string
		params map[string]any
		code   int
	}{
		{"不支持的 configId", map[string]any{"sessionId": created.SessionID, "configId": "mode", "value": map[string]any{"value": "reviewer"}}, codeInvalidParams},
		{"不存在的别名", map[string]any{"sessionId": created.SessionID, "configId": "model", "value": map[string]any{"value": "nope"}}, codeInvalidParams},
		{"不支持的 value 类型", map[string]any{"sessionId": created.SessionID, "configId": "model", "value": map[string]any{"type": "boolean", "value": true}}, codeInvalidParams},
		{"缺少 configId", map[string]any{"sessionId": created.SessionID}, codeInvalidParams},
		{"会话没有打开", map[string]any{"sessionId": "00000000", "configId": "model", "value": map[string]any{"value": "reviewer"}}, codeNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c.request("99", "session/set_config_option", tc.params)
			c.wantError("99", tc.code)
		})
	}

	// 切回 reviewer 并落库，换一个进程加载会话时仍能看出选的是哪个别名。
	c.request("6", "session/set_config_option", map[string]any{
		"sessionId": created.SessionID, "configId": "model",
		"value": map[string]any{"value": "reviewer"},
	})
	c.until("6")
	c.close()

	c = startWith(t, dbPath, &scripted{})
	c.request("7", "session/load", map[string]any{"sessionId": created.SessionID, "cwd": cwd, "mcpServers": []any{}})
	m, _ = c.until("7")
	var loaded loadSessionResult
	if m.Error != nil || json.Unmarshal(m.Result, &loaded) != nil || len(loaded.ConfigOptions) != 1 ||
		loaded.ConfigOptions[0].CurrentValue != "reviewer" {
		t.Fatalf("session/load = %s", encode(m))
	}
	c.close()

	// 别名被删掉后，用快照作为合成选项，会话仍能继续用原来的模型。
	configPath := filepath.Join(dir, "config.json")
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.DeleteModel("reviewer"); err != nil {
		t.Fatal(err)
	}
	c = startWith(t, dbPath, &scripted{})
	c.request("8", "session/load", map[string]any{"sessionId": created.SessionID, "cwd": cwd, "mcpServers": []any{}})
	m, _ = c.until("8")
	if m.Error != nil || json.Unmarshal(m.Result, &loaded) != nil {
		t.Fatalf("session/load = %s", encode(m))
	}
	opt = loaded.ConfigOptions[0]
	if opt.CurrentValue != "deepseek/deepseek-v4-pro" {
		t.Fatalf("合成选项 currentValue = %q", opt.CurrentValue)
	}
	var synthetic *sessionConfigSelectOption
	for i := range opt.Options {
		if opt.Options[i].Value == "deepseek/deepseek-v4-pro" {
			synthetic = &opt.Options[i]
		}
	}
	if synthetic == nil || synthetic.Name != "deepseek/deepseek-v4-pro · thinking=enabled, effort=high" {
		t.Fatalf("合成选项 = %+v，全部 %+v", synthetic, opt.Options)
	}
}

// configOptionUpdateParams 解码 session/update 通知的参数。
type configOptionUpdateParams struct {
	SessionID string             `json:"sessionId"`
	Update    configOptionUpdate `json:"update"`
}

func decodeConfigOptionUpdate(t *testing.T, raw json.RawMessage) configOptionUpdateParams {
	t.Helper()
	var p configOptionUpdateParams
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestModelConfigExtensionsAndUpdate(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "a.db")
	cwd := t.TempDir()
	c := startWith(t, dbPath, &scripted{replies: []llm.Message{say("好")}})
	sessionID := c.newSession(cwd)

	// 新增别名后返回最新列表，并给已打开的会话推 config_option_update。
	c.request("2", "_treeagent/models/set", map[string]any{
		"alias": "reviewer", "provider": "deepseek", "model": "deepseek-v4-pro",
		"thinking": "enabled", "effort": "high",
	})
	m, updates := c.untilRaw("2")
	if m.Error != nil {
		t.Fatalf("models/set = %s", encode(m))
	}
	var list treeagentModelsResult
	if err := json.Unmarshal(m.Result, &list); err != nil || list.DefaultModel != "default" || len(list.Models) != 2 {
		t.Fatalf("models/set 返回 = %s", m.Result)
	}
	if list.Models[1] != (treeagentModelEntry{
		Alias: "reviewer", Provider: "deepseek", Model: "deepseek-v4-pro",
		Thinking: "enabled", Effort: "high", Default: false,
	}) {
		t.Fatalf("models = %+v", list.Models)
	}
	if len(updates) != 1 {
		t.Fatalf("应推送一条 config_option_update，实际 %d 条", len(updates))
	}
	u := decodeConfigOptionUpdate(t, updates[0])
	if u.SessionID != sessionID || u.Update.SessionUpdate != "config_option_update" ||
		len(u.Update.ConfigOptions) != 1 || u.Update.ConfigOptions[0].CurrentValue != "default" ||
		len(u.Update.ConfigOptions[0].Options) != 2 {
		t.Fatalf("config_option_update = %+v", u)
	}

	// 修改默认模型：返回里 default 标记跟着变，打开的会话当前值不变（会话还是 copilot 快照）。
	c.request("3", "_treeagent/models/set_default", map[string]any{"alias": "reviewer"})
	m, updates = c.untilRaw("3")
	if err := json.Unmarshal(m.Result, &list); m.Error != nil || err != nil || list.DefaultModel != "reviewer" || !list.Models[1].Default || list.Models[0].Default {
		t.Fatalf("set_default = %s", encode(m))
	}
	if len(updates) != 1 || decodeConfigOptionUpdate(t, updates[0]).Update.ConfigOptions[0].CurrentValue != "default" {
		t.Fatalf("set_default 通知 = %d 条", len(updates))
	}

	// 删掉 default 别名后，老会话的当前值回落到合成的 copilot 快照。
	c.request("4", "_treeagent/models/delete", map[string]any{"alias": "default"})
	m, updates = c.untilRaw("4")
	if err := json.Unmarshal(m.Result, &list); m.Error != nil || err != nil || len(list.Models) != 1 || list.Models[0].Alias != "reviewer" {
		t.Fatalf("delete = %s", encode(m))
	}
	if len(updates) != 1 {
		t.Fatalf("delete 通知 = %d 条", len(updates))
	}
	u = decodeConfigOptionUpdate(t, updates[0])
	if u.SessionID != sessionID || u.Update.ConfigOptions[0].CurrentValue != "copilot/deepseek-v4.1-flash-ioa" ||
		len(u.Update.ConfigOptions[0].Options) != 2 {
		t.Fatalf("delete 后的配置项 = %+v", u.Update.ConfigOptions)
	}

	// 新会话使用新的默认模型 reviewer。
	c.request("5", "session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
	m, _ = c.until("5")
	var created newSessionResult
	if m.Error != nil || json.Unmarshal(m.Result, &created) != nil {
		t.Fatalf("session/new = %s", encode(m))
	}
	if opt := created.ConfigOptions[0]; opt.CurrentValue != "reviewer" || len(opt.Options) != 1 ||
		opt.Options[0].Name != "reviewer（deepseek/deepseek-v4-pro · thinking=enabled, effort=high）" {
		t.Fatalf("新会话配置项 = %+v", created.ConfigOptions)
	}

	// 默认模型指向的别名不能删；校验失败不推通知。
	c.request("6", "_treeagent/models/delete", map[string]any{"alias": "reviewer"})
	c.wantError("6", codeInvalidParams)
	c.request("7", "_treeagent/models/set", map[string]any{"alias": "bad", "provider": "openai", "model": "m"})
	m, updates = c.untilRaw("7")
	if m.Error == nil || m.Error.Code != codeInvalidParams || len(updates) != 0 {
		t.Fatalf("非法 provider: %s，通知 %d 条", encode(m), len(updates))
	}
	c.request("8", "_treeagent/models/delete", map[string]any{"alias": "nope"})
	c.wantError("8", codeInvalidParams)

	// 落盘检查。
	cfg, err := config.Load(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultModel != "reviewer" || len(cfg.Models) != 1 || cfg.Models["reviewer"].Thinking != "enabled" {
		t.Fatalf("config.json = %+v", cfg)
	}
	c.request("9", "_treeagent/models/list", nil)
	m, _ = c.until("9")
	var final treeagentModelsResult
	if m.Error != nil || json.Unmarshal(m.Result, &final) != nil || final.DefaultModel != "reviewer" || len(final.Models) != 1 {
		t.Fatalf("models/list = %s", encode(m))
	}
}

func TestKeyConfigExtensions(t *testing.T) {
	for _, p := range config.Providers() {
		t.Setenv(p.KeyEnv, "")
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "a.db")
	configPath := filepath.Join(dir, "config.json")
	c := startWith(t, dbPath, &scripted{})

	c.request("1", "_treeagent/keys/list", nil)
	m, _ := c.until("1")
	if m.Error != nil {
		t.Fatalf("keys/list = %s", encode(m))
	}
	var keys treeagentKeysResult
	if err := json.Unmarshal(m.Result, &keys); err != nil || len(keys.Keys) != 2 {
		t.Fatalf("keys/list = %s", m.Result)
	}
	if keys.Keys[0] != (treeagentKeyEntry{Provider: "copilot", Env: "COPILOT_API_KEY", Source: ""}) ||
		keys.Keys[1] != (treeagentKeyEntry{Provider: "deepseek", Env: "DEEPSEEK_API_KEY", Source: ""}) {
		t.Fatalf("初始 keys = %+v", keys.Keys)
	}

	// 设置 key：返回里不含明文，配置文件里已保存。
	c.request("2", "_treeagent/keys/set", map[string]any{"provider": "deepseek", "key": "sk-acp-secret-999"})
	m, _ = c.until("2")
	if m.Error != nil {
		t.Fatalf("keys/set = %s", encode(m))
	}
	if strings.Contains(string(m.Result), "sk-acp-secret-999") {
		t.Fatalf("返回里出现了明文 key: %s", m.Result)
	}
	if err := json.Unmarshal(m.Result, &keys); err != nil || keys.Keys[1] != (treeagentKeyEntry{Provider: "deepseek", Env: "DEEPSEEK_API_KEY", Source: "config"}) {
		t.Fatalf("设置后 = %s", m.Result)
	}
	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if key, err := cfg.Key("deepseek"); err != nil || key != "sk-acp-secret-999" {
		t.Fatalf("配置里的 key = %q %v", key, err)
	}

	// 环境变量优先。
	t.Setenv("DEEPSEEK_API_KEY", "env-secret")
	c.request("3", "_treeagent/keys/list", nil)
	m, _ = c.until("3")
	if err := json.Unmarshal(m.Result, &keys); m.Error != nil || err != nil || keys.Keys[1].Source != "env" {
		t.Fatalf("环境变量优先 = %s", encode(m))
	}

	// 空 key 删除配置文件里的项。
	c.request("4", "_treeagent/keys/set", map[string]any{"provider": "deepseek", "key": ""})
	m, _ = c.until("4")
	if err := json.Unmarshal(m.Result, &keys); m.Error != nil || err != nil || keys.Keys[1].Source != "env" {
		t.Fatalf("删除配置里的 key 后仍应显示环境变量来源: %s", encode(m))
	}
	t.Setenv("DEEPSEEK_API_KEY", "")
	c.request("5", "_treeagent/keys/list", nil)
	m, _ = c.until("5")
	if err := json.Unmarshal(m.Result, &keys); m.Error != nil || err != nil || keys.Keys[1].Source != "" {
		t.Fatalf("删除后 = %s", encode(m))
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "sk-acp-secret-999") {
		t.Fatal("删除后配置文件仍残留密钥")
	}

	c.request("6", "_treeagent/keys/set", map[string]any{"provider": "openai", "key": "k"})
	c.wantError("6", codeInvalidParams)
}
