package session

import (
	"os"
	"reflect"
	"testing"

	"github.com/treemakerli/TreeAgent/internal/llm"
)

func TestResumeAfterPartialWrite(t *testing.T) {
	dir := t.TempDir()
	s, err := Create(dir, Meta{Title: "t", Model: "m", CWD: "/w"})
	if err != nil {
		t.Fatal(err)
	}
	first := llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{
		{ID: "c1", Type: "function", Function: llm.FunctionCall{Name: "read", Arguments: "{}"}},
	}}
	if err := s.Append(first); err != nil {
		t.Fatal(err)
	}
	// 模拟进程在写一行的中途崩溃。
	if _, err := s.file.WriteString("{\"type\":\"mess"); err != nil {
		t.Fatal(err)
	}
	s.Close()

	second := llm.Message{Role: "tool", ToolCallID: "c1", Content: "ok"}
	s, err = Open(dir, s.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(second); err != nil {
		t.Fatal(err)
	}
	s.Close()

	s, err = Open(dir, s.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !reflect.DeepEqual(s.Messages, []llm.Message{first, second}) || s.Meta.CWD != "/w" {
		t.Fatalf("恢复结果不一致: %+v", s)
	}

	info, err := os.Stat(pathOf(dir, s.Meta.ID))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("会话文件权限应为 0600: %v %v", info.Mode(), err)
	}
	if metas, err := List(dir); err != nil || len(metas) != 1 {
		t.Fatalf("List = %v, %v", metas, err)
	}
}

func TestOpenRejectsPathInID(t *testing.T) {
	if _, err := Open(t.TempDir(), "../../etc"); err == nil {
		t.Fatal("应拒绝")
	}
}
