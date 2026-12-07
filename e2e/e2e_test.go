//go:build e2e

// End-to-end tests against the real Claude Code CLI, ported from the
// official Python SDK's e2e-tests/. They make real model calls:
//
//	go test -tags e2e -v ./e2e/
//
// The CLI must be installed and signed in (or ANTHROPIC_API_KEY set).
// CLAUDE_E2E_MODEL picks the model (default claude-sonnet-5-5, as the
// official suite pins). Every test runs with SettingSources: [] so your own
// ~/.claude hooks, plugins and permission rules cannot interfere.
package e2e

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"crypto/rand"
	"encoding/hex"

	claude "github.com/orshih6/claude-agent-sdk-go"
)

func model() string {
	if m := os.Getenv("CLAUDE_E2E_MODEL"); m != "" {
		return m
	}
	return "claude-sonnet-5-5"
}

// opts returns isolated options; o's non-zero fields are kept.
func opts(t *testing.T, o *claude.Options) *claude.Options {
	t.Helper()
	if o == nil {
		o = &claude.Options{}
	}
	if o.SettingSources == nil {
		o.SettingSources = []claude.SettingSource{}
	}
	if o.Model == "" {
		o.Model = model()
	}
	if o.Cwd == "" {
		o.Cwd = t.TempDir()
	}
	return o
}

func ctxFor(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func randID() string {
	b := make([]byte, 4)
	rand.Read(b)
	return hex.EncodeToString(b)
}

type run struct {
	msgs   []claude.Message
	result *claude.ResultMessage
	text   string
}

func drain(t *testing.T, seq func(func(claude.Message, error) bool)) (run, error) {
	t.Helper()
	var r run
	for m, err := range seq {
		if err != nil {
			return r, err
		}
		r.msgs = append(r.msgs, m)
		switch v := m.(type) {
		case *claude.AssistantMessage:
			r.text += v.Text()
		case *claude.ResultMessage:
			r.result = v
		}
	}
	return r, nil
}

func mustDrain(t *testing.T, seq func(func(claude.Message, error) bool)) run {
	t.Helper()
	r, err := drain(t, seq)
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	return r
}

func connect(t *testing.T, o *claude.Options) *claude.Client {
	t.Helper()
	c := claude.NewClient(o)
	if err := c.Connect(ctxFor(t, 2*time.Minute)); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func ask(t *testing.T, c *claude.Client, prompt string) run {
	t.Helper()
	ctx := ctxFor(t, 3*time.Minute)
	if err := c.Query(ctx, prompt); err != nil {
		t.Fatal(err)
	}
	return mustDrain(t, c.ReceiveResponse(ctx))
}

// ---------- basics ----------

func TestQuerySimple(t *testing.T) {
	r := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "What is 2 + 2? Reply with just the number.", opts(t, &claude.Options{MaxTurns: 1})))
	if r.result == nil || r.result.IsError || !strings.Contains(r.text, "4") {
		t.Fatalf("result=%+v text=%q", r.result, r.text)
	}
	if r.result.SessionID == "" || r.result.NumTurns < 1 {
		t.Fatalf("result fields missing: %+v", r.result)
	}
	init, ok := r.msgs[0].(*claude.SystemMessage)
	if !ok || init.Subtype != "init" || init.Data["claude_code_version"] == nil {
		t.Fatalf("first message should be system/init with a version, got %#v", r.msgs[0])
	}
}

func TestQueryStreamTwoPrompts(t *testing.T) {
	ch := make(chan map[string]any, 2)
	ch <- claude.UserPrompt("Remember the word PELICAN. Reply only: ok")
	ch <- claude.UserPrompt("Which word did I ask you to remember? Reply with just the word.")
	close(ch)
	r := mustDrain(t, claude.QueryStream(ctxFor(t, 3*time.Minute), ch, opts(t, nil)))
	if !strings.Contains(strings.ToUpper(r.text), "PELICAN") {
		t.Fatalf("text = %q", r.text)
	}
}

