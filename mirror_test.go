package claude

// Port of the Python SDK's tests/test_transcript_mirror.py: the
// --session-mirror flag, FilePathToSessionKey, the mirror batcher, and
// transcript_mirror frame handling in the session's read loop.

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var mrProjectsDir = filepath.Join(string(os.PathSeparator), "home", "user", ".claude", "projects")

// mrP joins path parts under mrProjectsDir.
func mrP(parts ...string) string {
	return filepath.Join(append([]string{mrProjectsDir}, parts...)...)
}

func mrMainPath(project, session string) string { return mrP(project, session+".jsonl") }

func mrNoopError(*SessionKey, string) {}

// mrFastBackoff makes the retry backoff instant for the test.
func mrFastBackoff(t *testing.T) {
	old := mirrorBackoff
	mirrorBackoff = []time.Duration{0, 0}
	t.Cleanup(func() { mirrorBackoff = old })
}

func mrBatcher(store SessionStore, onError func(*SessionKey, string)) *mirrorBatcher {
	return newMirrorBatcher(store, mrProjectsDir, false, slog.Default(), onError)
}

type mrAppendCall struct {
	key     SessionKey
	entries []map[string]any
}

// mrRecordingStore is an InMemorySessionStore that records each Append.
type mrRecordingStore struct {
	*InMemorySessionStore
	mu    sync.Mutex
	calls []mrAppendCall
	// appendFn, when set, replaces the in-memory append.
	appendFn func(ctx context.Context, key SessionKey, entries []map[string]any) error
}

func newMrRecordingStore() *mrRecordingStore {
	return &mrRecordingStore{InMemorySessionStore: NewInMemorySessionStore()}
}

func (s *mrRecordingStore) Append(ctx context.Context, key SessionKey, entries []map[string]any) error {
	if s.appendFn != nil {
		return s.appendFn(ctx, key, entries)
	}
	s.mu.Lock()
	s.calls = append(s.calls, mrAppendCall{key, append([]map[string]any{}, entries...)})
	s.mu.Unlock()
	return s.InMemorySessionStore.Append(ctx, key, entries)
}

func (s *mrRecordingStore) appendCalls() []mrAppendCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]mrAppendCall{}, s.calls...)
}

// mrFuncStore is a store whose Append is a function.
type mrFuncStore struct {
	*InMemorySessionStore
	appendFn func(ctx context.Context, key SessionKey, entries []map[string]any) error
}

func (s mrFuncStore) Append(ctx context.Context, key SessionKey, entries []map[string]any) error {
	return s.appendFn(ctx, key, entries)
}

func mrNewFuncStore(f func(ctx context.Context, key SessionKey, entries []map[string]any) error) mrFuncStore {
	return mrFuncStore{NewInMemorySessionStore(), f}
}

type mrErr struct {
	key *SessionKey
	msg string
}

type mrErrors struct {
	mu   sync.Mutex
	list []mrErr
}

func (e *mrErrors) onError(k *SessionKey, m string) {
	e.mu.Lock()
	e.list = append(e.list, mrErr{k, m})
	e.mu.Unlock()
}

func (e *mrErrors) get() []mrErr {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]mrErr{}, e.list...)
}

func mrNums(entries []map[string]any) []any {
	var out []any
	for _, e := range entries {
		out = append(out, e["n"])
	}
	return out
}

// ---------- FilePathToSessionKey ----------

func mrWantKey(t *testing.T, got *SessionKey, want *SessionKey) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("key = %+v, want %+v", got, want)
	}
}

func TestMirrorFilePathToSessionKeyMainTranscript(t *testing.T) {
	mrWantKey(t, FilePathToSessionKey(mrP("-home-user-repo", "abc-123.jsonl"), mrProjectsDir),
		&SessionKey{ProjectKey: "-home-user-repo", SessionID: "abc-123"})
}

