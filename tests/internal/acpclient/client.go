//go:build smoke || e2e

// Package acpclient drives a real ACP process, one outstanding client call at a time.
package acpclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

type Client struct {
	t          *testing.T
	cmd        *exec.Cmd
	cancel     context.CancelFunc
	stdin      io.WriteCloser
	stdout     *bufio.Scanner
	stderr     bytes.Buffer
	id         int
	Permission func(Permission) string // allow, reject, or cancel the turn
}

func Start(t *testing.T, home, cwd string, env []string, flags ...string) *Client {
	t.Helper()
	bin := os.Getenv("TREEAGENT_BIN")
	if !filepath.IsAbs(bin) {
		t.Fatal("TREEAGENT_BIN must be the absolute path to the built treeagent executable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	c := &Client{t: t, cmd: exec.CommandContext(ctx, bin, append(flags, "acp")...), cancel: cancel}
	c.cmd.Dir = cwd
	// Do not inherit provider keys or the developer's config and session store.
	c.cmd.Env = append([]string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}, env...)
	c.cmd.Stderr = &c.stderr
	c.cmd.WaitDelay = time.Second
	in, err := c.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	c.stdin, c.stdout = in, bufio.NewScanner(out)
	if err := c.cmd.Start(); err != nil {
		t.Fatalf("start treeagent acp: %v", err)
	}
	t.Cleanup(func() {
		if c.cmd.ProcessState == nil {
			cancel()
			_ = c.cmd.Wait()
		}
		if t.Failed() && c.stderr.Len() > 0 {
			t.Logf("treeagent stderr: %.2048s", c.stderr.String())
		}
	})
	r := c.Call("initialize", map[string]any{"protocolVersion": 1}, 0)
	init := Decode[struct {
		ProtocolVersion   int
		AgentCapabilities struct{ LoadSession bool }
	}](t, r.Result)
	if init.ProtocolVersion != 1 || !init.AgentCapabilities.LoadSession {
		t.Fatalf("expected ACP v1 with loadSession: %s", r.Result)
	}
	return c
}

func (c *Client) Shutdown() {
	c.t.Helper()
	if err := c.stdin.Close(); err != nil {
		c.t.Fatal(err)
	}
	if c.stdout.Scan() || c.stdout.Err() != nil {
		c.t.Fatalf("expected EOF, got %q (%v)", c.stdout.Text(), c.stdout.Err())
	}
	if err := c.cmd.Wait(); err != nil {
		c.t.Fatalf("treeagent did not exit cleanly after EOF: %v", err)
	}
	c.cancel()
}

func Decode[T any](t *testing.T, data []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

type Tool struct {
	ToolCallID, Name, Status string
	RawInput, Content        json.RawMessage
}

type Permission struct {
	SessionID string
	ToolCall  Tool
	Options   []struct{ OptionID, Kind string }
}

type Update struct {
	Tool
	SessionUpdate string
	Meta          struct{ TreeAgent struct{ TraceID string } } `json:"_meta"`
}

func (u Update) Text(t *testing.T) string {
	t.Helper()
	block := Decode[struct{ Type, Text string }](t, u.Content)
	if block.Type != "text" {
		t.Fatalf("expected text, got %s", u.Content)
	}
	return block.Text
}

type Reply struct {
	Result json.RawMessage
	Error  *struct {
		Code    int
		Message string
	}
	Updates []Update `json:"-"`
}

func (c *Client) send(msg map[string]any) {
	c.t.Helper()
	msg["jsonrpc"] = "2.0"
	if err := json.NewEncoder(c.stdin).Encode(msg); err != nil {
		c.t.Fatal(err)
	}
}

func (c *Client) answer(id int, p Permission) {
	choice := c.Permission(p)
	if choice == "cancel" {
		c.send(map[string]any{"method": "session/cancel", "params": map[string]string{"sessionId": p.SessionID}})
		return
	}
	for _, opt := range p.Options {
		if opt.OptionID == choice && opt.Kind == choice+"_once" {
			c.send(map[string]any{"id": id, "result": map[string]any{"outcome": map[string]string{"outcome": "selected", "optionId": choice}}})
			return
		}
	}
	c.t.Fatalf("missing permission option %q: %+v", choice, p.Options)
}

func (c *Client) Call(method string, params map[string]any, wantCode int) Reply {
	c.t.Helper()
	c.id++
	c.send(map[string]any{"id": c.id, "method": method, "params": params})
	var updates []Update
	for c.stdout.Scan() {
		var msg struct {
			JSONRPC, Method string
			ID              *int
			Params          struct {
				Permission
				Update Update
			}
			Reply
		}
		if err := json.Unmarshal(c.stdout.Bytes(), &msg); err != nil || msg.JSONRPC != "2.0" {
			c.t.Fatalf("%s: invalid JSON-RPC line %q (%v)", method, c.stdout.Text(), err)
		}
		// Server requests have their own ID space, independent of c.id.
		// Global model changes can notify more than one open session.
		wantSession, _ := params["sessionId"].(string)
		if msg.Method != "" && (msg.Params.SessionID == "" || wantSession != "" && msg.Params.SessionID != wantSession) {
			c.t.Fatalf("%s: wrong session: %s", method, c.stdout.Text())
		}
		if msg.Method == "session/request_permission" && msg.ID != nil && c.Permission != nil {
			c.answer(*msg.ID, msg.Params.Permission)
			continue
		}
		if msg.Method == "session/update" && msg.ID == nil {
			if msg.Params.Update.SessionUpdate == "" {
				c.t.Fatalf("%s: malformed session/update", method)
			}
			updates = append(updates, msg.Params.Update)
			continue
		}
		if msg.Method != "" || msg.ID == nil || *msg.ID != c.id || (msg.Error == nil) == (msg.Result == nil) {
			c.t.Fatalf("%s: unexpected reply for id %d: %q", method, c.id, c.stdout.Text())
		}
		if wantCode == 0 && msg.Error != nil || wantCode != 0 && (msg.Error == nil || msg.Error.Code != wantCode) {
			c.t.Fatalf("%s: want code %d, got %q", method, wantCode, c.stdout.Text())
		}
		msg.Updates = updates
		return msg.Reply
	}
	c.t.Fatalf("%s: lost ACP stdout before reply (read error: %v)", method, c.stdout.Err())
	return Reply{}
}