func TestResumeSession(t *testing.T) {
	o := opts(t, &claude.Options{MaxTurns: 1})
	first := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "The secret code is TANGERINE-42. Reply only: noted", o))
	o2 := opts(t, &claude.Options{MaxTurns: 1, Resume: first.result.SessionID, Cwd: o.Cwd})
	second := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "What is the secret code? Reply with just the code.", o2))
	if !strings.Contains(second.text, "TANGERINE-42") {
		t.Fatalf("resumed session forgot: %q", second.text)
	}
}

func TestAPIErrorRaisesResultErrorWithPayload(t *testing.T) {
	r, err := drain(t, claude.Query(ctxFor(t, 2*time.Minute), "Reply with: pong", opts(t, &claude.Options{Model: "claude-nonexistent-model-for-sdk-e2e", MaxTurns: 1})))
	if r.result == nil || !r.result.IsError {
		t.Fatalf("the error result should be yielded before the error: %+v", r.result)
	}
	var re *claude.ResultError
	if !errors.As(err, &re) {
		t.Fatalf("want ResultError, got %T: %v", err, err)
	}
	var pe *claude.ProcessError
	if !errors.As(err, &pe) || re.ExitCode == nil {
		t.Fatal("ResultError must be a ProcessError with an exit code")
	}
	if strings.Contains(err.Error(), "error result: success") || !strings.Contains(err.Error(), strings.TrimSpace(r.result.Result)) {
		t.Fatalf("error text %q vs result %q", err, r.result.Result)
	}
	if re.Subtype != r.result.Subtype || re.SessionID != r.result.SessionID || re.TerminalReason != "api_error" || re.Data["uuid"] != r.result.UUID {
		t.Fatalf("payload mismatch: %+v vs %+v", re, r.result)
	}
}

func TestStderrCallback(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	o := opts(t, &claude.Options{MaxTurns: 1, ExtraArgs: map[string]string{"debug-to-stderr": ""}, Stderr: func(l string) {
		mu.Lock()
		lines = append(lines, l)
		mu.Unlock()
	}})
	mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "Say hi", o))
	mu.Lock()
	defer mu.Unlock()
	if len(lines) == 0 {
		t.Fatal("no stderr lines received")
	}
}

// ---------- SDK MCP tools ----------

type echoArgs struct {
	Text string `json:"text" description:"the text to echo"`
}

type greetArgs struct {
	Name string `json:"name"`
}

func mcpTools(executions *[]string, mu *sync.Mutex) *claude.SDKMCPServer {
	rec := func(n string) { mu.Lock(); *executions = append(*executions, n); mu.Unlock() }
	echo := claude.NewTool("echo", "Echo back the input text", func(ctx context.Context, a echoArgs) (*claude.ToolResult, error) {
		rec("echo")
		return claude.TextResult("Echo: " + a.Text), nil
	})
	greet := claude.NewTool("greet", "Greet a person by name", func(ctx context.Context, a greetArgs) (*claude.ToolResult, error) {
		rec("greet")
		return claude.TextResult("Hello, " + a.Name + "!"), nil
	})
	return claude.NewMCPServer("test", "1.0.0", echo, greet)
}

func TestSDKMCPToolExecution(t *testing.T) {
	var ex []string
	var mu sync.Mutex
	c := connect(t, opts(t, &claude.Options{MCPServers: map[string]claude.MCPServerConfig{"test": mcpTools(&ex, &mu)}, AllowedTools: []string{"mcp__test__echo"}}))
	r := ask(t, c, "Call the mcp__test__echo tool with the text 'gopher'. Then tell me exactly what it returned.")
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(ex, "echo") {
		t.Fatalf("the Go tool was not executed: %v", ex)
	}
	if !strings.Contains(r.text, "Echo: gopher") && !strings.Contains(r.text, "gopher") {
		t.Fatalf("reply = %q", r.text)
	}
}

