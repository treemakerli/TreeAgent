package acp

import (
	"encoding/json"
	"net/url"
	"os"
	"strings"

	"github.com/treemakerli/TreeAgent/internal/llm"
	"github.com/treemakerli/TreeAgent/internal/session"
	"github.com/treemakerli/TreeAgent/internal/tools"
)

func textChunk(kind, text string) messageChunk {
	return messageChunk{SessionUpdate: kind, Content: contentBlock{Type: "text", Text: text}}
}

// promptText 把客户端发来的内容块拼成一段文本。
func promptText(blocks []contentBlock) (string, *rpcError) {
	var b strings.Builder
	for _, block := range blocks {
		switch block.Type {
		case "text":
			b.WriteString(block.Text)
		case "resource_link": // 用户在客户端里引用的文件，把路径告诉模型，由它自己读
			target := block.URI
			if u, err := url.Parse(block.URI); err == nil && u.Scheme == "file" {
				target = u.Path
				if u.Fragment != "" {
					target += "#" + u.Fragment // 行号范围
				}
			}
			b.WriteString("[" + block.Name + "](" + target + ")")
		default:
			return "", errorf(codeInvalidParams, "不支持 %q 类型的内容", block.Type)
		}
	}
	if strings.TrimSpace(b.String()) == "" {
		return "", errorf(codeInvalidParams, "任务内容为空")
	}
	return b.String(), nil
}

func titleOf(prompt string) string {
	title := []rune(strings.Join(strings.Fields(prompt), " "))
	if len(title) > 60 {
		return string(title[:60]) + "..."
	}
	return string(title)
}

// describe 生成展示用的工具调用。用户会据此决定是否允许执行，所以内容不能省略。
// live 表示工具即将执行，此时可以从磁盘读到覆盖前的内容。
func describe(cwd string, call llm.ToolCall, live bool) toolCall {
	name, args := call.Function.Name, []byte(call.Function.Arguments)
	t := toolCall{ToolCallID: call.ID, Title: name, Name: name, Kind: "other"}
	if json.Valid(args) {
		t.RawInput = args
	}
	setPath := func(path string) string {
		if path == "" {
			return ""
		}
		full := tools.Resolve(cwd, path)
		t.Title = name + " " + path
		t.Locations = []location{{Path: full}}
		return full
	}

	// 参数不合法时字段为空，工具执行时会报错，这里照常展示。
	switch name {
	case "read":
		var a tools.ReadArgs
		json.Unmarshal(args, &a)
		t.Kind = "read"
		setPath(a.Path)
	case "write":
		var a tools.WriteArgs
		json.Unmarshal(args, &a)
		t.Kind = "edit"
		if path := setPath(a.Path); path != "" && a.Content != nil && live {
			diff := toolContent{Type: "diff", Path: path, NewText: a.Content}
			if old, err := os.ReadFile(path); err == nil {
				text := string(old)
				diff.OldText = &text
			}
			t.Content = []toolContent{diff}
		}
	case "edit":
		var a tools.EditArgs
		json.Unmarshal(args, &a)
		t.Kind = "edit"
		if path := setPath(a.Path); path != "" && a.NewString != nil {
			if a.ReplaceAll {
				t.Title += "（替换所有匹配）"
			}
			t.Content = []toolContent{{Type: "diff", Path: path, OldText: &a.OldString, NewText: a.NewString}}
		}
	case "bash":
		var a tools.BashArgs
		json.Unmarshal(args, &a)
		t.Kind = "execute"
		if a.Command != "" {
			t.Title = a.Command
		}
	}
	return t
}

// outcome 生成工具执行完的状态更新。
func outcome(call llm.ToolCall, output string, isError bool) toolCall {
	t := toolCall{ToolCallID: call.ID, Status: "completed"}
	if isError {
		t.Status = "failed"
	}
	// content 会整体替换之前的内容。改文件成功时不带它，让客户端继续显示 diff。
	if name := call.Function.Name; isError || (name != "write" && name != "edit") {
		t.Content = []toolContent{{Type: "content", Content: &contentBlock{Type: "text", Text: output}}}
	}
	return t
}

// replay 把保存的历史还原成客户端当时会看到的更新。
// traces 是每条任务对应的用户消息 seq（见 Store.RunTraces），重放的 update 带上
// _meta.treeagent.traceId 标出所属任务；没有对应任务的 update 不带 _meta。
func replay(s *session.Session, traces map[int]string) []any {
	results := map[string]string{}
	for _, m := range s.Messages {
		if m.Role == "tool" {
			results[m.ToolCallID] = m.Content
		}
	}

	var updates []any
	traceID := "" // 当前消息所属任务的任务 ID
	for i, m := range s.Messages {
		switch m.Role {
		case "user":
			// messages.seq 从 1 开始连续递增，Load 按 seq 读出，所以第 i 条的 seq 是 i+1。
			traceID = traces[i+1]
			updates = append(updates, withTrace(textChunk("user_message_chunk", m.Content), traceID))
		case "assistant":
			if m.Content != "" {
				updates = append(updates, withTrace(textChunk("agent_message_chunk", m.Content), traceID))
			}
			for _, call := range m.ToolCalls {
				output, done := results[call.ID]
				message, failed := strings.CutPrefix(output, "ERROR: ") // agent 给失败结果加的前缀
				t := describe(s.Meta.CWD, call, false)
				end := outcome(call, message, failed || !done)
				t.SessionUpdate, t.Status = "tool_call", end.Status
				if end.Content != nil {
					t.Content = end.Content
				}
				updates = append(updates, withTrace(t, traceID))
			}
		}
	}
	return updates
}

// withTrace 给重放的 update 加上 _meta.treeagent.traceId；没有对应任务时原样返回。
func withTrace(update any, traceID string) any {
	if traceID == "" {
		return update
	}
	meta := &updateMeta{TreeAgent: updateTrace{TraceID: traceID}}
	switch u := update.(type) {
	case messageChunk:
		u.Meta = meta
		return u
	case toolCall:
		u.Meta = meta
		return u
	}
	return update
}