func TestMirrorFilePathToSessionKeySubagentTranscript(t *testing.T) {
	mrWantKey(t, FilePathToSessionKey(mrP("-home-user-repo", "abc-123", "subagents", "agent-xyz.jsonl"), mrProjectsDir),
		&SessionKey{ProjectKey: "-home-user-repo", SessionID: "abc-123", Subpath: "subagents/agent-xyz"})
}

func TestMirrorFilePathToSessionKeyNestedSubagentSubpath(t *testing.T) {
	mrWantKey(t, FilePathToSessionKey(mrP("proj", "sess", "subagents", "nested", "agent-1.jsonl"), mrProjectsDir),
		&SessionKey{ProjectKey: "proj", SessionID: "sess", Subpath: "subagents/nested/agent-1"})
}

func TestMirrorFilePathToSessionKeyOutsideProjectsDir(t *testing.T) {
	elsewhere := filepath.Join(string(os.PathSeparator), "elsewhere", "proj", "sess.jsonl")
	mrWantKey(t, FilePathToSessionKey(elsewhere, mrProjectsDir), nil)
}

func TestMirrorFilePathToSessionKeyTooFewParts(t *testing.T) {
	mrWantKey(t, FilePathToSessionKey(mrP("proj-only.jsonl"), mrProjectsDir), nil)
}

func TestMirrorFilePathToSessionKeyThreeParts(t *testing.T) {
	// <project_key>/<session_id>/<file>.jsonl is neither main nor subagent.
	mrWantKey(t, FilePathToSessionKey(mrP("proj", "sess", "weird.jsonl"), mrProjectsDir), nil)
}

func TestMirrorFilePathToSessionKeyMainWithoutJSONLSuffix(t *testing.T) {
	mrWantKey(t, FilePathToSessionKey(mrP("proj", "sess.txt"), mrProjectsDir), nil)
}

func TestMirrorFilePathToSessionKeyDifferentDrives(t *testing.T) {
	// Python patches os.path.relpath to raise (as on Windows across drives);
	// Go has no such seam, so the same inputs must just map to nil.
	mrWantKey(t, FilePathToSessionKey(`D:\cfg\p\s.jsonl`, `C:\home`), nil)
}

func TestMirrorFilePathToSessionKeyTrailingSeparator(t *testing.T) {
	withSlash := mrProjectsDir + string(os.PathSeparator)
	mrWantKey(t, FilePathToSessionKey(mrP("-home-user-repo", "abc-123.jsonl"), withSlash),
		&SessionKey{ProjectKey: "-home-user-repo", SessionID: "abc-123"})
	mrWantKey(t, FilePathToSessionKey(mrP("-home-user-repo", "abc-123", "subagents", "agent-xyz.jsonl"), withSlash),
		&SessionKey{ProjectKey: "-home-user-repo", SessionID: "abc-123", Subpath: "subagents/agent-xyz"})
}

// ---------- projectsDir env override ----------

func TestMirrorProjectsDirEnvOverrideTakesPrecedence(t *testing.T) {
	tmp := t.TempDir()
	custom := filepath.Join(tmp, "custom")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(tmp, "ambient"))
	if got := projectsDir(map[string]string{"CLAUDE_CONFIG_DIR": custom}); got != filepath.Join(custom, "projects") {
		t.Fatalf("got %q", got)
	}
}

func TestMirrorProjectsDirFallsBackToEnvironment(t *testing.T) {
	ambient := filepath.Join(t.TempDir(), "ambient")
	t.Setenv("CLAUDE_CONFIG_DIR", ambient)
	if got := projectsDir(map[string]string{}); got != filepath.Join(ambient, "projects") {
		t.Fatalf("got %q", got)
	}
	if got := projectsDir(nil); got != filepath.Join(ambient, "projects") {
		t.Fatalf("got %q", got)
	}
}

func TestMirrorProjectsDirEmptyOverrideIgnored(t *testing.T) {
	ambient := filepath.Join(t.TempDir(), "ambient")
	t.Setenv("CLAUDE_CONFIG_DIR", ambient)
	if got := projectsDir(map[string]string{"CLAUDE_CONFIG_DIR": ""}); got != filepath.Join(ambient, "projects") {
		t.Fatalf("got %q", got)
	}
}