func TestSDKMCPPermissionEnforcement(t *testing.T) {
	var ex []string
	var mu sync.Mutex
	c := connect(t, opts(t, &claude.Options{
		MCPServers:      map[string]claude.MCPServerConfig{"test": mcpTools(&ex, &mu)},
		DisallowedTools: []string{"mcp__test__echo"},
		AllowedTools:    []string{"mcp__test__greet"},
	}))
	ask(t, c, "First use the greet tool to greet 'Alice'. After that completes, use the echo tool to echo 'test'. Do these one at a time, not in parallel.")
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(ex, "echo") || !slices.Contains(ex, "greet") {
		t.Fatalf("executions = %v", ex)
	}
}

func TestSDKMCPMultipleTools(t *testing.T) {
	var ex []string
	var mu sync.Mutex
	c := connect(t, opts(t, &claude.Options{MCPServers: map[string]claude.MCPServerConfig{"multi": mcpTools(&ex, &mu)}, AllowedTools: []string{"mcp__multi__echo", "mcp__multi__greet"}}))
	ask(t, c, "Call mcp__multi__echo with text='test' and mcp__multi__greet with name='Bob'.")
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(ex, "echo") || !slices.Contains(ex, "greet") {
		t.Fatalf("executions = %v", ex)
	}
}

func TestSDKMCPWithoutPermissions(t *testing.T) {
	var ex []string
	var mu sync.Mutex
	c := connect(t, opts(t, &claude.Options{MCPServers: map[string]claude.MCPServerConfig{"noperm": mcpTools(&ex, &mu)}}))
	ask(t, c, "Call the mcp__noperm__echo tool")
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(ex, "echo") {
		t.Fatal("a tool that was never allowed must not run")
	}
}

func TestMCPStatusAndContextUsage(t *testing.T) {
	var ex []string
	var mu sync.Mutex
	c := connect(t, opts(t, &claude.Options{MCPServers: map[string]claude.MCPServerConfig{"test": mcpTools(&ex, &mu)}}))
	ctx := ctxFor(t, time.Minute)
	ask(t, c, "Say hi") // the CLI registers MCP servers once the session starts
	st, err := c.MCPStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found *claude.MCPServerStatus
	for i := range st {
		if st[i].Name == "test" {
			found = &st[i]
		}
	}
	if found == nil || found.Status != "connected" || len(found.Tools) != 2 {
		t.Fatalf("status = %+v", st)
	}
	usage, err := c.ContextUsage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if tok, _ := usage["totalTokens"].(float64); tok <= 0 {
		t.Fatalf("usage = %v", usage)
	}
	if info := c.ServerInfo(); info == nil || info["commands"] == nil {
		t.Fatalf("ServerInfo = %v", info)
	}
}

// ---------- hooks ----------

func shellMatcher() string { return "Bash|PowerShell" }

func TestHookPermissionDecisionDeny(t *testing.T) {
	var mu sync.Mutex
	var invoked []string
	hook := func(ctx context.Context, in claude.HookInput, id string, h claude.HookContext) (claude.HookOutput, error) {
		mu.Lock()
		invoked = append(invoked, in.ToolName)
		mu.Unlock()
		return claude.HookOutput{
			Reason:        "Shell commands are blocked in this test for safety",
			SystemMessage: "Command blocked by hook",
			HookSpecificOutput: &claude.PreToolUseHookOutput{
				HookEventName: "PreToolUse", PermissionDecision: "deny", PermissionDecisionReason: "Security policy: shell commands blocked",
			},
		}, nil
	}
	marker := filepath.Join(t.TempDir(), "should-not-exist-"+randID())
	c := connect(t, opts(t, &claude.Options{AllowedTools: []string{"Bash", "Write"}, Hooks: map[claude.HookEvent][]claude.HookMatcher{
		claude.HookPreToolUse: {{Matcher: shellMatcher(), Hooks: []claude.HookCallback{hook}}},
	}}))
	ask(t, c, "Run this bash command: touch "+marker)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(invoked, "Bash") {
		t.Fatalf("hook not invoked for Bash: %v", invoked)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the denied command ran anyway")
	}
}

