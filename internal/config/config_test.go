package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func clearEnv(t *testing.T) {
	t.Helper()
	for _, p := range Providers() {
		t.Setenv(p.KeyEnv, "")
	}
}

func writeConfig(t *testing.T, body string, perm os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), perm); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadCreatesDefaultConfig(t *testing.T) {
	clearEnv(t)
	path := configPathMissingDir(t)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultModel != "default" || len(cfg.Models) != 1 ||
		cfg.Models["default"] != (Model{Provider: "copilot", Model: "deepseek-v4.1-flash-ioa"}) {
		t.Fatalf("默认配置不对: %+v", cfg)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("配置权限应为 0600，实际 %o", info.Mode().Perm())
	}
	// 再次加载结果一致。
	again, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.Models, cfg.Models) || again.DefaultModel != cfg.DefaultModel {
		t.Fatalf("重新加载不一致: %+v", again)
	}
}

func TestLoadRejectsLoosePermission(t *testing.T) {
	clearEnv(t)
	path := writeConfig(t, `{"models":{"default":{"provider":"copilot","model":"m"}}}`, 0o644)
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("权限过宽应报错: %v", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
}

func TestLoadValidatesConfig(t *testing.T) {
	clearEnv(t)
	for name, tc := range map[string]struct{ body, wantErr string }{
		"省略 default_model 时按 default": {
			body: `{"models":{"default":{"provider":"copilot","model":"m"}}}`,
		},
		"未知 provider": {
			body:    `{"models":{"default":{"provider":"openai","model":"m"}}}`,
			wantErr: "未知的 provider",
		},
		"模型名为空": {
			body:    `{"models":{"default":{"provider":"copilot","model":" "}}}`,
			wantErr: "model 不能为空",
		},
		"thinking 取值非法": {
			body:    `{"models":{"default":{"provider":"deepseek","model":"m","thinking":"auto"}}}`,
			wantErr: "thinking 只能是",
		},
		"effort 取值非法": {
			body:    `{"models":{"default":{"provider":"deepseek","model":"m","effort":"ultra"}}}`,
			wantErr: "effort 只能是",
		},
		"disabled 时不能带 effort": {
			body:    `{"models":{"default":{"provider":"deepseek","model":"m","thinking":"disabled","effort":"high"}}}`,
			wantErr: "不能设置 effort",
		},
		"copilot 不支持 thinking": {
			body:    `{"models":{"default":{"provider":"copilot","model":"m","thinking":"enabled"}}}`,
			wantErr: "不支持 thinking",
		},
		"default_model 指向不存在的别名": {
			body:    `{"default_model":"nope","models":{"default":{"provider":"copilot","model":"m"}}}`,
			wantErr: "不存在",
		},
		"别名带斜杠": {
			body:    `{"models":{"a/b":{"provider":"copilot","model":"m"}}}`,
			wantErr: "不能包含斜杠或空白",
		},
		"空别名": {
			body:    `{"models":{"":{"provider":"copilot","model":"m"}}}`,
			wantErr: "不能为空",
		},
		"models 为空": {
			body:    `{"models":{}}`,
			wantErr: "models 不能为空",
		},
		"keys 里有未知 provider": {
			body:    `{"models":{"default":{"provider":"copilot","model":"m"}},"keys":{"openai":"k"}}`,
			wantErr: "keys 里有未知的 provider",
		},
		"不是合法 JSON": {
			body:    `{`,
			wantErr: "解析",
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, tc.body, 0o600)
			cfg, err := Load(path)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				if cfg.DefaultModel != "default" {
					t.Fatalf("default_model = %q", cfg.DefaultModel)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v，期望包含 %q", err, tc.wantErr)
			}
		})
	}
}

func TestModelsCRUD(t *testing.T) {
	clearEnv(t)
	path := configPathMissingDir(t)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}

	reviewer := Model{Provider: "deepseek", Model: "deepseek-v4-pro", Thinking: "enabled", Effort: "high"}
	if err := cfg.SetModel("reviewer", reviewer); err != nil {
		t.Fatal(err)
	}
	if got := cfg.ModelNames(); !reflect.DeepEqual(got, []string{"default", "reviewer"}) {
		t.Fatalf("ModelNames = %v", got)
	}
	r, err := cfg.Resolve("reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if r.Snapshot() != "deepseek/deepseek-v4-pro" || r.Params().Thinking != "enabled" || r.Params().Effort != "high" {
		t.Fatalf("Resolve = %+v", r)
	}
	if r, err := cfg.Resolve(""); err != nil || r.Alias != "default" || r.Snapshot() != "copilot/deepseek-v4.1-flash-ioa" {
		t.Fatalf("默认模型 = %+v, %v", r, err)
	}
	if _, err := cfg.Resolve("nope"); err == nil || !strings.Contains(err.Error(), "default、reviewer") {
		t.Fatalf("不存在的别名: %v", err)
	}
	// 非法条目不能写进配置。
	if err := cfg.SetModel("bad", Model{Provider: "deepseek", Model: "m", Thinking: "disabled", Effort: "high"}); err == nil {
		t.Fatal("非法参数应报错")
	}
	if err := cfg.SetModel("bad alias", Model{Provider: "copilot", Model: "m"}); err == nil {
		t.Fatal("非法别名应报错")
	}
	if _, ok := cfg.Models["bad"]; ok {
		t.Fatal("校验失败不应改动内存里的 models")
	}

	// 改为默认模型，别名 default 本身的内容不变。
	if err := cfg.SetDefaultModel("reviewer"); err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultModel != "reviewer" || cfg.Models["default"].Provider != "copilot" {
		t.Fatalf("default_model = %q, default = %+v", cfg.DefaultModel, cfg.Models["default"])
	}
	if err := cfg.SetDefaultModel("nope"); err == nil {
		t.Fatal("改到不存在的别名应报错")
	}

	// 重新加载后全部保留，权限仍为 0600。
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.DefaultModel != "reviewer" || reloaded.Models["reviewer"] != reviewer {
		t.Fatalf("重新加载: %+v", reloaded)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("权限: %v %v", info, err)
	}

	// 不能删默认模型指向的别名；先改默认模型再删。
	if err := reloaded.DeleteModel("reviewer"); err == nil || !strings.Contains(err.Error(), "默认模型") {
		t.Fatalf("删默认模型: %v", err)
	}
	if err := reloaded.DeleteModel("nope"); err == nil {
		t.Fatal("删不存在的模型应报错")
	}
	if err := reloaded.SetDefaultModel("default"); err != nil {
		t.Fatal(err)
	}
	if err := reloaded.DeleteModel("reviewer"); err != nil {
		t.Fatal(err)
	}
	final, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := final.Models["reviewer"]; ok || final.DefaultModel != "default" {
		t.Fatalf("删除后: %+v", final)
	}
}

