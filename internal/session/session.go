// Package session 用 SQLite 保存会话。表结构和每个字段的含义见 schema.sql。
package session

import (
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	_ "modernc.org/sqlite" // 注册名为 sqlite 的驱动

	"github.com/treemakerli/TreeAgent/internal/llm"
)

//go:embed schema.sql
var schema string

// 固定宽度的 UTC 时间，按文本排序就是按时间排序。
const timeLayout = "2006-01-02T15:04:05.000Z07:00"

// ErrNotFound 表示会话 ID 不存在，ErrBusy 表示会话正在别处执行任务。
var (
	ErrNotFound = errors.New("会话不存在")
	ErrBusy     = errors.New("会话正在执行另一个任务")
)

type Store struct {
	db    *sql.DB
	locks string // 锁文件目录，每个会话一个空文件
}

// OpenStore 打开数据库，文件或表不存在时自动创建。
func OpenStore(path string) (*Store, error) {
	locks := filepath.Join(filepath.Dir(path), "locks")
	if err := os.MkdirAll(locks, 0o700); err != nil {
		return nil, err
	}
	// 会话里可能有源码和命令输出，先以 0600 建好文件，SQLite 的附属文件会沿用这个权限。
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()

	options := url.Values{
		"_pragma": {"busy_timeout(5000)", "journal_mode(WAL)", "foreign_keys(1)"},
		"_txlock": {"immediate"}, // 多个 treeagent 同时写时排队，而不是报 database is locked
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: options.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("初始化数据库 %s 失败: %w", path, err)
	}
	return &Store{db: db, locks: locks}, nil
}

// newID 生成 n 字节的随机十六进制 ID：会话 4 字节（8 位），span 8 字节（16 位），trace 16 字节（32 位）。
func newID(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// NewSpanID 生成 16 位十六进制的 span ID。随机源失败时 panic，实际上不会发生。
func NewSpanID() string {
	id, err := newID(8)
	if err != nil {
		panic(err)
	}
	return id
}

func (st *Store) Close() error { return st.db.Close() }

type Meta struct {
	ID           string
	Title        string
	Model        string
	CWD          string
	SystemPrompt string
	CreatedAt    time.Time
}

// Session 是一次会话。Messages 是 messages 表的内存副本，只能通过 Append 系列方法追加。
type Session struct {
	Meta     Meta
	Messages []llm.Message
	store    *Store
	saved    bool // sessions 表里是否已有这一行
}

// Create 新建会话，ID 和创建时间由这里生成。
// 写入第一条消息时才一起落库，所以数据库里没有空会话。
func (st *Store) Create(meta Meta) (*Session, error) {
	id, err := newID(4)
	if err != nil {
		return nil, err
	}
	meta.ID = id
	meta.CreatedAt = time.Now().UTC().Truncate(time.Millisecond)
	return &Session{Meta: meta, store: st}, nil
}

// Lock 独占会话，直到调用返回的 unlock。拿不到时立即返回 ErrBusy。
//
// 每次执行任务前都要加锁：两个进程同时续写会把历史交错在一起。加锁后会重新读取历史，
// 所以命令行和图形客户端可以轮流使用同一个会话。进程崩溃时系统会自动释放锁。
func (s *Session) Lock() (unlock func(), err error) {
	f, err := os.OpenFile(filepath.Join(s.store.locks, s.Meta.ID), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: %s", ErrBusy, s.Meta.ID)
		}
		return nil, err
	}
	if s.saved {
		latest, err := s.store.Load(s.Meta.ID)
		if err != nil {
			f.Close()
			return nil, err
		}
		s.Messages = latest.Messages
	}
	return func() { f.Close() }, nil // 关闭文件即释放锁
}

const selectMeta = "SELECT id, title, model, cwd, system_prompt, created_at FROM sessions "