// ---------- mirrorBatcher ----------

func TestMirrorBatcherEnqueueThenFlushCallsAppend(t *testing.T) {
	store := newMrRecordingStore()
	b := mrBatcher(store, mrNoopError)
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "user", "n": 1}})
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "assistant", "n": 2}})
	if len(store.appendCalls()) != 0 {
		t.Fatal("flushed before flush()")
	}
	b.flush()
	calls := store.appendCalls()
	if len(calls) != 1 { // coalesced into one append
		t.Fatalf("calls = %v", calls)
	}
	if calls[0].key != (SessionKey{ProjectKey: "proj", SessionID: "sess"}) {
		t.Fatalf("key = %+v", calls[0].key)
	}
	want := []map[string]any{{"type": "user", "n": 1}, {"type": "assistant", "n": 2}}
	if !reflect.DeepEqual(calls[0].entries, want) {
		t.Fatalf("entries = %v", calls[0].entries)
	}
}

func TestMirrorBatcherEmptyEntriesSkipsAppend(t *testing.T) {
	store := newMrRecordingStore()
	b := mrBatcher(store, mrNoopError)
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{})
	b.flush()
	if calls := store.appendCalls(); len(calls) != 0 {
		t.Fatalf("calls = %v", calls)
	}
}

func TestMirrorBatcherCoalescesPerFilePathPreservingOrder(t *testing.T) {
	store := newMrRecordingStore()
	b := mrBatcher(store, mrNoopError)
	b.enqueue(mrMainPath("p", "a"), []map[string]any{{"type": "x", "n": 1}})
	b.enqueue(mrMainPath("p", "b"), []map[string]any{{"type": "x", "n": 2}})
	b.enqueue(mrMainPath("p", "a"), []map[string]any{{"type": "x", "n": 3}})
	b.flush()
	calls := store.appendCalls()
	if len(calls) != 2 {
		t.Fatalf("calls = %v", calls)
	}
	if calls[0].key.SessionID != "a" || !reflect.DeepEqual(mrNums(calls[0].entries), []any{1, 3}) {
		t.Fatalf("first = %+v", calls[0])
	}
	if calls[1].key.SessionID != "b" || !reflect.DeepEqual(mrNums(calls[1].entries), []any{2}) {
		t.Fatalf("second = %+v", calls[1])
	}
}

func TestMirrorBatcherEagerFlushOnEntryCountThreshold(t *testing.T) {
	store := newMrRecordingStore()
	b := mrBatcher(store, mrNoopError)
	b.maxEntries = 5
	entries := make([]map[string]any, 6) // > 5
	for i := range entries {
		entries[i] = map[string]any{"type": "x"}
	}
	b.enqueue(mrMainPath("proj", "sess"), entries)
	// The eager flush runs in the background.
	waitFor(t, "eager flush", time.Second, func() bool { return len(store.appendCalls()) == 1 })
	if n := len(store.appendCalls()[0].entries); n != 6 {
		t.Fatalf("entries = %d", n)
	}
}

func TestMirrorBatcherEagerFlushOnByteThreshold(t *testing.T) {
	store := newMrRecordingStore()
	b := mrBatcher(store, mrNoopError)
	b.maxBytes = 100
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "x", "blob": strings.Repeat("a", 200)}})
	waitFor(t, "eager flush", time.Second, func() bool { return len(store.appendCalls()) == 1 })
}

func TestMirrorBatcherDefaultThresholds(t *testing.T) {
	if mirrorMaxPendingEntries != 500 || mirrorMaxPendingBytes != 1<<20 {
		t.Fatalf("thresholds = %d, %d", mirrorMaxPendingEntries, mirrorMaxPendingBytes)
	}
}

