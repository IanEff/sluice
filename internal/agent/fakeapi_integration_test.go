//go:build integration

package agent_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// step is one scripted model reply: a shell command, a file write (claude
// only), or, as the zero value, the closing text [finalAnswer].
type step struct {
	shell string
	write string // path the claude Write tool creates
}

// exitStatus finds a command's exit status in a codex tool output, in the
// JSON newer versions send and the prose older ones do.
var exitStatus = regexp.MustCompile(`(?:exit_code\\":|Process exited with code )(\d+)`)

// finalAnswer is what the fake model says once its script runs out.
const finalAnswer = "FAKE-MODEL-DONE"

// fakeAPI is a loopback stand-in for the Anthropic Messages and OpenAI
// Responses APIs. It records every request body and replays its script, one
// step per model request that can carry tool calls.
type fakeAPI struct {
	URL string

	mu     sync.Mutex
	script []step
	next   int
	bodies []string
}

func newFakeAPI(t *testing.T, script ...step) *fakeAPI {
	t.Helper()
	f := &fakeAPI{script: script}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

// ServeHTTP answers model requests and refuses everything else.
func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodies = append(f.bodies, string(raw))

	switch {
	case strings.HasSuffix(r.URL.Path, "/count_tokens"):
		writeJSON(w, map[string]any{"input_tokens": 1})
	case strings.HasSuffix(r.URL.Path, "/messages"):
		f.anthropic(w, raw)
	case strings.HasSuffix(r.URL.Path, "/responses"):
		f.openai(w, raw)
	default:
		http.NotFound(w, r)
	}
}

// requests returns every recorded request body, concatenated.
func (f *fakeAPI) requests() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.bodies, "\n")
}

func (f *fakeAPI) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bodies)
}

// toolResults returns the tool results the CLI sent back to the model, taken
// from the latest request that carries any. refused reports a result the CLI
// marked as an error (claude) or a command with a non-zero exit (codex).
func (f *fakeAPI) toolResults() (results []string, refused []bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, body := range f.bodies {
		var req struct {
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
			Input []map[string]json.RawMessage `json:"input"`
		}
		if json.Unmarshal([]byte(body), &req) != nil {
			continue
		}
		var got []string
		var bad []bool
		for _, m := range req.Messages {
			var blocks []struct {
				Type    string          `json:"type"`
				IsError bool            `json:"is_error"`
				Content json.RawMessage `json:"content"`
			}
			if json.Unmarshal(m.Content, &blocks) != nil {
				continue // a plain string message
			}
			for _, b := range blocks {
				if b.Type == "tool_result" {
					got, bad = append(got, string(b.Content)), append(bad, b.IsError)
				}
			}
		}
		for _, item := range req.Input {
			if out, ok := item["output"]; ok {
				s := string(out)
				code := exitStatus.FindStringSubmatch(s)
				got, bad = append(got, s), append(bad, code != nil && code[1] != "0")
			}
		}
		if len(got) > 0 {
			results, refused = got, bad
		}
	}
	return results, refused
}

func (f *fakeAPI) take() (step, int) {
	f.next++
	if f.next > len(f.script) {
		return step{}, f.next
	}
	return f.script[f.next-1], f.next
}

func (f *fakeAPI) anthropic(w http.ResponseWriter, raw []byte) {
	var req struct {
		Model  string            `json:"model"`
		Stream bool              `json:"stream"`
		Tools  []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var s step
	n := 0
	if len(req.Tools) > 0 { // side requests (titles and the like) carry none
		s, n = f.take()
	}

	block := map[string]any{"type": "text", "text": ""}
	delta := map[string]any{"type": "text_delta", "text": finalAnswer}
	full := map[string]any{"type": "text", "text": finalAnswer}
	stop := "end_turn"
	if s != (step{}) {
		name, input := "Bash", map[string]any{"command": s.shell}
		if s.write != "" {
			name, input = "Write", map[string]any{"file_path": s.write, "content": "written by the fake model\n"}
		}
		id := fmt.Sprintf("toolu_%d", n)
		partial, err := json.Marshal(input)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		block = map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{}}
		delta = map[string]any{"type": "input_json_delta", "partial_json": string(partial)}
		full = map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}
		stop = "tool_use"
	}
	usage := map[string]any{"input_tokens": 1, "output_tokens": 1}
	msg := map[string]any{
		"id": fmt.Sprintf("msg_%d", len(f.bodies)), "type": "message", "role": "assistant",
		"model": req.Model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": usage,
	}
	if !req.Stream {
		msg["content"], msg["stop_reason"] = []any{full}, stop
		writeJSON(w, msg)
		return
	}
	writeEvents(w,
		map[string]any{"type": "message_start", "message": msg},
		map[string]any{"type": "content_block_start", "index": 0, "content_block": block},
		map[string]any{"type": "content_block_delta", "index": 0, "delta": delta},
		map[string]any{"type": "content_block_stop", "index": 0},
		map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": usage},
		map[string]any{"type": "message_stop"},
	)
}

func (f *fakeAPI) openai(w http.ResponseWriter, raw []byte) {
	s, n := f.take()
	item := map[string]any{
		"type": "message", "role": "assistant", "id": "m1",
		"content": []any{map[string]any{"type": "output_text", "text": finalAnswer}},
	}
	if s.shell != "" {
		cmd, err := json.Marshal(map[string]any{"cmd": s.shell})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		id := fmt.Sprintf("call_%d", n)
		// Newer models get one JavaScript "exec" tool that calls the shell;
		// older ones get exec_command as a plain function.
		if strings.Contains(string(raw), `"name":"exec"`) {
			item = map[string]any{
				"type": "custom_tool_call", "id": "ct" + id, "call_id": id, "name": "exec",
				"input": "text(await tools.exec_command(" + string(cmd) + "));",
			}
		} else {
			item = map[string]any{"type": "function_call", "id": "fc" + id, "call_id": id, "name": "exec_command", "arguments": string(cmd)}
		}
	}
	writeEvents(w,
		map[string]any{"type": "response.created", "response": map[string]any{"id": "r1"}},
		map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item},
		map[string]any{"type": "response.completed", "response": map[string]any{"id": "r1", "usage": map[string]any{
			"input_tokens": 1, "input_tokens_details": nil, "output_tokens": 1, "output_tokens_details": nil, "total_tokens": 2,
		}}},
	)
}

// The fake writes to a CLI that may already have hung up, and the test reads
// the outcome from the CLI, so write errors are dropped here.

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("content-type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		return
	}
}

func writeEvents(w http.ResponseWriter, events ...map[string]any) {
	w.Header().Set("content-type", "text/event-stream")
	for _, ev := range events {
		data, err := json.Marshal(ev)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev["type"], data)
	}
}
