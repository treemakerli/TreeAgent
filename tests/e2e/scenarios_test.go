//go:build e2e

package e2e_test

import (
	"strings"
	"testing"

	"github.com/treemakerli/TreeAgent/tests/internal/acpclient"
)

func TestE01_Stream(t *testing.T) {
	s := start(t, "打个招呼", text("你好", "，", "TreeAgent！"))
	s.run("end_turn", 1, "你好，TreeAgent！")
	if len(s.chunks) < 2 {
		t.Fatalf("expected streaming ACP text, got %q", s.chunks)
	}
}

func TestE02_Read(t *testing.T) {
	read := tool("r1", "read", `{"path":"note.txt"}`, "1: blue\n2: green\n")
	s := start(t, "note.txt 第二行是什么？", read, text("green"))
	s.file("note.txt", "blue\ngreen\n")
	s.run("end_turn", 2, "green", "r1:read:in_progress", "r1:completed")
	s.expectFile("note.txt", "blue\ngreen\n")
}

func writeNote(result string) exchange {
	return tool("w1", "write", `{"path":"note.txt","content":"hello"}`, result)
}

func TestE03_AllowWrite(t *testing.T) {
	write := writeNote("wrote 5 bytes to note.txt")
	s := start(t, "写入 note.txt", write, text("已写入"))
	s.permission(write, "allow", func() { s.expectAbsent("note.txt") })
	s.run("end_turn", 2, "已写入", "w1:write:pending", "w1:in_progress", "w1:completed")
	s.expectFile("note.txt", "hello")
}

func TestE04_RejectWrite(t *testing.T) {
	write := writeNote("ERROR: user declined to run this tool")
	s := start(t, "写入 note.txt", write, text("已放弃写入"))
	s.permission(write, "reject", func() { s.expectAbsent("note.txt") })
	s.run("end_turn", 2, "已放弃写入", "w1:write:pending", "w1:failed")
	s.expectAbsent("note.txt")
}

func TestE05_ReadThenEdit(t *testing.T) {
	const original = `{"timeout":30,"retry":3}`
	read := tool("r1", "read", `{"path":"config.json"}`, "1: "+original+"\n")
	edit := tool("e1", "edit", `{"path":"config.json","old_string":"30","new_string":"60"}`, "replaced 1 occurrence(s) in config.json")
	s := start(t, "将 config.json 的 timeout 从 30 改成 60", read, edit, text("修改完成"))
	s.file("config.json", original)
	s.permission(edit, "allow", func() { s.expectFile("config.json", original) })
	s.run("end_turn", 3, "修改完成", "r1:read:in_progress", "r1:completed", "e1:edit:pending", "e1:in_progress", "e1:completed")
	s.expectFile("config.json", `{"timeout":60,"retry":3}`)
}

func TestE06_CancelPending(t *testing.T) {
	write := writeNote("")
	s := start(t, "写入 note.txt", write)
	s.permission(write, "cancel", func() { s.expectAbsent("note.txt") })
	s.run("cancelled", 1, "", "w1:write:pending", "w1:failed")
	s.expectAbsent("note.txt")
}

func TestE07_Retry500(t *testing.T) {
	s := start(t, "重试后回答", exchange{serverError: true}, text("恢复正常"))
	s.run("end_turn", 1, "恢复正常") // two HTTP attempts, one agent step
}

func TestE08_TruncatedStream(t *testing.T) {
	broken := writeNote("")
	broken.chunks = []string{"正在准备"}
	broken.interrupted = true
	s := start(t, "准备写入 note.txt", broken)
	r := s.send(-32603)
	if !strings.Contains(r.Error.Message, "模型流提前中断") || len(r.Updates) != 1 || r.Updates[0].SessionUpdate != "agent_message_chunk" || r.Updates[0].Text(t) != "正在准备" {
		t.Fatalf("expected only partial text and stream error: %s, %+v", r.Error.Message, r.Updates)
	}
	s.expectAbsent("note.txt")
}

func TestE09_MaxSteps(t *testing.T) {
	read := tool("r1", "read", `{"path":"note.txt"}`, "1: again\n")
	again := read
	again.id = "r2"
	s := startWithFlags(t, []string{"-max-steps=2"}, "反复读取 note.txt", read, again)
	s.file("note.txt", "again")
	s.run("max_turn_requests", 2, "", "r1:read:in_progress", "r1:completed", "r2:read:in_progress", "r2:completed")
}

func TestE10_Restart(t *testing.T) {
	read := tool("r1", "read", `{"path":"note.txt"}`, "1: original\n")
	s := start(t, "读取 note.txt", read, text("原文：", "original"))
	s.file("note.txt", "original")
	trace := s.run("end_turn", 2, "原文：original", "r1:read:in_progress", "r1:completed")
	// Replay must use the stored tool output, not re-read today's file.
	s.file("note.txt", "changed")
	c := s.launch()
	r := c.Call("session/load", map[string]any{"sessionId": s.id, "cwd": s.cwd, "mcpServers": []any{}}, 0)
	u := r.Updates
	if len(u) != 3 || u[0].SessionUpdate != "user_message_chunk" || u[0].Text(t) != s.prompt || u[1].SessionUpdate != "tool_call" || u[1].ToolCallID != read.id || u[1].Name != "read" || u[1].Status != "completed" || u[2].SessionUpdate != "agent_message_chunk" || u[2].Text(t) != "原文：original" {
		t.Fatalf("wrong replay: %+v", u)
	}
	for _, event := range u {
		if event.Meta.TreeAgent.TraceID != trace {
			t.Fatalf("replayed trace %q, want %q", event.Meta.TreeAgent.TraceID, trace)
		}
	}
	output := acpclient.Decode[[]struct{ Content struct{ Text string } }](t, u[1].Content)
	if len(output) != 1 || output[0].Content.Text != read.result {
		t.Fatalf("wrong persisted read: %s", u[1].Content)
	}
	r = c.Call("session/stats", map[string]any{"sessionId": s.id, "traceId": trace}, 0)
	stats := acpclient.Decode[struct {
		SessionID, TraceID, Status, StopReason, Model string
		Steps, ToolCalls                              int
		Rounds                                        []struct{ SpanID, FinishReason string }
		Tools                                         []struct {
			Name          string
			Calls, Errors int
		}
		Spans []struct{ SpanID, Kind, Name, Status string }
	}](t, r.Result)
	if stats.SessionID != s.id || stats.TraceID != trace || stats.Model != "deepseek/scripted" || stats.Status != "ok" || stats.StopReason != "end_turn" || stats.Steps != 2 || stats.ToolCalls != 1 || len(stats.Rounds) != 2 || len(stats.Tools) != 1 || stats.Tools[0].Name != "read" || stats.Tools[0].Calls != 1 || stats.Tools[0].Errors != 0 {
		t.Fatalf("wrong restored stats: %s", r.Result)
	}
	llmSpans := map[string]bool{}
	tools := 0
	for _, span := range stats.Spans {
		if span.SpanID == "" || span.Status != "ok" {
			t.Fatalf("bad restored span: %+v", span)
		}
		if span.Kind == "llm" {
			llmSpans[span.SpanID] = true
		}
		if span.Kind == "tool" && span.Name == "read" {
			tools++
		}
	}
	if tools != 1 || len(llmSpans) != 2 || !llmSpans[stats.Rounds[0].SpanID] || !llmSpans[stats.Rounds[1].SpanID] {
		t.Fatalf("wrong restored spans: %s", r.Result)
	}
	c.Shutdown()
}
