// Package tools 实现 agent 可调用的四个工具：read、write、edit、bash。
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/treemakerli/TreeAgent/internal/llm"
)

const (
	defaultReadLimit = 200
	maxReadLimit     = 1000
	maxLineRunes     = 2000
)

// Result 会原样交给模型。工具失败也是给模型的信息，不是 Go error。
type Result struct {
	Output  string
	IsError bool
}

func ok(format string, args ...any) Result   { return Result{Output: fmt.Sprintf(format, args...)} }
func fail(format string, args ...any) Result { return Result{fmt.Sprintf(format, args...), true} }

type ReadArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

type WriteArgs struct {
	Path    string  `json:"path"`
	Content *string `json:"content"` // 指针用来区分“没传”和“写空文件”
}

type EditArgs struct {
	Path       string  `json:"path"`
	OldString  string  `json:"old_string"`
	NewString  *string `json:"new_string"`
	ReplaceAll bool    `json:"replace_all"`
}

type BashArgs struct {
	Command   string `json:"command"`
	TimeoutMS int    `json:"timeout_ms"`
}

// Specs 返回发给模型的工具声明。
func Specs() []llm.Tool {
	spec := func(name, desc, params string) llm.Tool {
		return llm.Tool{Type: "function", Function: llm.ToolSpec{
			Name: name, Description: desc, Parameters: json.RawMessage(params),
		}}
	}
	return []llm.Tool{
		spec("read", "Read a text file with 1-indexed line numbers, or list a directory. Returns 200 lines by default.", `{
			"type": "object",
			"properties": {
				"path": {"type": "string", "description": "File or directory path, absolute or relative to the working directory."},
				"offset": {"type": "integer", "description": "First line to return, starting at 1."},
				"limit": {"type": "integer", "description": "Number of lines to return, at most 1000."}
			},
			"required": ["path"]
		}`),
		spec("write", "Create a file or overwrite it completely. Parent directories are created.", `{
			"type": "object",
			"properties": {
				"path": {"type": "string"},
				"content": {"type": "string", "description": "Full file content."}
			},
			"required": ["path", "content"]
		}`),
		spec("edit", "Replace exact text in an existing file. Fails if old_string is missing, or matches more than once without replace_all.", `{
			"type": "object",
			"properties": {
				"path": {"type": "string"},
				"old_string": {"type": "string", "description": "Exact text to find, without line number prefixes."},
				"new_string": {"type": "string", "description": "Replacement text."},
				"replace_all": {"type": "boolean", "description": "Replace every match."}
			},
			"required": ["path", "old_string", "new_string"]
		}`),
		spec("bash", "Run a bash command in the working directory. Returns exit code, stdout and stderr. Each call is a fresh shell.", `{
			"type": "object",
			"properties": {
				"command": {"type": "string"},
				"timeout_ms": {"type": "integer", "description": "Default 30000, max 120000."}
			},
			"required": ["command"]
		}`),
	}
}

// NeedsApproval 报告工具是否会产生副作用。未知工具按需要确认处理。
func NeedsApproval(name string) bool { return name != "read" }

// Execute 执行一次工具调用。相对路径以 cwd 为基准。
func Execute(ctx context.Context, cwd, name, rawArgs string) Result {
	switch name {
	case "read":
		return run(rawArgs, func(a ReadArgs) Result { return read(cwd, a) })
	case "write":
		return run(rawArgs, func(a WriteArgs) Result { return write(cwd, a) })
	case "edit":
		return run(rawArgs, func(a EditArgs) Result { return edit(cwd, a) })
	case "bash":
		return run(rawArgs, func(a BashArgs) Result { return bash(ctx, cwd, a) })
	default:
		return fail("unknown tool %q", name)
	}
}

func run[T any](raw string, fn func(T) Result) Result {
	var args T
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return fail("invalid arguments: %v", err)
	}
	return fn(args)
}

// Resolve 返回工具实际操作的绝对路径。
func Resolve(cwd, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(cwd, path)
}

func read(cwd string, a ReadArgs) Result {
	if a.Path == "" {
		return fail("path is required")
	}
	target := Resolve(cwd, a.Path)
	info, err := os.Stat(target)
	if err != nil {
		return fail("%v", err)
	}
	if info.IsDir() {
		return list(target)
	}
	if !info.Mode().IsRegular() {
		return fail("%s is not a regular file", a.Path)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return fail("%v", err)
	}
	if len(data) == 0 {
		return ok("(empty file)")
	}
	if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
		return fail("%s looks like a binary file", a.Path)
	}

	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	start := max(a.Offset, 1)
	limit := a.Limit
	if limit <= 0 {
		limit = defaultReadLimit
	}
	limit = min(limit, maxReadLimit)
	if start > len(lines) {
		return fail("offset %d is past end of file (%d lines)", start, len(lines))
	}
	end := min(start-1+limit, len(lines))

	var b strings.Builder
	for i := start; i <= end; i++ {
		line := lines[i-1]
		if utf8.RuneCountInString(line) > maxLineRunes {
			line = string([]rune(line)[:maxLineRunes]) + "... [line truncated]"
		}
		fmt.Fprintf(&b, "%d: %s\n", i, line)
	}
	if end < len(lines) {
		fmt.Fprintf(&b, "... (lines %d-%d of %d; use offset=%d to continue)\n", start, end, len(lines), end+1)
	}
	return ok("%s", b.String())
}

func list(dir string) Result {
	entries, err := os.ReadDir(dir) // 已按名称排序
	if err != nil {
		return fail("%v", err)
	}
	if len(entries) == 0 {
		return ok("(empty directory)")
	}
	var b strings.Builder
	for i, e := range entries {
		if i == maxReadLimit {
			fmt.Fprintf(&b, "... (%d more entries)\n", len(entries)-i)
			break
		}
		b.WriteString(e.Name())
		if e.IsDir() {
			b.WriteByte('/')
		}
		b.WriteByte('\n')
	}
	return ok("%s", b.String())
}

func write(cwd string, a WriteArgs) Result {
	if a.Path == "" || a.Content == nil {
		return fail("path and content are required")
	}
	target := Resolve(cwd, a.Path)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fail("%v", err)
	}
	if err := os.WriteFile(target, []byte(*a.Content), 0o644); err != nil {
		return fail("%v", err)
	}
	return ok("wrote %d bytes to %s", len(*a.Content), a.Path)
}

func edit(cwd string, a EditArgs) Result {
	switch {
	case a.Path == "" || a.OldString == "" || a.NewString == nil:
		return fail("path, old_string and new_string are required; old_string must not be empty")
	case a.OldString == *a.NewString:
		return fail("new_string must differ from old_string")
	}
	target := Resolve(cwd, a.Path)
	data, err := os.ReadFile(target)
	if errors.Is(err, os.ErrNotExist) {
		return fail("%s does not exist; use write to create it", a.Path)
	}
	if err != nil {
		return fail("%v", err)
	}

	// 宁可失败也不猜：让模型补充上下文后重试。
	count := strings.Count(string(data), a.OldString)
	if count == 0 {
		return fail("old_string not found in %s", a.Path)
	}
	if count > 1 && !a.ReplaceAll {
		return fail("old_string matched %d times in %s; add surrounding context or set replace_all", count, a.Path)
	}
	updated := strings.ReplaceAll(string(data), a.OldString, *a.NewString)
	if err := os.WriteFile(target, []byte(updated), 0o644); err != nil {
		return fail("%v", err)
	}
	return ok("replaced %d occurrence(s) in %s", count, a.Path)
}
