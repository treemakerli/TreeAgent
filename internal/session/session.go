// Package session 用只追加的 JSONL 文件保存会话，每行一条事件。
package session

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/treemakerli/TreeAgent/internal/llm"
)

type Meta struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Model        string    `json:"model"`
	CWD          string    `json:"cwd"`
	SystemPrompt string    `json:"system_prompt"`
	CreatedAt    time.Time `json:"created_at"`
}

// Turn 记录一次模型请求的统计。请求本身可由 Meta 和此前的消息还原，不重复保存。
type Turn struct {
	FinishReason string    `json:"finish_reason"`
	Usage        llm.Usage `json:"usage"`
	LatencyMS    int64     `json:"latency_ms"`
}

type event struct {
	Type    string       `json:"type"` // meta | message | turn
	Time    time.Time    `json:"time"`
	Meta    *Meta        `json:"meta,omitempty"`
	Message *llm.Message `json:"message,omitempty"`
	Turn    *Turn        `json:"turn,omitempty"`
}

type Session struct {
	Meta     Meta
	Messages []llm.Message
	file     *os.File
}

func Create(dir string, meta Meta) (*Session, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	id := make([]byte, 4)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	meta.ID = hex.EncodeToString(id)
	meta.CreatedAt = time.Now()
	// 会话里可能有源码和命令输出，只允许本人读写。
	f, err := os.OpenFile(pathOf(dir, meta.ID), os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	s := &Session{Meta: meta, file: f}
	if err := s.write(event{Type: "meta", Meta: &meta}); err != nil {
		f.Close()
		return nil, err
	}
	return s, nil
}

var validID = regexp.MustCompile("^[0-9a-f]{8}$")

// Open 恢复会话。上次写到一半的末行会被截掉，保证后续追加仍是合法 JSONL。
func Open(dir, id string) (*Session, error) {
	if !validID.MatchString(id) {
		return nil, fmt.Errorf("会话 ID %q 不合法", id)
	}
	path := pathOf(dir, id)
	s, size, err := load(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("会话 %s 不存在", id)
	}
	if err != nil {
		return nil, err
	}
	if err := os.Truncate(path, size); err != nil {
		return nil, err
	}
	if s.file, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
		return nil, err
	}
	return s, nil
}

// load 只读地解析会话文件，返回会话和完整行的总字节数。
func load(path string) (*Session, int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	s := &Session{}
	complete := bytes.LastIndexByte(data, '\n') + 1
	for i, line := range bytes.Split(data[:complete], []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var e event
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, 0, fmt.Errorf("%s 第 %d 行损坏: %w", path, i+1, err)
		}
		switch {
		case e.Meta != nil:
			s.Meta = *e.Meta
		case e.Message != nil:
			s.Messages = append(s.Messages, *e.Message)
		}
	}
	if s.Meta.ID == "" {
		return nil, 0, fmt.Errorf("%s 缺少会话信息", path)
	}
	return s, int64(complete), nil
}

// List 返回所有会话信息，新的在前。
func List(dir string) ([]Meta, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return nil, err
	}
	var metas []Meta
	for _, path := range paths {
		s, _, err := load(path)
		if err != nil {
			continue // 单个文件损坏不影响列表
		}
		metas = append(metas, s.Meta)
	}
	slices.SortFunc(metas, func(a, b Meta) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return metas, nil
}

// Append 先落盘再更新内存，两者不会出现“内存有、文件没有”的情况。
func (s *Session) Append(m llm.Message) error {
	if err := s.write(event{Type: "message", Message: &m}); err != nil {
		return err
	}
	s.Messages = append(s.Messages, m)
	return nil
}

func (s *Session) RecordTurn(t Turn) error { return s.write(event{Type: "turn", Turn: &t}) }

func (s *Session) Close() error { return s.file.Close() }

func (s *Session) write(e event) error {
	e.Time = time.Now()
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = s.file.Write(append(line, '\n'))
	return err
}

func pathOf(dir, id string) string { return filepath.Join(dir, id+".jsonl") }