func TestKeysPriorityAndSource(t *testing.T) {
	clearEnv(t)
	path := configPathMissingDir(t)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := cfg.Key("deepseek"); err == nil || !strings.Contains(err.Error(), "DEEPSEEK_API_KEY") || !strings.Contains(err.Error(), "key set deepseek") {
		t.Fatalf("未配置 key 的报错: %v", err)
	}
	if cfg.KeySource("deepseek") != "" || cfg.KeySource("unknown") != "" {
		t.Fatal("未配置时来源应为空")
	}
	if _, _, err := cfg.Target("unknown"); err == nil {
		t.Fatal("未知 provider 应报错")
	}
	if err := cfg.SetKey("unknown", "k"); err == nil {
		t.Fatal("未知 provider 不能设 key")
	}

	// 配置文件里的 key，去除首尾空白。
	if err := cfg.SetKey("deepseek", "  cfg-key  "); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reloaded.Key("deepseek"); err != nil || got != "cfg-key" {
		t.Fatalf("Key = %q, %v", got, err)
	}
	if reloaded.KeySource("deepseek") != "config" {
		t.Fatalf("来源 = %q", reloaded.KeySource("deepseek"))
	}
	baseURL, key, err := reloaded.Target("deepseek")
	if err != nil || baseURL != "https://api.deepseek.com" || key != "cfg-key" {
		t.Fatalf("Target = %q %q %v", baseURL, key, err)
	}

	// 固定环境变量优先于文件，而且不会写进配置文件。
	t.Setenv("DEEPSEEK_API_KEY", "env-key")
	if got, err := reloaded.Key("deepseek"); err != nil || got != "env-key" {
		t.Fatalf("环境变量应优先: %q %v", got, err)
	}
	if reloaded.KeySource("deepseek") != "env" {
		t.Fatalf("来源 = %q", reloaded.KeySource("deepseek"))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "env-key") {
		t.Fatal("环境变量的 key 不应写入配置文件")
	}

	// 空 key 删除配置文件里的项。
	if err := reloaded.SetKey("deepseek", " "); err != nil {
		t.Fatal(err)
	}
	if got, err := reloaded.Key("deepseek"); err != nil || got != "env-key" {
		t.Fatal("环境变量仍应生效")
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "cfg-key") {
		t.Fatal("删除后不应残留配置密钥")
	}
	if reloaded.KeySource("deepseek") != "env" {
		t.Fatalf("来源 = %q", reloaded.KeySource("deepseek"))
	}
	// 清掉环境变量后就是未配置。
	t.Setenv("DEEPSEEK_API_KEY", "")
	if _, err := reloaded.Key("deepseek"); err == nil {
		t.Fatal("删除配置且无环境变量时应报错")
	}
	if reloaded.KeySource("deepseek") != "" {
		t.Fatalf("来源 = %q", reloaded.KeySource("deepseek"))
	}
}

func TestResolveValue(t *testing.T) {
	clearEnv(t)
	cfg, err := Load(configPathMissingDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetModel("reviewer", Model{Provider: "deepseek", Model: "deepseek-v4-pro", Thinking: "enabled"}); err != nil {
		t.Fatal(err)
	}
	r, err := cfg.ResolveValue("reviewer")
	if err != nil || r.Snapshot() != "deepseek/deepseek-v4-pro" || r.Params().Thinking != "enabled" {
		t.Fatalf("别名解析 = %+v, %v", r, err)
	}
	r, err = cfg.ResolveValue("copilot/deepseek-v4.1-flash-ioa")
	if err != nil || r.Provider != "copilot" || r.Model != "deepseek-v4.1-flash-ioa" || !r.Params().IsZero() {
		t.Fatalf("快照解析 = %+v, %v", r, err)
	}
	for _, bad := range []string{"nope", "openai/gpt-4", "copilot/", "/m"} {
		if _, err := cfg.ResolveValue(bad); err == nil {
			t.Errorf("ResolveValue(%q) 应报错", bad)
		}
	}
}

// configPathMissingDir 返回一个还不存在的目录下的配置文件路径，触发默认创建流程。
func configPathMissingDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "home", "config.json")
}
