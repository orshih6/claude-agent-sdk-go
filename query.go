package claude

import (
	"context"
	"iter"
	"path/filepath"
)

// UserPrompt builds a streamed user message for QueryStream or
// Client.QueryMessage. Add keys such as "uuid" or "parent_tool_use_id" to
// the map as needed.
func UserPrompt(text string) map[string]any {
	return map[string]any{
		"type":               "user",
		"message":            map[string]any{"role": "user", "content": text},
		"parent_tool_use_id": nil,
		"session_id":         "",
	}
}

// Query sends one prompt to Claude Code and yields every message of the run,
// ending after the run's last message. Breaking out of the loop stops the
// run and the CLI.
//
//	for msg, err := range claude.Query(ctx, "What is 2+2?", nil) {
//		if err != nil { return err }
//		if r, ok := msg.(*claude.ResultMessage); ok { fmt.Println(r.Result) }
//	}
//
// Query is for one-shot and automated use. For a conversation, follow-ups,
// interrupts or model changes, use a Client.
func Query(ctx context.Context, prompt string, opts *Options) iter.Seq2[Message, error] {
	return func(yield func(Message, error) bool) {
		run(ctx, opts, func(ctx context.Context, s *session, t Transport, o *Options) error {
			msg := stampUserMessage(UserPrompt(prompt), o.VerbatimPrompts)
			if err := s.writeJSON(ctx, msg); err != nil {
				return err
			}
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				_ = s.waitForResultAndEndInput(ctx)
			}()
			return nil
		}, yield)
	}
}

// QueryStream is Query with the prompts coming from a channel: each value is
// a user message (see UserPrompt) written as it arrives. Close the channel
// after the last prompt; stdin is closed once that prompt's run is over.
func QueryStream(ctx context.Context, prompts <-chan map[string]any, opts *Options) iter.Seq2[Message, error] {
	return func(yield func(Message, error) bool) {
		run(ctx, opts, func(ctx context.Context, s *session, t Transport, o *Options) error {
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.streamInput(ctx, prompts)
			}()
			return nil
		}, yield)
	}
}

// run is the common body of Query and QueryStream.
func run(ctx context.Context, opts *Options, sendPrompt func(context.Context, *session, Transport, *Options) error, yield func(Message, error) bool) {
	o, mat, err := prepareOptions(ctx, opts)
	if err != nil {
		yield(nil, err)
		return
	}
	defer mat.cleanup() // after s.close below: the CLI must be gone first
	t := o.Transport
	if t == nil {
		t = NewSubprocessTransport(o)
	}
	if err := t.Connect(ctx); err != nil {
		yield(nil, err)
		return
	}
	s := newSessionFor(t, o, mat)
	defer s.close()
	s.start()
	if _, err := s.initialize(ctx); err != nil {
		yield(nil, err)
		return
	}
	if err := sendPrompt(ctx, s, t, o); err != nil {
		yield(nil, err)
		return
	}
	for {
		raw, err, ok := s.next(ctx)
		if !ok {
			return
		}
		if err != nil {
			yield(nil, err)
			return
		}
		msg, perr := ParseMessage(raw)
		if perr != nil {
			yield(nil, perr)
			return
		}
		if msg == nil {
			continue
		}
		if !yield(msg, nil) {
			return
		}
	}
}

// prepareOptions validates options, routes CanUseTool, and loads a
// store-backed resume into a temporary config directory.
func prepareOptions(ctx context.Context, opts *Options) (*Options, *materializedResume, error) {
	o := opts.clone()
	if err := validateSessionStoreOptions(o); err != nil {
		return nil, nil, err
	}
	o, err := configureCanUseTool(o)
	if err != nil {
		return nil, nil, err
	}
	var mat *materializedResume
	if o.Transport == nil {
		if mat, err = materializeResume(ctx, o); err != nil {
			return nil, nil, err
		}
		if mat != nil {
			o = applyMaterialized(o, mat)
		}
	}
	return o, mat, nil
}

// newSessionFor makes the control session, with session-store mirroring
// when configured.
func newSessionFor(t Transport, o *Options, mat *materializedResume) *session {
	s := newSession(t, configFromOptions(o))
	if o.SessionStore != nil {
		dir := projectsDir(o.Env)
		if mat != nil {
			dir = filepath.Join(mat.configDir, "projects")
		}
		s.setMirror(o.SessionStore, dir, o.SessionStoreFlush == SessionStoreFlushEager)
	}
	return s
}
