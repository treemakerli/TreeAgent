//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
)

// Each exchange is one HTTP attempt. A tool's expected result must appear
// beside the original assistant call in every subsequent model request.
type exchange struct {
	chunks                   []string
	id, name, args, result   string
	serverError, interrupted bool
}

func text(chunks ...string) exchange { return exchange{chunks: chunks} }
func tool(id, name, args, result string) exchange {
	return exchange{id: id, name: name, args: args, result: result}
}

// Decode the wire format independently of the production request types.
type function struct{ Name, Arguments string }
type call struct {
	ID, Type string
	Function function
}
type message struct {
	Role, Content string
	Calls         []call `json:"tool_calls"`
	CallID        string `json:"tool_call_id"`
}
type toolSpec struct {
	Type     string
	Function struct{ Name string }
}
type request struct {
	Model    string
	Stream   bool
	Messages []message
	Tools    []toolSpec
}

func fakeModel(t *testing.T, prompt string, script []exchange) string {
	t.Helper()
	var mu sync.Mutex
	attempts := 0
	var previous request
	want := []message{{Role: "user", Content: prompt}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		fail := func(format string, args ...any) {
			t.Errorf("model request %d: %s", attempts, fmt.Sprintf(format, args...))
			http.Error(w, "unexpected request", http.StatusBadRequest)
		}
		if attempts > len(script) {
			fail("unexpected extra request")
			return
		}
		if r.Method != "POST" || r.URL.RequestURI() != "/chat/completions" || r.Header.Get("Accept") != "text/event-stream" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Authorization") != "Bearer e2e-only" {
			fail("wrong HTTP method, path or headers: %s %s", r.Method, r.URL)
			return
		}
		var req request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "scripted" || !req.Stream {
			fail("invalid JSON, model or stream flag: %v, %q, %v", err, req.Model, req.Stream)
			return
		}
		if len(req.Messages) != 1+len(want) || req.Messages[0].Role != "system" || req.Messages[0].Content == "" {
			fail("want system prompt + %d messages, got %d total", len(want), len(req.Messages))
			return
		}
		for i, expected := range want {
			got := req.Messages[i+1]
			if got.CallID != expected.CallID {
				fail("messages[%d].tool_call_id = %q, want %q", i+1, got.CallID, expected.CallID)
				return
			}
			if !reflect.DeepEqual(got, expected) {
				fail("messages[%d] = %+v, want %+v", i+1, got, expected)
				return
			}
		}
		if attempts > 1 && script[attempts-2].serverError && !reflect.DeepEqual(req, previous) {
			fail("retry changed the request")
			return
		}
		previous = req
		step := script[attempts-1]
		if step.serverError {
			http.Error(w, "retry this attempt", http.StatusInternalServerError)
			return
		}
		if step.name != "" {
			if !slices.ContainsFunc(req.Tools, func(spec toolSpec) bool { return spec.Type == "function" && spec.Function.Name == step.name }) {
				fail("missing tool definition: %s", step.name)
				return
			}
			c := call{ID: step.id, Type: "function", Function: function{step.name, step.args}}
			want = append(want, message{Role: "assistant", Calls: []call{c}}, message{Role: "tool", CallID: step.id, Content: step.result})
		}
		step.stream(w)
	}))
	t.Cleanup(func() {
		srv.Close()
		if attempts != len(script) {
			t.Errorf("model received %d requests, want %d", attempts, len(script))
		}
	})
	return strconv.Itoa(srv.Listener.Addr().(*net.TCPAddr).Port)
}

func (s exchange) stream(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(delta map[string]any, finish string) {
		choice := map[string]any{"index": 0, "delta": delta, "finish_reason": finish}
		data, _ := json.Marshal(map[string]any{"choices": []any{choice}})
		fmt.Fprintf(w, "data: %s\n\n", data)
		w.(http.Flusher).Flush()
	}
	for _, part := range s.chunks {
		event(map[string]any{"content": part}, "")
	}
	finish := "stop"
	if s.name != "" {
		finish = "tool_calls"
		// Split even valid arguments across events to exercise delta assembly.
		head := map[string]any{"index": 0, "type": "function", "id": s.id, "function": map[string]string{"name": s.name, "arguments": s.args[:1]}}
		tail := map[string]any{"index": 0, "function": map[string]string{"arguments": s.args[1:]}}
		for _, part := range []any{head, tail} {
			event(map[string]any{"tool_calls": []any{part}}, "")
		}
	}
	// No finish_reason or [DONE], even if the tool arguments look complete.
	if s.interrupted {
		return
	}
	event(map[string]any{}, finish)
	fmt.Fprint(w, "data: [DONE]\n\n")
}
