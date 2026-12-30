package session

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/treemakerli/TreeAgent/internal/llm"
)

func openStore(t *testing.T, path string) *Store {
	t.Helper()
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func newSession(t *testing.T, st *Store) *Session {
	t.Helper()
	s, err := st.Create(Meta{Title: "t", Model: "m", CWD: "/w", SystemPrompt: "sys"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestReopenRestoresSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "含 空格?#%.db")
	st := openStore(t, path)
	s := newSession(t, st)

	call := llm.ToolCall{ID: "c1", Type: "function", Function: llm.FunctionCall{Name: "read", Arguments: "{}"}}
	for _, err := range []error{
		s.Append(llm.Message{Role: "user", Content: "你好\n'); DROP TABLE messages; --"}),
		s.AppendReply(llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{call}},
			Turn{FinishReason: "tool_calls", Usage: llm.Usage{PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10}, Latency: time.Second}),
		s.AppendToolResult(ToolRun{Call: call, Output: "ok", Duration: 5 * time.Millisecond}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	st = openStore(t, path)
	got, err := st.Load(s.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Messages, s.Messages) || !reflect.DeepEqual(got.Meta, s.Meta) {
		t.Fatalf("恢复结果不一致:\n%+v\n%+v", got, s)
	}
	if metas, err := st.List(); err != nil || len(metas) != 1 {
		t.Fatalf("List = %v, %v", metas, err)
	}

	// 两张记录表都应指向那条 assistant 消息。
	var name, role string
	var tokens, duration int
	err = st.db.QueryRow(`
		SELECT m.role, c.name, c.duration_ms, a.total_tokens
		FROM messages m JOIN tool_calls c ON c.message_id = m.id JOIN api_turns a ON a.message_id = m.id`,
	).Scan(&role, &name, &duration, &tokens)
	if err != nil || role != "assistant" || name != "read" || duration != 5 || tokens != 10 {
		t.Fatalf("%s %s %d %d %v", role, name, duration, tokens, err)
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("数据库权限应为 0600: %v %v", info, err)
	}
}

func TestFailedWriteLeavesNothing(t *testing.T) {
	st := openStore(t, filepath.Join(t.TempDir(), "a.db"))
	s := newSession(t, st)
	if _, err := st.db.Exec("DROP TABLE api_turns"); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendReply(llm.Message{Role: "assistant", Content: "x"}, Turn{}); err == nil {
		t.Fatal("应报错")
	}
	var rows int
	if err := st.db.QueryRow("SELECT COUNT(*) FROM messages").Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || len(s.Messages) != 0 {
		t.Fatalf("留下了写到一半的数据: 数据库 %d 条，内存 %d 条", rows, len(s.Messages))
	}
}

func TestConcurrentProcessesCanWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	var wg sync.WaitGroup
	for range 4 {
		s := newSession(t, openStore(t, path)) // 各自打开数据库，相当于多个进程
		wg.Go(func() {
			for range 25 {
				if err := s.Append(llm.Message{Role: "user", Content: "x"}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestLoadUnknownSession(t *testing.T) {
	st := openStore(t, filepath.Join(t.TempDir(), "a.db"))
	if _, err := st.Load("nope"); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("err = %v", err)
	}
}