func TestMirrorBatcherAppendErrorCallsOnErrorAndDoesNotRaise(t *testing.T) {
	mrFastBackoff(t)
	var errs mrErrors
	store := mrNewFuncStore(func(context.Context, SessionKey, []map[string]any) error { return errors.New("boom") })
	b := mrBatcher(store, errs.onError)
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "x"}})
	b.flush() // must not panic
	got := errs.get()
	if len(got) != 1 {
		t.Fatalf("errors = %v", got)
	}
	if got[0].key == nil || *got[0].key != (SessionKey{ProjectKey: "proj", SessionID: "sess"}) {
		t.Fatalf("key = %+v", got[0].key)
	}
	if !strings.Contains(got[0].msg, "boom") {
		t.Fatalf("msg = %q", got[0].msg)
	}
}

func TestMirrorBatcherAppendTimeoutCallsOnError(t *testing.T) {
	// Timeout: onError fires once and Append is NOT retried, with no backoff.
	old := mirrorBackoff
	mirrorBackoff = []time.Duration{10 * time.Second, 10 * time.Second}
	t.Cleanup(func() { mirrorBackoff = old })
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	var calls atomic.Int32
	store := mrNewFuncStore(func(context.Context, SessionKey, []map[string]any) error {
		calls.Add(1)
		<-block // never resolves on its own
		return nil
	})
	var errs mrErrors
	b := mrBatcher(store, errs.onError)
	b.sendTimeout = 50 * time.Millisecond
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "x"}})
	start := time.Now()
	b.flush()
	if calls.Load() != 1 {
		t.Fatalf("calls = %d (retried on timeout)", calls.Load())
	}
	if len(errs.get()) != 1 {
		t.Fatalf("errors = %v", errs.get())
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("backoff sleep ran after a timeout")
	}
}

func TestMirrorBatcherAppendTimeoutNoConcurrentRetry(t *testing.T) {
	var inFlight, maxInFlight, calls atomic.Int32
	store := mrNewFuncStore(func(context.Context, SessionKey, []map[string]any) error {
		calls.Add(1)
		n := inFlight.Add(1)
		for {
			m := maxInFlight.Load()
			if n <= m || maxInFlight.CompareAndSwap(m, n) {
				break
			}
		}
		defer inFlight.Add(-1)
		time.Sleep(100 * time.Millisecond) // ignores the context, like non-cancellable I/O
		return nil
	})
	var errs mrErrors
	b := mrBatcher(store, errs.onError)
	b.sendTimeout = 20 * time.Millisecond
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "x"}})
	b.flush()
	if calls.Load() != 1 || maxInFlight.Load() != 1 || len(errs.get()) != 1 {
		t.Fatalf("calls=%d maxInFlight=%d errors=%v", calls.Load(), maxInFlight.Load(), errs.get())
	}
}

func TestMirrorBatcherAppendRetriesThenSucceeds(t *testing.T) {
	// The default backoff schedule (Python asserts the sleeps are 0.2, 0.8).
	if !reflect.DeepEqual(mirrorBackoff, []time.Duration{200 * time.Millisecond, 800 * time.Millisecond}) {
		t.Fatalf("mirrorBackoff = %v", mirrorBackoff)
	}
	mrFastBackoff(t)
	var attempts atomic.Int32
	store := newMrRecordingStore()
	store.appendFn = func(ctx context.Context, key SessionKey, entries []map[string]any) error {
		if attempts.Add(1) < 3 {
			return errors.New("transient")
		}
		return store.InMemorySessionStore.Append(ctx, key, entries)
	}
	var errs mrErrors
	b := mrBatcher(store, errs.onError)
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "x"}})
	b.flush()
	if attempts.Load() != 3 {
		t.Fatalf("attempts = %d", attempts.Load())
	}
	if len(errs.get()) != 0 {
		t.Fatalf("errors = %v", errs.get())
	}
	got, _ := store.Load(context.Background(), SessionKey{ProjectKey: "proj", SessionID: "sess"})
	if !reflect.DeepEqual(got, []map[string]any{{"type": "x"}}) {
		t.Fatalf("stored = %v", got)
	}
}

