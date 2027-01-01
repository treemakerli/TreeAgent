//go:build e2e

package e2e_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/treemakerli/TreeAgent/tests/internal/acpclient"
)

type scenario struct {
	t                                  *testing.T
	home, cwd, id, prompt, port        string
	client                             *acpclient.Client
	permissionExpected, permissionSeen bool
	chunks                             []string
}

func start(t *testing.T, prompt string, script ...exchange) *scenario {
	t.Helper()
	return startWithFlags(t, nil, prompt, script...)
}

func startWithFlags(t *testing.T, flags []string, prompt string, script ...exchange) *scenario {
	t.Helper()
	s := &scenario{t: t, home: t.TempDir(), cwd: t.TempDir(), prompt: prompt, port: fakeModel(t, prompt, script)}
	s.client = s.launch(flags...)
	s.client.Call("_treeagent/models/set", map[string]any{"alias": "fake", "provider": "deepseek", "model": "scripted"}, 0)
	r := s.client.Call("session/new", map[string]any{"cwd": s.cwd, "mcpServers": []any{}}, 0)
	s.id = acpclient.Decode[struct{ SessionID string }](t, r.Result).SessionID
	if s.id == "" {
		t.Fatal("empty session ID")
	}
	s.client.Call("session/set_config_option", map[string]any{"sessionId": s.id, "configId": "model", "value": "fake"}, 0)
	return s
}

func (s *scenario) launch(flags ...string) *acpclient.Client {
	return acpclient.Start(s.t, s.home, s.cwd, []string{"TREEAGENT_E2E_PORT=" + s.port}, flags...)
}

func (s *scenario) file(path, body string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.cwd, path), []byte(body), 0600); err != nil {
		s.t.Fatal(err)
	}
}

func (s *scenario) expectFile(path, want string) {
	s.t.Helper()
	got, err := os.ReadFile(filepath.Join(s.cwd, path))
	if err != nil || string(got) != want {
		s.t.Fatalf("%s: got %q (%v), want %q", path, got, err, want)
	}
}

func (s *scenario) expectAbsent(path string) {
	s.t.Helper()
	if _, err := os.Lstat(filepath.Join(s.cwd, path)); !errors.Is(err, os.ErrNotExist) {
		s.t.Fatalf("%s must not exist, stat error: %v", path, err)
	}
}

// The permission request is the synchronization point, not a sleep. Verify
// both the proposed diff and the on-disk state before replying or cancelling.
func (s *scenario) permission(step exchange, choice string, before func()) {
	s.permissionExpected = true
	s.client.Permission = func(p acpclient.Permission) string {
		c := p.ToolCall
		if s.permissionSeen || c.ToolCallID != step.id || c.Name != step.name || string(c.RawInput) != step.args {
			s.t.Fatalf("unexpected permission request: %+v input=%s", p, c.RawInput)
		}
		s.permissionSeen = true
		args := acpclient.Decode[map[string]string](s.t, c.RawInput)
		diff := acpclient.Decode[[]struct{ Type, Path, OldText, NewText string }](s.t, c.Content)
		newText := args["content"]
		if step.name == "edit" {
			newText = args["new_string"]
		}
		if len(diff) != 1 || diff[0].Type != "diff" || diff[0].Path != filepath.Join(s.cwd, args["path"]) || diff[0].OldText != args["old_string"] || diff[0].NewText != newText {
			s.t.Fatalf("wrong permission diff: %s", c.Content)
		}
		before()
		return choice
	}
}

func (s *scenario) send(code int) acpclient.Reply {
	s.t.Helper()
	r := s.client.Call("session/prompt", map[string]any{"sessionId": s.id, "prompt": []any{map[string]string{"type": "text", "text": s.prompt}}}, code)
	s.client.Shutdown()
	if s.permissionExpected != s.permissionSeen {
		s.t.Fatal("missing permission request")
	}
	return r
}

// Check ACP events independently of the HTTP history and final file state.
func (s *scenario) run(stop string, steps int, wantText string, wantEvents ...string) string {
	s.t.Helper()
	r := s.send(0)
	var events []string
	calls := 0
	for _, u := range r.Updates {
		switch u.SessionUpdate {
		case "agent_message_chunk":
			s.chunks = append(s.chunks, u.Text(s.t))
		case "tool_call":
			calls++
			events = append(events, u.ToolCallID+":"+u.Name+":"+u.Status)
		case "tool_call_update":
			events = append(events, u.ToolCallID+":"+u.Status)
		default:
			s.t.Fatalf("unexpected ACP update: %+v", u)
		}
	}
	if answer := strings.Join(s.chunks, ""); answer != wantText || !slices.Equal(events, wantEvents) {
		s.t.Fatalf("got %q %v, want %q %v", answer, events, wantText, wantEvents)
	}
	result := acpclient.Decode[struct {
		StopReason string
		Meta       struct {
			TreeAgent struct {
				TraceID          string
				Steps, ToolCalls int
			}
		} `json:"_meta"`
	}](s.t, r.Result)
	stats := result.Meta.TreeAgent
	if result.StopReason != stop || stats.TraceID == "" || stats.Steps != steps || stats.ToolCalls != calls {
		s.t.Fatalf("want %s, %d steps, %d tools and a trace: %s", stop, steps, calls, r.Result)
	}
	return stats.TraceID
}