// Load 恢复会话，读出全部历史消息。
func (st *Store) Load(id string) (*Session, error) {
	meta, err := scanMeta(st.db.QueryRow(selectMeta+"WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}

	rows, err := st.db.Query(`
		SELECT role, content, COALESCE(tool_calls, ''), COALESCE(tool_call_id, '')
		FROM messages WHERE session_id = ? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	s := &Session{Meta: meta, store: st, saved: true}
	for rows.Next() {
		var m llm.Message
		var calls string
		if err := rows.Scan(&m.Role, &m.Content, &calls, &m.ToolCallID); err != nil {
			return nil, err
		}
		if calls != "" {
			if err := json.Unmarshal([]byte(calls), &m.ToolCalls); err != nil {
				return nil, fmt.Errorf("会话 %s 第 %d 条消息的 tool_calls 损坏: %w", id, len(s.Messages)+1, err)
			}
		}
		s.Messages = append(s.Messages, m)
	}
	return s, rows.Err()
}

// List 返回所有会话信息，新的在前。
func (st *Store) List() ([]Meta, error) {
	rows, err := st.db.Query(selectMeta + "ORDER BY created_at DESC, rowid DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var metas []Meta
	for rows.Next() {
		meta, err := scanMeta(rows)
		if err != nil {
			return nil, err
		}
		metas = append(metas, meta)
	}
	return metas, rows.Err()
}

func scanMeta(row interface{ Scan(...any) error }) (Meta, error) {
	var m Meta
	var created string
	if err := row.Scan(&m.ID, &m.Title, &m.Model, &m.CWD, &m.SystemPrompt, &created); err != nil {
		return Meta{}, err
	}
	var err error
	m.CreatedAt, err = time.Parse(timeLayout, created)
	return m, err
}

// Append 追加一条消息。
func (s *Session) Append(m llm.Message) error { return s.save(m, nil) }

// StartRun 生成任务 ID（trace）和根 span ID，并在 runs 表新建一行；
// 任务结束时调用 FinishRun 收尾。
// 调用前必须先写入一条消息，确保 sessions 表里已有这一行，否则外键不满足。
func (s *Session) StartRun() (traceID, rootSpanID string, err error) {
	traceID, err = newID(16)
	if err != nil {
		return "", "", err
	}
	rootSpanID, err = newID(8)
	if err != nil {
		return "", "", err
	}
	_, err = s.store.db.Exec(
		"INSERT INTO runs (trace_id, session_id, created_at) VALUES (?, ?, ?)", traceID, s.Meta.ID, now())
	if err != nil {
		return "", "", err
	}
	return traceID, rootSpanID, nil
}

// RunResult 是一次任务的收尾统计。
type RunResult struct {
	StopReason   string
	Status       string    // 根 span 的状态：ok | error | cancelled
	StartedAt    time.Time // 任务开始时间，根 span 的 started_at
	RootSpanID   string    // 根 span 的 span_id
	Wall         time.Duration
	ContextBuild time.Duration
	LLM          time.Duration
	Tool         time.Duration
	Approval     time.Duration
}

// FinishRun 写入任务的结束时间、结束原因和各阶段耗时，并在 spans 表补上根 span。
func (s *Session) FinishRun(traceID string, r RunResult) error {
	tx, err := s.store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() // 提交之后再调用没有作用

	if _, err := tx.Exec(`
		UPDATE runs SET finished_at = ?, stop_reason = ?, wall_ms = ?, context_build_ms = ?,
		                llm_ms = ?, tool_ms = ?, approval_ms = ?
		WHERE trace_id = ?`,
		now(), r.StopReason, r.Wall.Milliseconds(), r.ContextBuild.Milliseconds(),
		r.LLM.Milliseconds(), r.Tool.Milliseconds(), r.Approval.Milliseconds(), traceID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		INSERT INTO spans (span_id, trace_id, parent_span_id, session_id, kind, name,
		                   started_at, offset_ms, duration_ms, status, created_at)
		VALUES (?, ?, NULL, ?, 'run', 'run', ?, 0, ?, ?, ?)`,
		r.RootSpanID, traceID, s.Meta.ID, r.StartedAt.UTC().Format(timeLayout),
		float64(r.Wall)/float64(time.Millisecond), r.Status, now()); err != nil {
		return err
	}
	return tx.Commit()
}

// Span 是一次任务里的一个耗时单元，见 schema.sql 的 spans 表。
// ParentSpanID 为空表示挂在根 span 下。
type Span struct {
	SpanID       string
	TraceID      string
	ParentSpanID string
	Kind         string // run | step | context_build | llm | approval | tool
	Name         string
	StartedAt    time.Time
	OffsetMs     float64 // 相对任务开始的毫秒数
	DurationMs   float64
	Status       string // ok | error | cancelled
}

// AppendSpan 在 spans 表记录一个耗时单元。
func (s *Session) AppendSpan(sp Span) error {
	var parent any // 根 span 的 parent 存 NULL
	if sp.ParentSpanID != "" {
		parent = sp.ParentSpanID
	}
	_, err := s.store.db.Exec(`
		INSERT INTO spans (span_id, trace_id, parent_span_id, session_id, kind, name,
		                   started_at, offset_ms, duration_ms, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sp.SpanID, sp.TraceID, parent, s.Meta.ID, sp.Kind, sp.Name,
		sp.StartedAt.UTC().Format(timeLayout), sp.OffsetMs, sp.DurationMs, sp.Status, now())
	return err
}

// Turn 是一次模型请求的统计。
type Turn struct {
	TraceID      string // 所属任务，空表示不关联
	SpanID       string // 这次请求的 llm span
	FinishReason string
	Usage        llm.Usage
	Latency      time.Duration
	TTFT         time.Duration // 首包耗时，0 表示没有测到
}

// AppendReply 追加模型回复，同时在 api_turns 记录这次请求。
func (s *Session) AppendReply(m llm.Message, t Turn) error {
	return s.save(m, func(tx *sql.Tx, messageID int64) error {
		_, err := tx.Exec(`
			INSERT INTO api_turns (session_id, message_id, trace_id, span_id, prompt_tokens, completion_tokens,
			                       total_tokens, cache_hit_tokens, cache_miss_tokens,
			                       reasoning_tokens, credit, ttft_ms,
			                       latency_ms, finish_reason, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			s.Meta.ID, messageID, nullableString(t.TraceID), nullableString(t.SpanID),
			t.Usage.PromptTokens, t.Usage.CompletionTokens,
			t.Usage.TotalTokens, t.Usage.CachedPromptTokens(), t.Usage.UncachedPromptTokens(),
			t.Usage.ReasoningTokens(), t.Usage.Credit, t.TTFT.Milliseconds(),
			t.Latency.Milliseconds(), t.FinishReason, now())
		return err
	})
}

// nullableString 把空字符串存成 NULL，用来表示“没有关联”。
func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// ToolRun 是一次工具调用的结果。Duration 为 0 表示没有执行。
type ToolRun struct {
	TraceID  string // 所属任务，空表示不关联
	SpanID   string // 这次调用的 tool span
	Call     llm.ToolCall
	Output   string
	IsError  bool
	Duration time.Duration
}

// AppendToolResult 追加一条 tool 消息，同时在 tool_calls 记录这次执行。
func (s *Session) AppendToolResult(r ToolRun) error {
	m := llm.Message{Role: "tool", ToolCallID: r.Call.ID, Content: r.Output}
	return s.save(m, func(tx *sql.Tx, _ int64) error {
		var duration any
		if r.Duration > 0 {
			duration = r.Duration.Milliseconds()
		}
		// 工具结果总是紧跟在发起调用的 assistant 消息之后，所以取最近的一条。
		_, err := tx.Exec(`
			INSERT INTO tool_calls (session_id, message_id, trace_id, span_id, call_id, name, args, output,
			                        is_error, duration_ms, created_at)
			VALUES (?1, (SELECT MAX(id) FROM messages WHERE session_id = ?1 AND role = 'assistant'),
			        ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10)`,
			s.Meta.ID, nullableString(r.TraceID), nullableString(r.SpanID), r.Call.ID, r.Call.Function.Name,
			r.Call.Function.Arguments, r.Output, r.IsError, duration, now())
		return err
	})
}

// save 在一个事务里写入消息和相关记录，提交成功后才更新内存。
// 任何一步失败都不会留下只写了一半的数据。
func (s *Session) save(m llm.Message, related func(tx *sql.Tx, messageID int64) error) error {
	var calls, callID any // 没有值时存 NULL
	if len(m.ToolCalls) > 0 {
		data, err := json.Marshal(m.ToolCalls)
		if err != nil {
			return err
		}
		calls = string(data)
	}
	if m.ToolCallID != "" {
		callID = m.ToolCallID
	}

	tx, err := s.store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() // 提交之后再调用没有作用

	if !s.saved {
		_, err := tx.Exec(`
			INSERT INTO sessions (id, title, model, cwd, system_prompt, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`,
			s.Meta.ID, s.Meta.Title, s.Meta.Model, s.Meta.CWD, s.Meta.SystemPrompt,
			s.Meta.CreatedAt.Format(timeLayout))
		if err != nil {
			return err
		}
	}

	result, err := tx.Exec(`
		INSERT INTO messages (session_id, seq, role, content, tool_calls, tool_call_id, created_at)
		VALUES (?1, (SELECT COALESCE(MAX(seq), 0) + 1 FROM messages WHERE session_id = ?1),
		        ?2, ?3, ?4, ?5, ?6)`,
		s.Meta.ID, m.Role, m.Content, calls, callID, now())
	if err != nil {
		return err
	}
	if related != nil {
		messageID, err := result.LastInsertId()
		if err != nil {
			return err
		}
		if err := related(tx, messageID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.saved = true
	s.Messages = append(s.Messages, m)
	return nil
}

func now() string { return time.Now().UTC().Format(timeLayout) }
