package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The test binary doubles as a fake Claude Code CLI: when
// FAKE_CLAUDE_SCENARIO is set it plays that scenario on stdin/stdout instead
// of running tests (the os/exec TestHelperProcess pattern).
func TestMain(m *testing.M) {
	if sc := os.Getenv("FAKE_CLAUDE_SCENARIO"); sc != "" {
		os.Exit(fakeCLI(sc))
	}
	os.Exit(m.Run())
}

func out(v any) {
	b, _ := json.Marshal(v)
	os.Stdout.Write(append(b, '\n'))
}

func initMsg() map[string]any {
	return map[string]any{"type": "system", "subtype": "init", "claude_code_version": "2.1.999", "session_id": "fake", "model": "fake-model"}
}

func fakeResult(text string) map[string]any {
	return map[string]any{"type": "result", "subtype": "success", "duration_ms": 1, "duration_api_ms": 1, "is_error": false, "num_turns": 1, "session_id": "fake", "result": text}
}

func fakeAssistant(text string) map[string]any {
	return map[string]any{"type": "assistant", "message": map[string]any{"model": "fake-model", "content": []any{map[string]any{"type": "text", "text": text}}}, "session_id": "fake"}
}

func controlSuccess(id any, resp map[string]any) map[string]any {
	return map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id, "response": resp}}
}

