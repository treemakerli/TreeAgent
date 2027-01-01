//go:build smoke

package smoke_test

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

type client struct {
	t      *testing.T
	cmd    *exec.Cmd
	cancel context.CancelFunc
	stdin  io.WriteCloser
	stdout *bufio.Scanner
	stderr bytes.Buffer
	id     int
}

func start(t *testing.T, home, cwd string) *client {
	t.Helper()
	bin := os.Getenv("TREEAGENT_BIN")
	if !filepath.IsAbs(bin) {
		t.Fatal("TREEAGENT_BIN must be the absolute path to the built treeagent executable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	c := &client{t: t, cmd: exec.CommandContext(ctx, bin, "acp"), cancel: cancel}
	c.cmd.Dir = cwd
	// Do not inherit provider keys or the developer's config and session store.
	c.cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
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
	return c
}

func (c *client) shutdown() {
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

type update struct {
	SessionID string
	Update    struct {
		SessionUpdate string
		Content       struct{ Type, Text string }
	}
}

type reply struct {
	JSONRPC string
	ID      *int
	Method  string
	Params  update
	Result  json.RawMessage
	Error   *struct {
		Code    int
		Message string
	}
	updates []update
}

// Only one call is outstanding. History is delivered before the load response.
func (c *client) call(method string, params map[string]any, wantCode int) reply {
	c.t.Helper()
	c.id++
	req := map[string]any{"jsonrpc": "2.0", "id": c.id, "method": method, "params": params}
	if err := json.NewEncoder(c.stdin).Encode(req); err != nil {
		c.t.Fatalf("%s: %v", method, err)
	}
	var updates []update
	for c.stdout.Scan() {
		var msg reply
		if err := json.Unmarshal(c.stdout.Bytes(), &msg); err != nil || msg.JSONRPC != "2.0" {
			c.t.Fatalf("%s: invalid JSON-RPC line %q (%v)", method, c.stdout.Text(), err)
		}
		if msg.Method == "session/update" && msg.ID == nil {
			if msg.Params.SessionID == "" || msg.Params.Update.SessionUpdate == "" {
				c.t.Fatalf("%s: malformed session/update", method)
			}
			updates = append(updates, msg.Params)
			continue
		}
		if msg.Method != "" || msg.ID == nil || *msg.ID != c.id || (msg.Error == nil) == (msg.Result == nil) {
			c.t.Fatalf("%s: unexpected reply for id %d: %q", method, c.id, c.stdout.Text())
		}
		if wantCode == 0 && msg.Error != nil || wantCode != 0 && (msg.Error == nil || msg.Error.Code != wantCode) {
			c.t.Fatalf("%s: want code %d, got %q", method, wantCode, c.stdout.Text())
		}
		msg.updates = updates
		return msg
	}
	c.t.Fatalf("%s: lost ACP stdout before reply (read error: %v)", method, c.stdout.Err())
	return reply{}
}