func TestMirrorBatcherAppendRetriesExhaustedReportsErrorOnce(t *testing.T) {
	mrFastBackoff(t)
	var attempts atomic.Int32
	store := mrNewFuncStore(func(context.Context, SessionKey, []map[string]any) error {
		attempts.Add(1)
		return errors.New("boom")
	})
	var errs mrErrors
	b := mrBatcher(store, errs.onError)
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "x"}})
	b.flush()
	if attempts.Load() != 3 {
		t.Fatalf("attempts = %d", attempts.Load())
	}
	got := errs.get()
	if len(got) != 1 || !strings.Contains(got[0].msg, "boom") {
		t.Fatalf("errors = %v", got)
	}
}

func TestMirrorBatcherCloseFlushesPending(t *testing.T) {
	store := newMrRecordingStore()
	b := mrBatcher(store, mrNoopError)
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "x"}})
	b.close()
	if len(store.appendCalls()) != 1 {
		t.Fatalf("calls = %v", store.appendCalls())
	}
}

func TestMirrorBatcherUnmappedFilePathDroppedSilently(t *testing.T) {
	store := newMrRecordingStore()
	var errs mrErrors
	b := mrBatcher(store, errs.onError)
	b.enqueue("/elsewhere/x.jsonl", []map[string]any{{"type": "x"}})
	b.flush()
	if len(store.appendCalls()) != 0 || len(errs.get()) != 0 {
		t.Fatalf("calls=%v errors=%v", store.appendCalls(), errs.get())
	}
}

func TestMirrorBatcherTwoEagerFlushesDoNotInterleaveOrDuplicate(t *testing.T) {
	gate := make(chan struct{})
	entered := make(chan struct{}, 10)
	var mu sync.Mutex
	var appended []any
	store := mrNewFuncStore(func(_ context.Context, _ SessionKey, entries []map[string]any) error {
		entered <- struct{}{}
		<-gate
		mu.Lock()
		appended = append(appended, mrNums(entries)...)
		mu.Unlock()
		return nil
	})
	b := mrBatcher(store, mrNoopError)
	b.maxEntries = 0 // every enqueue triggers an eager flush
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "x", "n": 1}})
	<-entered // the first drain is mid-append
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "x", "n": 2}})
	close(gate)
	b.wg.Wait()
	if !reflect.DeepEqual(appended, []any{1, 2}) { // no dup, no interleave
		t.Fatalf("appended = %v", appended)
	}
}

func TestMirrorBatcherFlushAwaitsInFlightEagerFlush(t *testing.T) {
	gate := make(chan struct{})
	entered := make(chan struct{}, 10)
	var mu sync.Mutex
	var order []any
	store := mrNewFuncStore(func(_ context.Context, _ SessionKey, entries []map[string]any) error {
		entered <- struct{}{}
		<-gate
		mu.Lock()
		order = append(order, mrNums(entries)...)
		mu.Unlock()
		return nil
	})
	b := mrBatcher(store, mrNoopError)
	b.maxEntries = 1
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "x", "n": 1}, {"type": "x", "n": 2}})
	<-entered // the eager flush is blocked on the gate
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "x", "n": 3}})
	done := make(chan struct{})
	go func() { b.flush(); close(done) }()
	time.Sleep(10 * time.Millisecond)
	close(gate)
	<-done
	if !reflect.DeepEqual(order, []any{1, 2, 3}) {
		t.Fatalf("order = %v", order)
	}
}

// ---------- flush mode (build_mirror_batcher) ----------