// fakeCLI plays a scenario. It returns the exit code.
func fakeCLI(scenario string) int {
	if rec := os.Getenv("FAKE_CLAUDE_RECORD"); rec != "" {
		b, _ := json.Marshal(map[string]any{"args": os.Args[1:], "env": os.Environ(), "cwd": mustGetwd()})
		os.WriteFile(rec, b, 0o644)
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 64<<20)
	readMsg := func() (map[string]any, bool) {
		for in.Scan() {
			var m map[string]any
			if json.Unmarshal(in.Bytes(), &m) == nil {
				return m, true
			}
		}
		return nil, false
	}
	// answerInit reads the initialize request and answers it.
	answerInit := func() bool {
		m, ok := readMsg()
		if !ok {
			return false
		}
		out(controlSuccess(m["request_id"], map[string]any{"commands": []any{}}))
		return true
	}
	// controlRequest sends a control request and waits for its response.
	controlRequest := func(id string, req map[string]any) map[string]any {
		out(map[string]any{"type": "control_request", "request_id": id, "request": req})
		for {
			m, ok := readMsg()
			if !ok {
				return nil
			}
			if m["type"] == "control_response" {
				return m["response"].(map[string]any)
			}
		}
	}

	switch scenario {
	case "echo":
		if !answerInit() {
			return 1
		}
		for {
			m, ok := readMsg()
			if !ok {
				return 0 // stdin closed: exit cleanly
			}
			if m["type"] == "user" {
				content := m["message"].(map[string]any)["content"]
				out(initMsg())
				out(fakeAssistant(fmt.Sprintf("echo: %v", content)))
				out(fakeResult("ok"))
			}
			if m["type"] == "control_request" {
				req := m["request"].(map[string]any)
				out(controlSuccess(m["request_id"], map[string]any{"echo": req["subtype"]}))
			}
		}

	case "chunks":
		answerInit()
		readMsg()
		big := strings.Repeat("x", 200_000)
		line, _ := json.Marshal(fakeAssistant(big + " end"))
		// a large message written in small pieces, with a pause mid-string
		for i := 0; i < len(line); i += 7000 {
			j := min(i+7000, len(line))
			os.Stdout.Write(line[i:j])
			if i == 7000*3 {
				time.Sleep(30 * time.Millisecond)
			}
		}
		os.Stdout.Write([]byte("\n"))
		os.Stdout.Write([]byte("[SandboxDebug] not json\n\n   \n"))
		// two messages in one write, the first with a string that has "\n" escaped and spaces at a seam
		a, _ := json.Marshal(fakeAssistant("line1\nline2   "))
		b, _ := json.Marshal(fakeAssistant("second"))
		os.Stdout.Write([]byte(string(a) + "\r\n" + string(b) + "\n"))
		// final message without a trailing newline
		r, _ := json.Marshal(fakeResult("tail"))
		os.Stdout.Write(r)
		return 0

	case "truncated":
		answerInit()
		readMsg()
		out(fakeAssistant("whole"))
		os.Stdout.Write([]byte(`{"type":"assistant","message":{"mod`))
		return 0

	case "huge":
		answerInit()
		readMsg()
		out(fakeAssistant(strings.Repeat("y", 3000)))
		out(fakeResult("ok"))
		readMsg()
		return 0

	case "badjson":
		answerInit()
		readMsg()
		os.Stdout.Write([]byte("{this is not json}\n"))
		readMsg()
		return 0

	case "exit3":
		answerInit()
		readMsg()
		out(fakeAssistant("about to fail"))
		return 3

	case "startup-error":
		// e.g. an unknown --resume id: an error result, then exit 1, before initialize is answered
		out(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "duration_ms": 0, "duration_api_ms": 0, "num_turns": 0, "session_id": "", "errors": []any{"No conversation found with session ID: nope"}})
		return 1

	case "stderr":
		answerInit()
		readMsg()
		os.Stderr.Write([]byte("warning one\nwarning two\n\npartial without newline"))
		out(fakeResult("ok"))
		readMsg()
		return 0

	case "grandchild":
		answerInit()
		readMsg()
		// a background process that inherits stdout and outlives the CLI
		cmd := exec.Command("sleep", "30")
		cmd.Stdout = os.Stdout
		cmd.Start()
		out(fakeAssistant("hi"))
		out(fakeResult("ok"))
		readMsg()
		return 0

	case "stubborn":
		// ignores stdin EOF and SIGTERM; only SIGKILL ends it
		signal.Ignore(syscall.SIGTERM)
		answerInit()
		for {
			time.Sleep(time.Hour)
		}

	case "hooks-run-end":
		// Port of the Python SDK's test_run_end_subprocess: a result while the
		// CLI still reports "running", then a hook in a follow-up turn.
		answerInit()
		readMsg() // the prompt
		host := os.Getenv("CLAUDE_CODE_SDK_READS_SESSION_STATE") == "1"
		state := func(s string) {
			m := map[string]any{"type": "system", "subtype": "session_state_changed", "state": s, "session_id": "fake", "uuid": "u"}
			if host {
				m["sdk_host_only"] = true
			}
			out(m)
		}
		state("running")
		out(fakeAssistant("first turn"))
		out(fakeResult("first"))
		time.Sleep(100 * time.Millisecond)
		// the follow-up turn needs stdin for its hook
		resp := controlRequest("cli_1", map[string]any{"subtype": "hook_callback", "callback_id": "hook_0", "input": map[string]any{"hook_event_name": "Stop"}})
		if resp == nil || resp["subtype"] != "success" {
			out(fakeAssistant("HOOK FAILED"))
		}
		out(fakeAssistant("follow-up turn"))
		out(fakeResult("second"))
		state("idle")
		for {
			if _, ok := readMsg(); !ok {
				return 0
			}
		}

	case "ceiling":
		answerInit()
		readMsg()
		out(map[string]any{"type": "system", "subtype": "session_state_changed", "state": "running", "sdk_host_only": true})
		out(fakeResult("first"))
		for {
			if _, ok := readMsg(); !ok {
				return 0 // the SDK closed stdin after the ceiling
			}
		}
	}
	fmt.Fprintln(os.Stderr, "unknown scenario", scenario)
	return 2
}

func mustGetwd() string { d, _ := os.Getwd(); return d }

