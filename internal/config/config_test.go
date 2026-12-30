package config

import (
	"os"
	"path/filepath"
	"testing"
)

func clearEnv(t *testing.T) {
	for _, k := range []string{EnvAPIKey, EnvBaseURL, EnvModel} {
		t.Setenv(k, "")
	}
}

func TestLoadEnvOverridesFile(t *testing.T) {
	clearEnv(t)
	path := filepath.Join(t.TempDir(), "env")
	body := "# comment\nTREEAGENT_API_KEY=file-key\nTREEAGENT_BASE_URL=\"https://example.com/v1/\"\nTREEAGENT_MODEL=m1\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvModel, "m2")

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := Config{APIKey: "file-key", BaseURL: "https://example.com/v1", Model: "m2"}
	if cfg != want {
		t.Fatalf("got %+v, want %+v", cfg, want)
	}
	if os.Getenv(EnvAPIKey) != "" {
		t.Fatal("文件里的 key 不应写入进程环境")
	}
}

func TestLoadRejectsMissingAndLoosePermission(t *testing.T) {
	clearEnv(t)
	path := filepath.Join(t.TempDir(), "env")
	if _, err := Load(path); err == nil {
		t.Fatal("缺少配置应报错")
	}
	if err := os.WriteFile(path, []byte("TREEAGENT_API_KEY=k\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("权限过宽应报错")
	}
}