func TestMirrorFlushModeSetsThresholds(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       string
		wantEntrys int
		wantBytes  int
	}{
		{"default", "", mirrorMaxPendingEntries, mirrorMaxPendingBytes},
		{"batched", SessionStoreFlushBatched, mirrorMaxPendingEntries, mirrorMaxPendingBytes},
		{"eager", SessionStoreFlushEager, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := &Options{SessionStore: NewInMemorySessionStore(), SessionStoreFlush: tc.mode,
				Env: map[string]string{"CLAUDE_CONFIG_DIR": filepath.Dir(mrProjectsDir)}}
			s := newSessionFor(newMockCLI(t), o, nil)
			if s.batcher == nil {
				t.Fatal("no batcher")
			}
			if s.batcher.maxEntries != tc.wantEntrys || s.batcher.maxBytes != tc.wantBytes {
				t.Fatalf("thresholds = %d, %d", s.batcher.maxEntries, s.batcher.maxBytes)
			}
			if s.batcher.projectsDir != mrProjectsDir {
				t.Fatalf("projectsDir = %q", s.batcher.projectsDir)
			}
		})
	}
}

func TestMirrorEagerModeFlushesPerFrame(t *testing.T) {
	store := newMrRecordingStore()
	o := &Options{SessionStore: store, SessionStoreFlush: SessionStoreFlushEager,
		Env: map[string]string{"CLAUDE_CONFIG_DIR": filepath.Dir(mrProjectsDir)}}
	b := newSessionFor(newMockCLI(t), o, nil).batcher
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "user", "n": 1}})
	waitFor(t, "first append", time.Second, func() bool { return len(store.appendCalls()) == 1 })
	b.enqueue(mrMainPath("proj", "sess"), []map[string]any{{"type": "assistant", "n": 2}})
	waitFor(t, "second append", time.Second, func() bool { return len(store.appendCalls()) == 2 })
	var ns []any
	for _, c := range store.appendCalls() {
		ns = append(ns, mrNums(c.entries)...)
	}
	if !reflect.DeepEqual(ns, []any{1, 2}) {
		t.Fatalf("ns = %v", ns)
	}
}

func TestMirrorOptionsDefaultIsBatched(t *testing.T) {
	if SessionStoreFlushBatched != "batched" {
		t.Fatalf("SessionStoreFlushBatched = %q", SessionStoreFlushBatched)
	}
	// The zero value means batched: only "eager" changes the thresholds.
	if (&Options{}).SessionStoreFlush == SessionStoreFlushEager {
		t.Fatal("default is eager")
	}
}

// ---------- --session-mirror flag ----------

func TestMirrorFlagPresentWhenSessionStoreSet(t *testing.T) {
	cmd, err := NewSubprocessTransport(&Options{CLIPath: "/usr/bin/claude", SessionStore: NewInMemorySessionStore()}).buildCommand("linux")
	if err != nil {
		t.Fatal(err)
	}
	if !hasArg(cmd, "--session-mirror") {
		t.Fatalf("cmd = %q", cmd)
	}
}

func TestMirrorFlagAbsentWhenSessionStoreUnset(t *testing.T) {
	cmd, err := NewSubprocessTransport(&Options{CLIPath: "/usr/bin/claude"}).buildCommand("linux")
	if err != nil {
		t.Fatal(err)
	}
	if hasArg(cmd, "--session-mirror") {
		t.Fatalf("cmd = %q", cmd)
	}
}

// ---------- read-loop integration ----------

func mrFrame(path string, entries ...map[string]any) map[string]any {
	raw := make([]any, len(entries))
	for i, e := range entries {
		raw[i] = e
	}
	return map[string]any{"type": "transcript_mirror", "filePath": path, "entries": raw}
}

// mrRun runs Query against a mock CLI that answers the prompt by calling
// script, then ends the stream. onMsg sees each message as it is yielded.
func mrRun(t *testing.T, store SessionStore, flush string, script func(m *mockCLI), onMsg func(Message)) []Message {
	t.Helper()
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, _ map[string]any) {
		script(m)
		m.finish(nil)
	}
	o := &Options{Transport: m, SessionStore: store, SessionStoreFlush: flush,
		Env: map[string]string{"CLAUDE_CONFIG_DIR": filepath.Dir(mrProjectsDir)}}
	var msgs []Message
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for msg, err := range Query(ctx, "Hello", o) {
		if err != nil {
			t.Fatal(err)
		}
		if onMsg != nil {
			onMsg(msg)
		}
		msgs = append(msgs, msg)
	}
	return msgs
}

