package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/treemakerli/TreeAgent/internal/config"
)

func exec1(t *testing.T, cwd, name string, args map[string]any) Result {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return Execute(context.Background(), cwd, name, string(raw))
}

func put(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSpecsAreValidJSON(t *testing.T) {
	for _, s := range Specs() {
		if !json.Valid(s.Function.Parameters) {
			t.Errorf("%s 的参数 schema 不是合法 JSON", s.Function.Name)
		}
	}
}

func TestReadPagesAndLists(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "a.txt", "one\ntwo\nthree\n")

	got := exec1(t, dir, "read", map[string]any{"path": "a.txt", "offset": 2, "limit": 1})
	if got.IsError || !strings.HasPrefix(got.Output, "2: two\n") || !strings.Contains(got.Output, "offset=3") {
		t.Fatalf("%+v", got)
	}
	if got := exec1(t, dir, "read", map[string]any{"path": "a.txt", "offset": 4}); !got.IsError {
		t.Fatalf("越界应报错: %+v", got)
	}
	if got := exec1(t, dir, "read", map[string]any{"path": "."}); got.Output != "a.txt\n" {
		t.Fatalf("%+v", got)
	}
}

func TestWriteCreatesParentsAndRequiresContent(t *testing.T) {
	dir := t.TempDir()
	if got := exec1(t, dir, "write", map[string]any{"path": "x/y.txt", "content": ""}); got.IsError {
		t.Fatalf("空文件应允许: %+v", got)
	}
	if got := exec1(t, dir, "write", map[string]any{"path": "x/y.txt"}); !got.IsError {
		t.Fatal("缺少 content 应报错，不能清空文件")
	}
}

func TestEditNeverGuesses(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "a.txt", "x x $1")
	for _, args := range []map[string]any{
		{"path": "a.txt", "old_string": "x", "new_string": "y"},
		{"path": "a.txt", "old_string": "nope", "new_string": "y"},
		{"path": "a.txt", "old_string": "x"},
	} {
		if got := exec1(t, dir, "edit", args); !got.IsError {
			t.Errorf("应失败: %v", args)
		}
	}
	if got := exec1(t, dir, "edit", map[string]any{"path": "a.txt", "old_string": "x", "new_string": "$1", "replace_all": true}); got.IsError {
		t.Fatalf("%+v", got)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "a.txt"))
	if string(data) != "$1 $1 $1" {
		t.Fatalf("%q", data)
	}
}

func TestBashReportsExitCode(t *testing.T) {
	got := exec1(t, t.TempDir(), "bash", map[string]any{"command": "echo out; echo err >&2; exit 3"})
	if got.IsError || got.Output != "exit_code: 3\nstdout:\nout\nstderr:\nerr" {
		t.Fatalf("%+v", got)
	}
}

func TestBashTimeoutKillsChildren(t *testing.T) {
	start := time.Now()
	got := exec1(t, t.TempDir(), "bash", map[string]any{"command": "sleep 20 | cat", "timeout_ms": 100})
	if !got.IsError || time.Since(start) > 5*time.Second {
		t.Fatalf("耗时 %s: %+v", time.Since(start), got)
	}
}

func TestBashDoesNotHangOnBackgroundProcess(t *testing.T) {
	start := time.Now()
	got := exec1(t, t.TempDir(), "bash", map[string]any{"command": "sleep 5 & echo started"})
	if got.IsError || !strings.Contains(got.Output, "started") || time.Since(start) > 4*time.Second {
		t.Fatalf("耗时 %s: %+v", time.Since(start), got)
	}
}

func TestBashBoundsOutputAndHidesKey(t *testing.T) {
	got := exec1(t, t.TempDir(), "bash", map[string]any{"command": "echo BEGIN; yes | head -c 200000; echo END"})
	if len(got.Output) > maxBashOutput+200 || !strings.Contains(got.Output, "BEGIN") ||
		!strings.HasSuffix(got.Output, "END") || !strings.Contains(got.Output, "bytes omitted") {
		t.Fatalf("截断错误，长度 %d", len(got.Output))
	}

	for _, name := range config.KeyEnvNames() {
		t.Setenv(name, "super-secret-"+name)
	}
	if got := exec1(t, t.TempDir(), "bash", map[string]any{"command": "env"}); strings.Contains(got.Output, "super-secret") {
		t.Fatal("密钥泄漏到子进程环境")
	}
}