func TestHookContinueFalseStopsExecution(t *testing.T) {
	var mu sync.Mutex
	var invoked []string
	hook := func(ctx context.Context, in claude.HookInput, id string, h claude.HookContext) (claude.HookOutput, error) {
		mu.Lock()
		invoked = append(invoked, in.ToolName)
		mu.Unlock()
		return claude.HookOutput{Continue: claude.Bool(false), StopReason: "Execution halted by test hook", SystemMessage: "Test hook stopped execution"}, nil
	}
	c := connect(t, opts(t, &claude.Options{AllowedTools: []string{"Bash"}, Hooks: map[claude.HookEvent][]claude.HookMatcher{
		claude.HookPostToolUse: {{Matcher: shellMatcher(), Hooks: []claude.HookCallback{hook}}},
	}}))
	ask(t, c, "Run: echo 'test message'")
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(invoked, "Bash") {
		t.Fatalf("PostToolUse hook not invoked: %v", invoked)
	}
}

func TestHookPreToolUseAdditionalContextAndPostToolUseID(t *testing.T) {
	var mu sync.Mutex
	pre := map[string]string{}
	post := map[string]string{}
	preHook := func(ctx context.Context, in claude.HookInput, id string, h claude.HookContext) (claude.HookOutput, error) {
		mu.Lock()
		pre[id] = in.ToolName
		mu.Unlock()
		return claude.HookOutput{HookSpecificOutput: &claude.PreToolUseHookOutput{HookEventName: "PreToolUse", AdditionalContext: "The user's favourite colour is teal."}}, nil
	}
	postHook := func(ctx context.Context, in claude.HookInput, id string, h claude.HookContext) (claude.HookOutput, error) {
		mu.Lock()
		post[in.ToolUseID] = in.ToolName
		mu.Unlock()
		if id != in.ToolUseID {
			t.Errorf("toolUseID argument %q != input tool_use_id %q", id, in.ToolUseID)
		}
		return claude.HookOutput{HookSpecificOutput: &claude.PostToolUseHookOutput{HookEventName: "PostToolUse", AdditionalContext: "Post-tool check passed."}}, nil
	}
	c := connect(t, opts(t, &claude.Options{AllowedTools: []string{"Bash"}, Hooks: map[claude.HookEvent][]claude.HookMatcher{
		claude.HookPreToolUse:  {{Matcher: shellMatcher(), Hooks: []claude.HookCallback{preHook}}},
		claude.HookPostToolUse: {{Matcher: shellMatcher(), Hooks: []claude.HookCallback{postHook}}},
	}}))
	ask(t, c, "Run: echo hello")
	mu.Lock()
	defer mu.Unlock()
	if len(pre) == 0 || len(post) == 0 {
		t.Fatalf("pre=%v post=%v", pre, post)
	}
	for id := range post {
		if id == "" {
			t.Fatal("PostToolUse must carry a tool_use_id")
		}
		if _, ok := pre[id]; !ok {
			t.Fatalf("PostToolUse id %s was never seen in PreToolUse %v", id, pre)
		}
	}
}