func TestMirrorFramesNotYieldedAndStoreAppended(t *testing.T) {
	store := newMrRecordingStore()
	frame := mrFrame(mrMainPath("myproj", "mysess"), map[string]any{"type": "user", "uuid": "u1"})
	msgs := mrRun(t, store, "", func(m *mockCLI) {
		m.emit(frame)
		m.emit(assistantMsg("Hi"))
		m.emit(frame)
		m.emit(resultMsg())
	}, nil)
	if len(msgs) != 2 {
		t.Fatalf("msgs = %v", msgs)
	}
	if _, ok := msgs[0].(*AssistantMessage); !ok {
		t.Fatalf("msgs[0] = %T", msgs[0])
	}
	if _, ok := msgs[1].(*ResultMessage); !ok {
		t.Fatalf("msgs[1] = %T", msgs[1])
	}
	calls := store.appendCalls()
	if len(calls) != 1 {
		t.Fatalf("calls = %v", calls)
	}
	if calls[0].key != (SessionKey{ProjectKey: "myproj", SessionID: "mysess"}) {
		t.Fatalf("key = %+v", calls[0].key)
	}
	want := []map[string]any{{"type": "user", "uuid": "u1"}, {"type": "user", "uuid": "u1"}}
	if !reflect.DeepEqual(calls[0].entries, want) {
		t.Fatalf("entries = %v", calls[0].entries)
	}
}

func TestMirrorFlushHappensBeforeResultYields(t *testing.T) {
	store := newMrRecordingStore()
	appendedBeforeResult := -1
	mrRun(t, store, "", func(m *mockCLI) {
		m.emit(mrFrame(mrMainPath("proj", "sess"), map[string]any{"type": "user", "uuid": "u1"}))
		m.emit(resultMsg())
	}, func(msg Message) {
		if _, ok := msg.(*ResultMessage); ok {
			appendedBeforeResult = len(store.appendCalls())
		}
	})
	if appendedBeforeResult != 1 {
		t.Fatalf("appends before result = %d", appendedBeforeResult)
	}
}

func TestMirrorLateFramesAfterResultStillFlushed(t *testing.T) {
	store := newMrRecordingStore()
	msgs := mrRun(t, store, "", func(m *mockCLI) {
		m.emit(resultMsg())
		m.emit(mrFrame(mrMainPath("late", "sess"), map[string]any{"type": "user", "uuid": "late-u1"}))
	}, nil)
	sawResult := false
	for _, m := range msgs {
		if _, ok := m.(*ResultMessage); ok {
			sawResult = true
		}
	}
	if !sawResult {
		t.Fatal("no result")
	}
	calls := store.appendCalls()
	if len(calls) != 1 {
		t.Fatalf("calls = %v", calls)
	}
	if calls[0].key != (SessionKey{ProjectKey: "late", SessionID: "sess"}) ||
		!reflect.DeepEqual(calls[0].entries, []map[string]any{{"type": "user", "uuid": "late-u1"}}) {
		t.Fatalf("call = %+v", calls[0])
	}
}

