//go:build smoke

package smoke_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/treemakerli/TreeAgent/tests/internal/acpclient"
)

func checkModel(t *testing.T, r acpclient.Reply, want string) string {
	t.Helper()
	result := acpclient.Decode[struct {
		SessionID     string
		ConfigOptions []struct{ ID, CurrentValue string }
	}](t, r.Result)
	for _, opt := range result.ConfigOptions {
		if opt.ID == "model" && opt.CurrentValue == want {
			return result.SessionID
		}
	}
	t.Fatalf("expected current model %q: %s", want, r.Result)
	return ""
}

func TestACPLifecycle(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	c := acpclient.Start(t, home, cwd, nil)
	data, err := os.ReadFile(filepath.Join(home, ".treeagent", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := acpclient.Decode[struct {
		Default string `json:"default_model"`
		Models  map[string]struct{ Provider, Model string }
		Keys    map[string]string
	}](t, data)
	model := cfg.Models[cfg.Default]
	if cfg.Default == "" || model.Provider == "" || model.Model == "" || len(cfg.Keys) != 0 {
		t.Fatal("first start must create a usable default model without credentials")
	}
	setAlias := func(name string) {
		c.Call("_treeagent/models/set", map[string]any{"alias": "smoke", "provider": "deepseek", "model": name}, 0)
	}
	setAlias("smoke-original")
	newSession := func() string {
		r := c.Call("session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}}, 0)
		id := checkModel(t, r, cfg.Default)
		if id == "" {
			t.Fatal("session/new returned an empty ID")
		}
		switched := c.Call("session/set_config_option", map[string]any{"sessionId": id, "configId": "model", "value": "smoke"}, 0)
		checkModel(t, switched, "smoke")
		return id
	}
	empty, used := newSession(), newSession()
	if empty == used {
		t.Fatal("session IDs must be distinct")
	}
	const text = "M3 离线重启验证"
	failed := c.Call("session/prompt", map[string]any{"sessionId": used, "prompt": []any{map[string]string{"type": "text", "text": text}}}, -32603)
	if !strings.Contains(failed.Error.Message, "DEEPSEEK_API_KEY") {
		t.Fatalf("expected missing key, not another failure: %s", failed.Error.Message)
	}
	// A reload must use the saved snapshot, not the alias's new target.
	setAlias("smoke-reassigned")
	c.Shutdown()

	if fi, err := os.Stat(filepath.Join(home, ".treeagent", "treeagent.db")); err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
		t.Fatalf("missing SQLite session store: %v", err)
	}
	restarted := acpclient.Start(t, home, cwd, nil)
	load := func(id string, code int) acpclient.Reply {
		return restarted.Call("session/load", map[string]any{"sessionId": id, "cwd": cwd, "mcpServers": []any{}}, code)
	}
	if r := load(empty, -32002); len(r.Updates) != 0 {
		t.Fatal("empty session replayed history")
	}
	r := load(used, 0)
	checkModel(t, r, "deepseek/smoke-original")
	if len(r.Updates) != 1 {
		t.Fatalf("want one replayed user message, got %+v", r.Updates)
	}
	u := r.Updates[0]
	if u.SessionUpdate != "user_message_chunk" || u.Text(t) != text {
		t.Fatalf("wrong replay: %+v", u)
	}
	restarted.Shutdown()
}