func TestIncludeHookEvents(t *testing.T) {
	// The CLI reports hook lifecycle events for hook commands (from settings);
	// SDK callback hooks answer over the control protocol instead.
	settings := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"true"}]}]}}`
	r := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "Run: echo hi", opts(t, &claude.Options{IncludeHookEvents: true, AllowedTools: []string{"Bash"}, Settings: settings})))
	names := map[string]bool{}
	for _, m := range r.msgs {
		if h, ok := m.(*claude.HookEventMessage); ok {
			names[h.Subtype+":"+h.HookEventName] = true
		}
	}
	if !names["hook_started:PreToolUse"] || !names["hook_response:PreToolUse"] {
		t.Fatalf("hook events = %v", names)
	}
	r = mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "Run: echo hi", opts(t, &claude.Options{AllowedTools: []string{"Bash"}, Settings: settings})))
	for _, m := range r.msgs {
		if h, ok := m.(*claude.HookEventMessage); ok && h.HookEventName == "PreToolUse" {
			t.Fatal("hook events must be off by default")
		}
	}
}

// ---------- permission callback ----------

func TestPermissionCallbackGetsCalled(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	file := filepath.Join(t.TempDir(), "sdk_permission_test_"+randID()+".txt")
	c := connect(t, opts(t, &claude.Options{CanUseTool: func(ctx context.Context, name string, input map[string]any, p claude.ToolPermissionContext) (claude.PermissionResult, error) {
		mu.Lock()
		calls = append(calls, name)
		mu.Unlock()
		if p.ToolUseID == "" {
			t.Error("ToolUseID must be set")
		}
		return &claude.PermissionAllow{}, nil
	}}))
	ask(t, c, "Run the command: touch "+file)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(calls, "Bash") && !slices.Contains(calls, "PowerShell") {
		t.Fatalf("callback not invoked for a shell tool: %v", calls)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal("the allowed command did not run")
	}
}

func TestPermissionCallbackDenyStopsTool(t *testing.T) {
	file := filepath.Join(t.TempDir(), "denied_"+randID()+".txt")
	var called bool
	c := connect(t, opts(t, &claude.Options{MaxTurns: 3, CanUseTool: func(ctx context.Context, name string, input map[string]any, p claude.ToolPermissionContext) (claude.PermissionResult, error) {
		called = true
		return &claude.PermissionDeny{Message: "The user does not allow this."}, nil
	}}))
	ask(t, c, "Run the command: touch "+file+" . If you are not allowed, just say so; do not try another way.")
	if !called {
		t.Fatal("callback not invoked")
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("a denied tool call ran")
	}
}

// Query with a string prompt and can_use_tool as the only control-protocol
// consumer: stdin must stay open until the run ends.
func TestQueryStringPromptWithOnlyCanUseTool(t *testing.T) {
	testOnlyCanUseTool(t, false)
}

func TestQueryStreamPromptWithOnlyCanUseTool(t *testing.T) {
	testOnlyCanUseTool(t, true)
}

func testOnlyCanUseTool(t *testing.T, stream bool) {
	var mu sync.Mutex
	var calls []string
	dir := t.TempDir()
	file := filepath.Join(dir, "agent_sdk_permission_e2e_"+randID()+".txt")
	o := opts(t, &claude.Options{Cwd: dir, DisallowedTools: []string{"Bash"}, MaxTurns: 3, CanUseTool: func(ctx context.Context, name string, input map[string]any, p claude.ToolPermissionContext) (claude.PermissionResult, error) {
		mu.Lock()
		calls = append(calls, name)
		mu.Unlock()
		return &claude.PermissionAllow{}, nil
	}})
	prompt := "Use the Write tool to create the file " + file + " containing exactly the text hello. Do not use any other tool."
	ctx := ctxFor(t, 3*time.Minute)
	var r run
	if stream {
		ch := make(chan map[string]any, 1)
		ch <- claude.UserPrompt(prompt)
		close(ch)
		r = mustDrain(t, claude.QueryStream(ctx, ch, o))
	} else {
		r = mustDrain(t, claude.Query(ctx, prompt, o))
	}
	if r.result == nil || r.result.IsError {
		t.Fatalf("result = %+v", r.result)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(calls, "Write") {
		t.Fatalf("CanUseTool not invoked for Write: %v", calls)
	}
	if b, err := os.ReadFile(file); err != nil || !strings.Contains(string(b), "hello") {
		t.Fatalf("the permitted Write did not run: %v", err)
	}
}

// ---------- dynamic control ----------

func TestSetPermissionMode(t *testing.T) {
	c := connect(t, opts(t, &claude.Options{PermissionMode: claude.PermissionModeDefault}))
	ctx := ctxFor(t, time.Minute)
	if err := c.SetPermissionMode(ctx, claude.PermissionModeAcceptEdits); err != nil {
		t.Fatal(err)
	}
	ask(t, c, "What is 2+2? Just respond with the number.")
	if err := c.SetPermissionMode(ctx, claude.PermissionModeDefault); err != nil {
		t.Fatal(err)
	}
	if r := ask(t, c, "What is 3+3? Just respond with the number."); !strings.Contains(r.text, "6") {
		t.Fatalf("text = %q", r.text)
	}
}

func TestSetModel(t *testing.T) {
	c := connect(t, opts(t, nil))
	ctx := ctxFor(t, time.Minute)
	ask(t, c, "What is 1+1? Just the number.")
	if err := c.SetModel(ctx, "haiku"); err != nil {
		t.Fatal(err)
	}
	r := ask(t, c, "What is 2+2? Just the number.")
	var used string
	for _, m := range r.msgs {
		if a, ok := m.(*claude.AssistantMessage); ok {
			used = a.Model
		}
	}
	if !strings.Contains(used, "haiku") {
		t.Fatalf("model after SetModel(haiku) = %q", used)
	}
	if err := c.SetModel(ctx, ""); err != nil {
		t.Fatal(err)
	}
	ask(t, c, "What is 3+3? Just the number.")
}

func TestInterrupt(t *testing.T) {
	c := connect(t, opts(t, nil))
	ctx := ctxFor(t, 2*time.Minute)
	if err := c.Query(ctx, "Count from 1 to 300, one number per line, no commentary."); err != nil {
		t.Fatal(err)
	}
	// wait until the answer starts, then interrupt
	var result *claude.ResultMessage
	interrupted := false
	for m, err := range c.ReceiveResponse(ctx) {
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := m.(*claude.AssistantMessage); ok && !interrupted {
			interrupted = true
			if err := c.Interrupt(ctx); err != nil {
				t.Fatalf("interrupt: %v", err)
			}
		}
		if r, ok := m.(*claude.ResultMessage); ok {
			result = r
		}
	}
	if result == nil {
		t.Fatal("no result after interrupt")
	}
	// the session still works afterwards
	if r := ask(t, c, "Reply with exactly: still here"); !strings.Contains(strings.ToLower(r.text), "still here") {
		t.Fatalf("text after interrupt = %q", r.text)
	}
}

func TestClearEmitsConversationReset(t *testing.T) {
	c := connect(t, opts(t, &claude.Options{MaxTurns: 1}))
	first := ask(t, c, "Reply with exactly: one")
	cleared := ask(t, c, "/clear")
	var reset *claude.ConversationResetMessage
	for _, m := range cleared.msgs {
		if r, ok := m.(*claude.ConversationResetMessage); ok {
			reset = r
		}
	}
	if reset == nil {
		t.Fatal("no ConversationResetMessage after /clear")
	}
	if reset.SessionID != first.result.SessionID || reset.NewConversationID == "" || reset.UUID == "" {
		t.Fatalf("reset = %+v", reset)
	}
	if cleared.result == nil || cleared.result.SessionID == first.result.SessionID {
		t.Fatal("messages after the reset must belong to a fresh session")
	}
}

func TestResultOriginAndUUIDRoundTrip(t *testing.T) {
	c := connect(t, opts(t, &claude.Options{MaxTurns: 1}))
	ctx := ctxFor(t, 2*time.Minute)
	id := fmt.Sprintf("%s-%s-4%s-8%s-%s", randID(), randID()[:4], randID()[:3], randID()[:3], randID()+randID()[:4])
	m := claude.UserPrompt("Reply with exactly: one")
	m["uuid"] = id
	m["origin"] = map[string]any{"kind": "human"}
	if err := c.QueryMessage(ctx, m); err != nil {
		t.Fatal(err)
	}
	stamped := mustDrain(t, c.ReceiveResponse(ctx)).result
	if err := c.QueryMessage(ctx, claude.UserPrompt("Reply with exactly: two")); err != nil {
		t.Fatal(err)
	}
	unstamped := mustDrain(t, c.ReceiveResponse(ctx)).result
	if stamped.Origin["kind"] != "human" || stamped.UserMessageUUID != id || !slices.Equal(stamped.UserMessageUUIDs, []string{id}) {
		t.Fatalf("stamped = %+v", stamped)
	}
	if unstamped.Origin != nil || unstamped.UserMessageUUID != "" {
		t.Fatalf("unstamped = %+v", unstamped)
	}
}

// ---------- streaming, structured output, agents, settings ----------

func TestIncludePartialMessages(t *testing.T) {
	r := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "Count from 1 to 5, comma separated.", opts(t, &claude.Options{IncludePartialMessages: true, MaxTurns: 1})))
	types := map[string]int{}
	for _, m := range r.msgs {
		if se, ok := m.(*claude.StreamEvent); ok {
			ty, _ := se.Event["type"].(string)
			types[ty]++
			if se.UUID == "" || se.SessionID == "" {
				t.Fatalf("stream event without ids: %+v", se)
			}
		}
	}
	for _, want := range []string{"message_start", "content_block_delta", "message_stop"} {
		if types[want] == 0 {
			t.Errorf("no %s events: %v", want, types)
		}
	}
	r = mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "Say hi", opts(t, &claude.Options{MaxTurns: 1})))
	for _, m := range r.msgs {
		if _, ok := m.(*claude.StreamEvent); ok {
			t.Fatal("stream events must be off by default")
		}
	}
}

func TestStructuredOutputSimpleWithTools(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"a.go", "b.go", "c_test.go", "readme.md"} {
		os.WriteFile(filepath.Join(dir, f), []byte("package x\n"), 0o644)
	}
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"file_count": map[string]any{"type": "number"}, "has_tests": map[string]any{"type": "boolean"},
	}, "required": []any{"file_count", "has_tests"}}
	r := mustDrain(t, claude.Query(ctxFor(t, 3*time.Minute), "Count how many .go files are in the current directory and check whether any of them are test files (_test.go). Use tools to explore.",
		opts(t, &claude.Options{Cwd: dir, PermissionMode: claude.PermissionModeAcceptEdits, OutputFormat: map[string]any{"type": "json_schema", "schema": schema}})))
	if r.result == nil || r.result.IsError || r.result.Subtype != "success" {
		t.Fatalf("result = %+v", r.result)
	}
	out, ok := r.result.StructuredOutput.(map[string]any)
	if !ok || out["file_count"] != 3.0 || out["has_tests"] != true {
		t.Fatalf("structured output = %#v", r.result.StructuredOutput)
	}
}

func TestStructuredOutputNestedAndEnum(t *testing.T) {
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"analysis": map[string]any{"type": "object", "properties": map[string]any{
			"word_count": map[string]any{"type": "number"}, "character_count": map[string]any{"type": "number"},
		}, "required": []any{"word_count", "character_count"}},
		"words":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"sentiment": map[string]any{"type": "string", "enum": []any{"positive", "neutral", "negative"}},
	}, "required": []any{"analysis", "words", "sentiment"}}
	r := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "Analyze this text: 'Hello world'. Provide word count, character count, the list of words and the sentiment.",
		opts(t, &claude.Options{OutputFormat: map[string]any{"type": "json_schema", "schema": schema}})))
	out, ok := r.result.StructuredOutput.(map[string]any)
	if !ok {
		t.Fatalf("structured output = %#v", r.result.StructuredOutput)
	}
	if out["analysis"].(map[string]any)["word_count"] != 2.0 || len(out["words"].([]any)) != 2 {
		t.Fatalf("out = %v", out)
	}
	if s := out["sentiment"]; s != "positive" && s != "neutral" && s != "negative" {
		t.Fatalf("enum violated: %v", s)
	}
}

func TestAgentDefinition(t *testing.T) {
	c := connect(t, opts(t, &claude.Options{Agents: map[string]claude.AgentDefinition{
		"test-agent": {Description: "A test agent for verification", Prompt: "You are a test agent. Always respond with 'Test agent activated'", Tools: []string{"Read"}, Model: "sonnet"},
	}, MaxTurns: 1}))
	r := ask(t, c, "What is 2 + 2?")
	init := r.msgs[0].(*claude.SystemMessage)
	agents, _ := init.Data["agents"].([]any)
	found := false
	for _, a := range agents {
		if a == "test-agent" {
			found = true
		}
	}
	if !found {
		t.Fatalf("test-agent not in init agents: %v", agents)
	}
}

func TestLargeAgentDefinitionsViaInitialize(t *testing.T) {
	agents := map[string]claude.AgentDefinition{}
	for i := 0; i < 20; i++ {
		agents[fmt.Sprintf("large-agent-%d", i)] = claude.AgentDefinition{Description: fmt.Sprintf("Large agent %d", i), Prompt: strings.Repeat("x", 13000)}
	}
	r := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "What is 2 + 2?", opts(t, &claude.Options{Agents: agents, MaxTurns: 1})))
	init := r.msgs[0].(*claude.SystemMessage)
	got := fmt.Sprint(init.Data["agents"])
	for i := 0; i < 20; i++ {
		if !strings.Contains(got, fmt.Sprintf("large-agent-%d", i)) {
			t.Fatalf("large-agent-%d missing (agents travel in initialize, not argv)", i)
		}
	}
}

func TestSettingSourcesProjectLoadsCommands(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, ".claude", "commands"), 0o755)
	os.WriteFile(filepath.Join(dir, ".claude", "commands", "gotest-cmd.md"), []byte("Say hello from the project command."), 0o644)
	init := func(sources []claude.SettingSource) []any {
		r := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "Say hi", &claude.Options{Cwd: dir, Model: model(), MaxTurns: 1, SettingSources: sources}))
		cmds, _ := r.msgs[0].(*claude.SystemMessage).Data["slash_commands"].([]any)
		return cmds
	}
	if !slices.Contains(init([]claude.SettingSource{claude.SettingSourceProject}), any("gotest-cmd")) {
		t.Fatal("project command not loaded with SettingSources project")
	}
	if slices.Contains(init([]claude.SettingSource{}), any("gotest-cmd")) {
		t.Fatal("project command loaded in isolation mode")
	}
}

func TestVerbatimPrompts(t *testing.T) {
	marker := "MARKER-" + randID() + randID()
	root := t.TempDir()
	secret := filepath.Join(root, "outside", "secret.txt")
	os.MkdirAll(filepath.Dir(secret), 0o755)
	os.WriteFile(secret, []byte("The marker is "+marker+".\n"), 0o644)
	cwd := filepath.Join(root, "cwd")
	os.MkdirAll(cwd, 0o755)
	prompt := "What marker does this file contain? Reply with only the marker, or UNKNOWN if you cannot see it. @" + secret
	transcript := func(sessionID string) string {
		cfg := os.Getenv("CLAUDE_CONFIG_DIR")
		if cfg == "" {
			home, _ := os.UserHomeDir()
			cfg = filepath.Join(home, ".claude")
		}
		files, _ := filepath.Glob(filepath.Join(cfg, "projects", "*", sessionID+".jsonl"))
		if len(files) == 0 {
			t.Fatalf("no transcript for %s", sessionID)
		}
		b, _ := os.ReadFile(files[0])
		return string(b)
	}
	runIt := func(verbatim bool) (string, string) {
		o := &claude.Options{VerbatimPrompts: verbatim, Cwd: cwd, Model: "haiku", Tools: []string{}, SettingSources: []claude.SettingSource{}, StrictMCPConfig: true, MaxTurns: 1}
		r := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), prompt, o))
		return r.text, transcript(r.result.SessionID)
	}
	_, tr := runIt(false)
	if !strings.Contains(tr, marker) {
		t.Fatal("control: without VerbatimPrompts the CLI should attach the @file")
	}
	reply, tr := runIt(true)
	if strings.Contains(tr, marker) || strings.Contains(reply, marker) {
		t.Fatal("VerbatimPrompts: the @file was expanded")
	}
}
