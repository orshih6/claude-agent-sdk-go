package claude

import (
	"context"
	"encoding/json"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"
)

// mockCLI is a scriptable Transport standing in for the Claude Code CLI.
// Messages pushed with emit reach the SDK; everything the SDK writes is
// recorded and, by default, initialize requests are answered.
type mockCLI struct {
	t *testing.T

	mu         sync.Mutex
	written    []map[string]any
	out        chan map[string]any
	outClosed  bool
	inputEnded chan struct{}
	endedOnce  sync.Once
	closed     bool
	readErr    error

	// initResponse is the initialize response (default {}).
	initResponse map[string]any
	// onUser runs when the SDK writes a user message.
	onUser func(m *mockCLI, msg map[string]any)
	// onControlResponse runs when the SDK answers a control request.
	onControlResponse func(m *mockCLI, resp map[string]any)
	// onControlRequest answers SDK control requests other than initialize;
	// return nil to send no answer. Default: success with {}.
	onControlRequest func(m *mockCLI, req map[string]any) map[string]any
}

func newMockCLI(t *testing.T) *mockCLI {
	return &mockCLI{t: t, out: make(chan map[string]any, 1000), inputEnded: make(chan struct{})}
}

func (m *mockCLI) Connect(ctx context.Context) error { return nil }

func (m *mockCLI) Write(ctx context.Context, data string) error {
	for _, line := range strings.Split(strings.TrimRight(data, "\n"), "\n") {
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			m.t.Errorf("SDK wrote invalid JSON %q: %v", line, err)
			continue
		}
		m.mu.Lock()
		m.written = append(m.written, msg)
		m.mu.Unlock()
		switch msg["type"] {
		case "control_request":
			req, _ := msg["request"].(map[string]any)
			id := msg["request_id"]
			var resp map[string]any
			if req["subtype"] == "initialize" {
				resp = m.initResponse
				if resp == nil {
					resp = map[string]any{}
				}
			} else if m.onControlRequest != nil {
				resp = m.onControlRequest(m, req)
				if resp == nil {
					continue
				}
			} else {
				resp = map[string]any{}
			}
			if errMsg, ok := resp["__error"].(string); ok {
				m.emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": id, "error": errMsg}})
			} else {
				m.emit(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id, "response": resp}})
			}
		case "control_response":
			if m.onControlResponse != nil {
				resp, _ := msg["response"].(map[string]any)
				go m.onControlResponse(m, resp)
			}
		case "user":
			if m.onUser != nil {
				go m.onUser(m, msg)
			}
		}
	}
	return nil
}

func (m *mockCLI) emit(msg map[string]any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.outClosed {
		m.out <- msg
	}
}

// finish ends the output stream, optionally with a fatal error.
func (m *mockCLI) finish(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.outClosed {
		m.readErr = err
		m.outClosed = true
		close(m.out)
	}
}

func (m *mockCLI) ReadMessages(ctx context.Context) iter.Seq2[map[string]any, error] {
	return func(yield func(map[string]any, error) bool) {
		for {
			select {
			case msg, ok := <-m.out:
				if !ok {
					m.mu.Lock()
					err := m.readErr
					m.mu.Unlock()
					if err != nil {
						yield(nil, err)
					}
					return
				}
				if !yield(msg, nil) {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}
}

func (m *mockCLI) EndInput() error {
	m.endedOnce.Do(func() { close(m.inputEnded) })
	return nil
}

func (m *mockCLI) Close() error {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.EndInput()
	m.finish(nil)
	return nil
}

func (m *mockCLI) IsReady() bool { return true }

func (m *mockCLI) inputIsEnded() bool {
	select {
	case <-m.inputEnded:
		return true
	default:
		return false
	}
}

// writes returns a copy of what the SDK wrote.
func (m *mockCLI) writes() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]map[string]any{}, m.written...)
}

// controlRequests returns the SDK's control requests with this subtype.
func (m *mockCLI) controlRequests(subtype string) []map[string]any {
	var out []map[string]any
	for _, w := range m.writes() {
		if w["type"] == "control_request" {
			if req, _ := w["request"].(map[string]any); req["subtype"] == subtype {
				out = append(out, req)
			}
		}
	}
	return out
}

// controlResponseFor waits for the SDK's response to a CLI control request.
func (m *mockCLI) controlResponseFor(id string, timeout time.Duration) map[string]any {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, w := range m.writes() {
			if w["type"] == "control_response" {
				if resp, _ := w["response"].(map[string]any); resp["request_id"] == id {
					return resp
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	m.t.Fatalf("no control response for %s", id)
	return nil
}

func assistantMsg(text string) map[string]any {
	return map[string]any{
		"type": "assistant",
		"message": map[string]any{
			"role": "assistant", "model": "claude-test",
			"content": []any{map[string]any{"type": "text", "text": text}},
		},
		"parent_tool_use_id": nil,
		"session_id":         "s1",
	}
}

func resultMsg() map[string]any {
	return map[string]any{
		"type": "result", "subtype": "success", "duration_ms": 10.0, "duration_api_ms": 8.0,
		"is_error": false, "num_turns": 1.0, "session_id": "s1", "total_cost_usd": 0.001, "result": "done",
	}
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func collect(t *testing.T, seq iter.Seq2[Message, error]) ([]Message, error) {
	t.Helper()
	var msgs []Message
	for m, err := range seq {
		if err != nil {
			return msgs, err
		}
		msgs = append(msgs, m)
	}
	return msgs, nil
}