func fakeOpts(t *testing.T, scenario string, o *Options) *Options {
	t.Helper()
	if o == nil {
		o = &Options{}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	o.CLIPath = exe
	if o.Env == nil {
		o.Env = map[string]string{}
	}
	o.Env["FAKE_CLAUDE_SCENARIO"] = scenario
	return o
}

func TestSubprocessEchoRoundTripAndControl(t *testing.T) {
	rec := t.TempDir() + "/rec.json"
	dir := t.TempDir()
	o := fakeOpts(t, "echo", &Options{Cwd: dir, Model: "m1"})
	o.Env["FAKE_CLAUDE_RECORD"] = rec
	t.Setenv("CLAUDECODE", "1")
	c := NewClient(o)
	ctx := context.Background()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Query(ctx, "ping"); err != nil {
		t.Fatal(err)
	}
	msgs, err := collect(t, c.ReceiveResponse(ctx))
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 3 || msgs[1].(*AssistantMessage).Text() != "echo: ping" {
		t.Fatalf("msgs = %v", msgs)
	}
	if err := c.SetModel(ctx, "m2"); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	var r struct {
		Args []string
		Env  []string
		Cwd  string
	}
	b, _ := os.ReadFile(rec)
	json.Unmarshal(b, &r)
	if !hasArg(r.Args, "--model=m1") || !hasArg(r.Args, "--input-format") {
		t.Fatalf("args = %q", r.Args)
	}
	env := strings.Join(r.Env, "\n")
	if strings.Contains(env, "CLAUDECODE=") || !strings.Contains(env, "CLAUDE_CODE_ENTRYPOINT=sdk-go") || !strings.Contains(env, "PWD="+dir) {
		t.Fatal("environment not as expected")
	}
	real, _ := os.Stat(r.Cwd)
	want, _ := os.Stat(dir)
	if !os.SameFile(real, want) {
		t.Fatalf("cwd = %s, want %s", r.Cwd, dir)
	}
}

func TestSubprocessQueryClosesStdinAndProcessExits(t *testing.T) {
	msgs, err := collect(t, Query(context.Background(), "hello", fakeOpts(t, "echo", nil)))
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 3 {
		t.Fatalf("got %d messages", len(msgs))
	}
}

func TestSubprocessLineFraming(t *testing.T) {
	msgs, err := collect(t, Query(context.Background(), "x", fakeOpts(t, "chunks", nil)))
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range msgs {
		switch v := m.(type) {
		case *AssistantMessage:
			texts = append(texts, v.Text())
		case *ResultMessage:
			texts = append(texts, "result:"+v.Result)
		}
	}
	if len(texts) != 4 {
		t.Fatalf("got %d messages: %.80q", len(texts), texts)
	}
	if !strings.HasSuffix(texts[0], " end") || len(texts[0]) != 200_004 {
		t.Fatal("large message corrupted")
	}
	if texts[1] != "line1\nline2   " || texts[2] != "second" || texts[3] != "result:tail" {
		t.Fatalf("%q", texts[1:])
	}
}

func TestSubprocessTruncatedFinalLineIsDropped(t *testing.T) {
	msgs, err := collect(t, Query(context.Background(), "x", fakeOpts(t, "truncated", nil)))
	if err != nil || len(msgs) != 1 {
		t.Fatalf("msgs=%d err=%v", len(msgs), err)
	}
}

func TestSubprocessBufferLimit(t *testing.T) {
	_, err := collect(t, Query(context.Background(), "x", fakeOpts(t, "huge", &Options{MaxBufferSize: 1000})))
	var je *JSONDecodeError
	if !errors.As(err, &je) || !strings.Contains(je.Line, "maximum buffer size of 1000") {
		t.Fatalf("err = %v", err)
	}
	// within the limit it is fine
	if _, err := collect(t, Query(context.Background(), "x", fakeOpts(t, "huge", &Options{MaxBufferSize: 10_000}))); err != nil {
		t.Fatal(err)
	}
}

func TestSubprocessMalformedJSONLineFails(t *testing.T) {
	_, err := collect(t, Query(context.Background(), "x", fakeOpts(t, "badjson", nil)))
	var je *JSONDecodeError
	if !errors.As(err, &je) || je.Line != "{this is not json}" {
		t.Fatalf("err = %v", err)
	}
}

func TestSubprocessNonZeroExitIsProcessError(t *testing.T) {
	msgs, err := collect(t, Query(context.Background(), "x", fakeOpts(t, "exit3", nil)))
	var pe *ProcessError
	if len(msgs) != 1 || !errors.As(err, &pe) || *pe.ExitCode != 3 {
		t.Fatalf("msgs=%d err=%v", len(msgs), err)
	}
}

func TestSubprocessStartupErrorResultFailsFast(t *testing.T) {
	start := time.Now()
	_, err := collect(t, Query(context.Background(), "x", fakeOpts(t, "startup-error", &Options{Resume: "nope"})))
	var re *ResultError
	if !errors.As(err, &re) || !strings.Contains(err.Error(), "No conversation found") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("startup failure must not wait for the initialize timeout")
	}
	c := NewClient(fakeOpts(t, "startup-error", nil))
	err = c.Connect(context.Background())
	if !errors.As(err, &re) {
		t.Fatalf("Connect err = %v", err)
	}
}

