package session

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
			Turn{FinishReason: "tool_calls", Usage: llm.Usage{
				PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10,
				PromptCacheHitTokens: 4, PromptCacheMissTokens: 3,
			}, Latency: time.Second}),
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
	var tokens, duration, hit, miss int
	err = st.db.QueryRow(`
		SELECT m.role, c.name, c.duration_ms, a.total_tokens, a.cache_hit_tokens, a.cache_miss_tokens
		FROM messages m JOIN tool_calls c ON c.message_id = m.id JOIN api_turns a ON a.message_id = m.id`,
	).Scan(&role, &name, &duration, &tokens, &hit, &miss)
	if err != nil || role != "assistant" || name != "read" || duration != 5 || tokens != 10 || hit != 4 || miss != 3 {
		t.Fatalf("%s %s %d %d %d %d %v", role, name, duration, tokens, hit, miss, err)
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
	if err := st.db.QueryRow("SELECT (SELECT COUNT(*) FROM sessions) + (SELECT COUNT(*) FROM messages)").Scan(&rows); err != nil {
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

func TestLockAlternatesBetweenProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	a := newSession(t, openStore(t, path))
	unlock, err := a.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Append(llm.Message{Role: "user", Content: "1"}); err != nil {
		t.Fatal(err)
	}

	b, err := openStore(t, path).Load(a.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Lock(); !errors.Is(err, ErrBusy) {
		t.Fatalf("另一边执行期间应拒绝: %v", err)
	}
	if err := a.Append(llm.Message{Role: "assistant", Content: "2"}); err != nil {
		t.Fatal(err)
	}
	unlock()

	// b 打开得早，加锁后应能看到 a 后来写的消息。
	unlock, err = b.Lock()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if len(b.Messages) != 2 {
		t.Fatalf("加锁后没有读到最新历史: %+v", b.Messages)
	}
}

func TestMigrateAddsCacheColumns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	// 旧版数据库：api_turns 没有缓存、推理和 run 列，tool_calls 没有 run_id，runs 表不存在。
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		CREATE TABLE sessions (id TEXT PRIMARY KEY, title TEXT NOT NULL, model TEXT NOT NULL,
			cwd TEXT NOT NULL, system_prompt TEXT NOT NULL, created_at TEXT NOT NULL);
		CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT NOT NULL, seq INTEGER NOT NULL,
			role TEXT NOT NULL, content TEXT NOT NULL, tool_calls TEXT, tool_call_id TEXT,
			created_at TEXT NOT NULL, UNIQUE (session_id, seq));
		CREATE TABLE tool_calls (id INTEGER PRIMARY KEY, session_id TEXT NOT NULL, message_id INTEGER NOT NULL,
			call_id TEXT NOT NULL, name TEXT NOT NULL, args TEXT NOT NULL, output TEXT NOT NULL,
			is_error INTEGER NOT NULL, duration_ms INTEGER, created_at TEXT NOT NULL);
		CREATE TABLE api_turns (id INTEGER PRIMARY KEY, session_id TEXT NOT NULL, message_id INTEGER NOT NULL,
			prompt_tokens INTEGER NOT NULL, completion_tokens INTEGER NOT NULL, total_tokens INTEGER NOT NULL,
			latency_ms INTEGER NOT NULL, finish_reason TEXT NOT NULL, created_at TEXT NOT NULL);
		INSERT INTO sessions VALUES ('s1', 't', 'm', '/w', 'sys', '2026-01-01T00:00:00.000Z');
		INSERT INTO messages VALUES (1, 's1', 1, 'assistant', 'hi', NULL, NULL, '2026-01-01T00:00:00.000Z');
		INSERT INTO tool_calls VALUES (1, 's1', 1, 'c1', 'read', '{}', 'ok', 0, 5, '2026-01-01T00:00:00.000Z');
		INSERT INTO api_turns VALUES (1, 's1', 1, 10, 2, 12, 5, 'stop', '2026-01-01T00:00:00.000Z');
	`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// 重复打开不应报错，相当于迁移可以反复执行。
	for range 2 {
		st := openStore(t, path)
		var total, hit, miss, reasoning, ttft int
		var credit float64
		var runID, toolRun sql.NullInt64
		if err := st.db.QueryRow(`SELECT total_tokens, cache_hit_tokens, cache_miss_tokens,
			reasoning_tokens, credit, ttft_ms, run_id FROM api_turns WHERE id = 1`).
			Scan(&total, &hit, &miss, &reasoning, &credit, &ttft, &runID); err != nil {
			t.Fatal(err)
		}
		if total != 12 || hit != 0 || miss != 0 || reasoning != 0 || credit != 0 || ttft != 0 || runID.Valid {
			t.Fatalf("旧 api_turns = total %d hit %d miss %d reasoning %d credit %v ttft %d run %v",
				total, hit, miss, reasoning, credit, ttft, runID)
		}
		if err := st.db.QueryRow(`SELECT run_id FROM tool_calls WHERE id = 1`).Scan(&toolRun); err != nil || toolRun.Valid {
			t.Fatalf("旧 tool_calls run_id 应为空: %v %v", toolRun, err)
		}

		// 迁移后新任务、模型请求和工具调用都能写入新字段。
		s, err := st.Load("s1")
		if err != nil {
			t.Fatal(err)
		}
		run, err := s.StartRun()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AppendReply(llm.Message{Role: "assistant", Content: "ok"}, Turn{
			RunID: run, FinishReason: "stop", TTFT: 250 * time.Millisecond,
			Usage: llm.Usage{PromptTokens: 20, CompletionTokens: 4, TotalTokens: 24,
				PromptCacheHitTokens: 16, PromptCacheMissTokens: 4,
				CompletionTokensDetails: &llm.CompletionTokensDetails{ReasoningTokens: 3}, Credit: 0.25},
		}); err != nil {
			t.Fatal(err)
		}
		call := llm.ToolCall{ID: "c2", Type: "function", Function: llm.FunctionCall{Name: "read", Arguments: "{}"}}
		if err := s.AppendToolResult(ToolRun{RunID: run, Call: call, Output: "ok", Duration: time.Millisecond}); err != nil {
			t.Fatal(err)
		}
		if err := s.FinishRun(run, RunResult{
			StopReason: "end_turn", Wall: 2 * time.Second, ContextBuild: 10 * time.Millisecond,
			LLM: time.Second, Tool: 5 * time.Millisecond, Approval: 20 * time.Millisecond,
		}); err != nil {
			t.Fatal(err)
		}

		if err := st.db.QueryRow(`SELECT cache_hit_tokens, cache_miss_tokens, reasoning_tokens, credit, ttft_ms, run_id
			FROM api_turns WHERE session_id = 's1' ORDER BY id DESC LIMIT 1`).
			Scan(&hit, &miss, &reasoning, &credit, &ttft, &runID); err != nil {
			t.Fatal(err)
		}
		if hit != 16 || miss != 4 || reasoning != 3 || credit != 0.25 || ttft != 250 || runID.Int64 != run {
			t.Fatalf("新 api_turns = hit %d miss %d reasoning %d credit %v ttft %d run %v",
				hit, miss, reasoning, credit, ttft, runID)
		}
		var tools int
		if err := st.db.QueryRow(`SELECT COUNT(*) FROM tool_calls WHERE run_id = ?`, run).Scan(&tools); err != nil || tools != 1 {
			t.Fatalf("tool_calls run 关联 = %d, %v", tools, err)
		}
		var stop string
		var finished sql.NullString
		var wall, contextMs, llmMs, toolMs, approvalMs int
		if err := st.db.QueryRow(`SELECT stop_reason, finished_at, wall_ms, context_build_ms, llm_ms, tool_ms, approval_ms
			FROM runs WHERE id = ?`, run).Scan(&stop, &finished, &wall, &contextMs, &llmMs, &toolMs, &approvalMs); err != nil {
			t.Fatal(err)
		}
		if stop != "end_turn" || !finished.Valid || wall != 2000 || contextMs != 10 || llmMs != 1000 || toolMs != 5 || approvalMs != 20 {
			t.Fatalf("runs = stop %q finished %v wall %d context %d llm %d tool %d approval %d",
				stop, finished, wall, contextMs, llmMs, toolMs, approvalMs)
		}
		st.Close()
	}
}

func TestLoadUnknownSession(t *testing.T) {
	st := openStore(t, filepath.Join(t.TempDir(), "a.db"))
	if _, err := st.Load("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}
