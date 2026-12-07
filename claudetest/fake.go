package claudetest

import (
	"context"
	"encoding/json"
	"iter"
	"strings"
	"sync"

	claude "github.com/orshih6/claude-agent-sdk-go"
)

// FakeCLI is a claude.Transport that stands in for the Claude Code CLI in
// tests of code built on the SDK. It answers the initialize handshake (and
// any other control request with an empty success), records every prompt,
// and replies to each prompt with the messages OnPrompt returns. Set it as
// Options.Transport.
//
//	fake := claudetest.NewFakeCLI(func(prompt string) []map[string]any {
//		return []map[string]any{claudetest.Result("4")}
//	})
//	res, err := claude.Run(ctx, "2+2?", &claude.Options{Transport: fake})
type FakeCLI struct {
	// OnPrompt returns the messages to send after a prompt arrives.
	OnPrompt func(prompt string) []map[string]any
	// ExitError, when set, ends the stream with this error once input is
	// closed (e.g. claudetest.Exit(1) after an ErrorResult).
	ExitError error
	// InitResponse is the initialize response. Default: what a current CLI
	// says about itself ({"hook_on_failure_supported": true}).
	InitResponse map[string]any
	// HoldOpen keeps the fake "running" after its input ends, until Close:
	// a CLI that hangs, for testing timeouts and cancellation.
	HoldOpen bool

	mu       sync.Mutex
	prompts  []string
	messages []map[string]any
	initReq  map[string]any
	out      chan map[string]any
	closed   bool
	closedCh chan struct{}
	ended    chan struct{}
	endOnce  sync.Once
}

// NewFakeCLI returns a FakeCLI that answers each prompt with onPrompt.
func NewFakeCLI(onPrompt func(prompt string) []map[string]any) *FakeCLI {
	return &FakeCLI{OnPrompt: onPrompt, out: make(chan map[string]any, 1024), ended: make(chan struct{}), closedCh: make(chan struct{})}
}

func (f *FakeCLI) Connect(ctx context.Context) error { return nil }
func (f *FakeCLI) IsReady() bool                     { return true }

func (f *FakeCLI) send(m map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.out <- m
	}
}

func (f *FakeCLI) Write(ctx context.Context, data string) error {
	for _, line := range strings.Split(strings.TrimRight(data, "\n"), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			return err
		}
		f.mu.Lock()
		f.messages = append(f.messages, m)
		f.mu.Unlock()
		switch m["type"] {
		case "control_request":
			req, _ := m["request"].(map[string]any)
			resp := map[string]any{}
			if req["subtype"] == "initialize" {
				f.mu.Lock()
				f.initReq = req
				f.mu.Unlock()
				resp = map[string]any{"hook_on_failure_supported": true}
				if f.InitResponse != nil {
					resp = f.InitResponse
				}
			}
			f.send(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": m["request_id"], "response": resp}})
		case "user":
			msg, _ := m["message"].(map[string]any)
			text := ""
			switch c := msg["content"].(type) {
			case string:
				text = c
			default:
				b, _ := json.Marshal(c)
				text = string(b)
			}
			f.mu.Lock()
			f.prompts = append(f.prompts, text)
			f.mu.Unlock()
			if f.OnPrompt != nil {
				for _, r := range f.OnPrompt(text) {
					f.send(r)
				}
			}
		}
	}
	return nil
}

func (f *FakeCLI) ReadMessages(ctx context.Context) iter.Seq2[map[string]any, error] {
	return func(yield func(map[string]any, error) bool) {
		for {
			select {
			case m := <-f.out:
				if !yield(m, nil) {
					return
				}
			case <-f.closedCh:
				return
			case <-f.endedUnlessHeld():
				// Drain what was sent before input ended, then exit.
				for {
					select {
					case m := <-f.out:
						if !yield(m, nil) {
							return
						}
					default:
						if f.ExitError != nil {
							yield(nil, f.ExitError)
						}
						return
					}
				}
			case <-ctx.Done():
				return
			}
		}
	}
}

func (f *FakeCLI) endedUnlessHeld() <-chan struct{} {
	if f.HoldOpen {
		return nil // never fires; only Close ends the stream
	}
	return f.ended
}

func (f *FakeCLI) EndInput() error {
	f.endOnce.Do(func() { close(f.ended) })
	return nil
}

func (f *FakeCLI) Close() error {
	f.EndInput()
	f.mu.Lock()
	if !f.closed {
		f.closed = true
		close(f.closedCh)
	}
	f.mu.Unlock()
	return nil
}

// Prompts returns the text of every prompt received.
func (f *FakeCLI) Prompts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.prompts...)
}

// Messages returns every message the SDK wrote.
func (f *FakeCLI) Messages() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any{}, f.messages...)
}

// InitializeRequest returns the initialize request the SDK sent.
func (f *FakeCLI) InitializeRequest() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.initReq
}

// Assistant is an assistant message with one text block.
func Assistant(text string) map[string]any {
	return map[string]any{"type": "assistant", "session_id": "fake-session",
		"message": map[string]any{"role": "assistant", "model": "fake-model", "content": []any{map[string]any{"type": "text", "text": text}}}}
}

// Result is a successful result with this text.
func Result(text string) map[string]any {
	return map[string]any{"type": "result", "subtype": "success", "is_error": false, "duration_ms": 1, "duration_api_ms": 1,
		"num_turns": 1, "session_id": "fake-session", "result": text, "total_cost_usd": 0.0}
}

// StructuredResult is a successful result carrying structured output.
func StructuredResult(v any) map[string]any {
	r := Result("")
	b, _ := json.Marshal(v)
	var x any
	_ = json.Unmarshal(b, &x)
	r["structured_output"] = x
	return r
}

// ErrorResult is a result with is_error set and this text (e.g. "Claude AI
// usage limit reached"). Pair it with ExitError: Exit(1), as the real CLI
// exits non-zero after one.
func ErrorResult(text string) map[string]any {
	r := Result(text)
	r["is_error"] = true
	return r
}

// Exit is the error the subprocess transport reports for a CLI that exited
// with this code.
func Exit(code int) error {
	return &claude.ProcessError{Message: "Command failed", ExitCode: &code, Stderr: "Check stderr output for details"}
}