func TestSubprocessStderrCallback(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	o := fakeOpts(t, "stderr", &Options{Stderr: func(l string) {
		mu.Lock()
		lines = append(lines, l)
		mu.Unlock()
		if l == "warning one" {
			panic("a panicking callback must not stop later lines")
		}
	}})
	if _, err := collect(t, Query(context.Background(), "x", o)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(lines, "|") != "warning one|warning two|partial without newline" {
		t.Fatalf("lines = %q", lines)
	}
}

func TestSubprocessGrandchildHoldingStdoutDoesNotHang(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sleep")
	}
	done := make(chan error, 1)
	go func() {
		_, err := collect(t, Query(context.Background(), "x", fakeOpts(t, "grandchild", nil)))
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("reader blocked on a pipe held open by the CLI's child")
	}
}

func TestSubprocessHooksRunEnd(t *testing.T) {
	var hookCalls int
	o := fakeOpts(t, "hooks-run-end", &Options{Hooks: map[HookEvent][]HookMatcher{HookStop: {{Hooks: []HookCallback{
		func(ctx context.Context, in HookInput, id string, h HookContext) (HookOutput, error) {
			hookCalls++
			return HookOutput{}, nil
		},
	}}}}})
	msgs, err := collect(t, Query(context.Background(), "x", o))
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, m := range msgs {
		if a, ok := m.(*AssistantMessage); ok {
			texts = append(texts, a.Text())
		}
		if s, ok := m.(*SystemMessage); ok && s.Subtype == "session_state_changed" {
			t.Fatal("frames the SDK asked for must stay hidden")
		}
	}
	if hookCalls != 1 || strings.Join(texts, "|") != "first turn|follow-up turn" {
		t.Fatalf("hookCalls=%d texts=%q", hookCalls, texts)
	}
}

func TestSubprocessCallerWhoOptedInSeesStateFrames(t *testing.T) {
	o := fakeOpts(t, "hooks-run-end", &Options{Hooks: map[HookEvent][]HookMatcher{HookStop: {{Hooks: []HookCallback{
		func(ctx context.Context, in HookInput, id string, h HookContext) (HookOutput, error) {
			return HookOutput{}, nil
		},
	}}}}})
	o.Env["CLAUDE_CODE_SDK_READS_SESSION_STATE"] = "0" // the caller's own choice wins
	msgs, err := collect(t, Query(context.Background(), "x", o))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, m := range msgs {
		if s, ok := m.(*SystemMessage); ok && s.Subtype == "session_state_changed" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("saw %d state frames, want 2", n)
	}
}

func TestSubprocessCeilingClosesStdin(t *testing.T) {
	o := fakeOpts(t, "ceiling", &Options{Hooks: map[HookEvent][]HookMatcher{HookStop: {{}}}})
	o.Env[runEndCeilingEnv] = "300"
	done := make(chan error, 1)
	go func() { _, err := collect(t, Query(context.Background(), "x", o)); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ceiling never ended the run")
	}
}

func TestSubprocessConnectErrors(t *testing.T) {
	err := NewSubprocessTransport(&Options{CLIPath: "/definitely/not/here/claude"}).Connect(context.Background())
	var nf *CLINotFoundError
	if !errors.As(err, &nf) || nf.CLIPath != "/definitely/not/here/claude" {
		t.Fatalf("err = %v", err)
	}
	exe, _ := os.Executable()
	err = NewSubprocessTransport(&Options{CLIPath: exe, Cwd: "/no/such/dir"}).Connect(context.Background())
	var ce *CLIConnectionError
	if !errors.As(err, &ce) || !strings.Contains(err.Error(), "Working directory does not exist") {
		t.Fatalf("err = %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	if _, err := FindCLI(); !errors.As(err, &nf) || !strings.Contains(err.Error(), "Claude Code not found") {
		t.Fatalf("FindCLI err = %v", err)
	}
	tr := NewSubprocessTransport(&Options{})
	if err := tr.Write(context.Background(), "{}\n"); err == nil {
		t.Fatal("write before connect must fail")
	}
	if err := tr.Close(); err != nil {
		t.Fatal("close before connect is fine")
	}
}

func TestSubprocessWriteAfterExitFails(t *testing.T) {
	tr := NewSubprocessTransport(fakeOpts(t, "exit3", nil))
	ctx := context.Background()
	if err := tr.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	tr.Write(ctx, `{"type":"control_request","request_id":"1","request":{"subtype":"initialize"}}`+"\n")
	tr.Write(ctx, `{"type":"user"}`+"\n")
	<-tr.waitDone
	err := tr.Write(ctx, "{}\n")
	if err == nil || !strings.Contains(err.Error(), "terminated process (exit code: 3)") {
		t.Fatalf("err = %v", err)
	}
}