func TestMirrorEagerFlushModeAppendsPerFrameBeforeResult(t *testing.T) {
	store := newMrRecordingStore()
	appendsAtAssistant := -1
	mrRun(t, store, SessionStoreFlushEager, func(m *mockCLI) {
		// Give each eager background drain time to finish before the next
		// frame (Python inserts event-loop yields between frames).
		m.emit(mrFrame(mrMainPath("p", "s"), map[string]any{"type": "user", "uuid": "u1"}))
		waitFor(t, "first eager append", 2*time.Second, func() bool { return len(store.appendCalls()) >= 1 })
		m.emit(mrFrame(mrMainPath("p", "s"), map[string]any{"type": "assistant", "uuid": "a1"}))
		waitFor(t, "second eager append", 2*time.Second, func() bool { return len(store.appendCalls()) >= 2 })
		m.emit(assistantMsg("Hi"))
		m.emit(resultMsg())
	}, func(msg Message) {
		if _, ok := msg.(*AssistantMessage); ok {
			appendsAtAssistant = len(store.appendCalls())
		}
	})
	if appendsAtAssistant != 2 {
		t.Fatalf("appends at assistant = %d", appendsAtAssistant)
	}
	calls := store.appendCalls()
	if len(calls) != 2 ||
		!reflect.DeepEqual(calls[0].entries, []map[string]any{{"type": "user", "uuid": "u1"}}) ||
		!reflect.DeepEqual(calls[1].entries, []map[string]any{{"type": "assistant", "uuid": "a1"}}) {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestMirrorFramesDroppedWhenNoSessionStore(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, _ map[string]any) {
		m.emit(mrFrame(mrMainPath("proj", "sess"), map[string]any{"type": "user"}))
		m.emit(assistantMsg("Hi"))
		m.emit(resultMsg())
		m.finish(nil)
	}
	msgs, err := collect(t, Query(context.Background(), "Hello", &Options{Transport: m}))
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("msgs = %v", msgs)
	}
	if _, ok := msgs[0].(*AssistantMessage); !ok {
		t.Fatalf("msgs[0] = %T", msgs[0])
	}
	if _, ok := msgs[1].(*ResultMessage); !ok {
		t.Fatalf("msgs[1] = %T", msgs[1])
	}
}

func TestMirrorStoreAppendFailureYieldsMirrorErrorMessage(t *testing.T) {
	mrFastBackoff(t)
	store := mrNewFuncStore(func(context.Context, SessionKey, []map[string]any) error { return errors.New("disk full") })
	msgs := mrRun(t, store, "", func(m *mockCLI) {
		m.emit(mrFrame(mrMainPath("proj", "sess"), map[string]any{"type": "user"}))
		m.emit(resultMsg())
	}, nil)
	var mirrorErrs []*MirrorErrorMessage
	sawResult := false
	for _, m := range msgs {
		switch v := m.(type) {
		case *MirrorErrorMessage:
			mirrorErrs = append(mirrorErrs, v)
		case *ResultMessage:
			sawResult = true
		}
	}
	if len(mirrorErrs) != 1 {
		t.Fatalf("mirror errors = %v (msgs %v)", mirrorErrs, msgs)
	}
	me := mirrorErrs[0]
	if me.Subtype != "mirror_error" || !strings.Contains(me.Error, "disk full") {
		t.Fatalf("mirror error = %+v", me)
	}
	if me.Key == nil || *me.Key != (SessionKey{ProjectKey: "proj", SessionID: "sess"}) {
		t.Fatalf("key = %+v", me.Key)
	}
	// Non-fatal: the result is still yielded.
	if !sawResult {
		t.Fatal("no result")
	}
}

func TestMirrorReportMirrorErrorInjectsSystemMessage(t *testing.T) {
	s := newSession(newMockCLI(t), sessionConfig{})
	s.reportMirrorError(&SessionKey{ProjectKey: "p", SessionID: "s"}, "boom")
	var it streamItem
	select {
	case it = <-s.msgs:
	default:
		t.Fatal("no message queued")
	}
	msg := it.msg
	if msg["type"] != "system" || msg["subtype"] != "mirror_error" || msg["error"] != "boom" {
		t.Fatalf("msg = %v", msg)
	}
	if !reflect.DeepEqual(msg["key"], map[string]any{"project_key": "p", "session_id": "s"}) {
		t.Fatalf("key = %v", msg["key"])
	}
	if msg["session_id"] != "s" {
		t.Fatalf("session_id = %v", msg["session_id"])
	}
}
