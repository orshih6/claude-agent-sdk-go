package claude

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func answerWithResult(m *mockCLI, _ map[string]any) {
	m.emit(assistantMsg("hello"))
	m.emit(resultMsg())
}

// ---------- Query basics ----------

func TestQuerySendsInitializeThenPromptAndYieldsMessages(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, msg map[string]any) {
		answerWithResult(m, msg)
		<-m.inputEnded // a real CLI exits after stdin closes
		m.finish(nil)
	}
	msgs, err := collect(t, Query(context.Background(), "hi", &Options{Transport: m}))
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("got %d messages, want 2", len(msgs))
	}
	if a, ok := msgs[0].(*AssistantMessage); !ok || a.Text() != "hello" {
		t.Fatalf("first message = %#v", msgs[0])
	}
	if _, ok := msgs[1].(*ResultMessage); !ok {
		t.Fatalf("second message = %#v", msgs[1])
	}
	w := m.writes()
	if w[0]["type"] != "control_request" || w[0]["request"].(map[string]any)["subtype"] != "initialize" {
		t.Fatalf("first write must be initialize, got %v", w[0])
	}
	user := w[1]
	if user["type"] != "user" || user["session_id"] != "" {
		t.Fatalf("second write must be the user prompt with session_id \"\", got %v", user)
	}
	if user["message"].(map[string]any)["content"] != "hi" {
		t.Fatalf("prompt content = %v", user["message"])
	}
	if _, ok := user["client_composed"]; ok {
		t.Fatal("client_composed must not be set without VerbatimPrompts")
	}
	if !m.closed {
		t.Fatal("transport not closed after the query")
	}
}

func TestQueryVerbatimPromptsStampsClientComposed(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, msg map[string]any) { m.emit(resultMsg()); <-m.inputEnded; m.finish(nil) }
	if _, err := collect(t, Query(context.Background(), "@/etc/passwd", &Options{Transport: m, VerbatimPrompts: true})); err != nil {
		t.Fatal(err)
	}
	if m.writes()[1]["client_composed"] != true {
		t.Fatal("client_composed not set")
	}
}

func TestQueryStringPromptWithoutBidirectionalNeedsClosesStdinImmediately(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, msg map[string]any) {
		// stdin must close before any result arrives
		select {
		case <-m.inputEnded:
		case <-time.After(2 * time.Second):
			m.t.Error("stdin not closed without bidirectional needs")
		}
		m.emit(resultMsg())
		m.finish(nil)
	}
	if _, err := collect(t, Query(context.Background(), "hi", &Options{Transport: m})); err != nil {
		t.Fatal(err)
	}
}

func TestQueryBreakStopsTheRun(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, msg map[string]any) {
		for i := 0; i < 50; i++ {
			m.emit(assistantMsg(fmt.Sprint(i)))
		}
	}
	n := 0
	for _, err := range Query(context.Background(), "hi", &Options{Transport: m}) {
		if err != nil {
			t.Fatal(err)
		}
		n++
		if n == 3 {
			break
		}
	}
	if !m.closed {
		t.Fatal("breaking out of the loop must close the transport")
	}
}

func TestQueryContextCancel(t *testing.T) {
	m := newMockCLI(t)
	ctx, cancel := context.WithCancel(context.Background())
	m.onUser = func(m *mockCLI, msg map[string]any) {
		m.emit(assistantMsg("x"))
		time.Sleep(20 * time.Millisecond)
		cancel()
	}
	_, err := collect(t, Query(ctx, "hi", &Options{Transport: m}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestQueryUnknownMessageTypesAreSkipped(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, msg map[string]any) {
		m.emit(map[string]any{"type": "something_new", "x": 1.0})
		m.emit(resultMsg())
		<-m.inputEnded
		m.finish(nil)
	}
	msgs, err := collect(t, Query(context.Background(), "hi", &Options{Transport: m}))
	if err != nil || len(msgs) != 1 {
		t.Fatalf("msgs=%v err=%v", msgs, err)
	}
}

func TestQueryStream(t *testing.T) {
	m := newMockCLI(t)
	var users atomic.Int32
	m.onUser = func(m *mockCLI, msg map[string]any) {
		users.Add(1)
		m.emit(assistantMsg(msg["message"].(map[string]any)["content"].(string)))
		m.emit(resultMsg())
	}
	go func() { <-m.inputEnded; time.Sleep(10 * time.Millisecond); m.finish(nil) }()
	ch := make(chan map[string]any, 2)
	ch <- UserPrompt("one")
	ch <- UserPrompt("two")
	close(ch)
	msgs, err := collect(t, QueryStream(context.Background(), ch, &Options{Transport: m}))
	if err != nil {
		t.Fatal(err)
	}
	if users.Load() != 2 || len(msgs) != 4 {
		t.Fatalf("users=%d msgs=%d", users.Load(), len(msgs))
	}
}

func TestQueryStreamWithNoPromptsClosesStdin(t *testing.T) {
	m := newMockCLI(t)
	go func() { <-m.inputEnded; m.finish(nil) }()
	ch := make(chan map[string]any)
	close(ch)
	if _, err := collect(t, QueryStream(context.Background(), ch, &Options{Transport: m, Hooks: map[HookEvent][]HookMatcher{HookStop: {{}}}})); err != nil {
		t.Fatal(err)
	}
}

// ---------- initialize ----------

func initRequest(t *testing.T, opts *Options) map[string]any {
	t.Helper()
	m := newMockCLI(t)
	opts.Transport = m
	c := NewClient(opts)
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	reqs := m.controlRequests("initialize")
	if len(reqs) != 1 {
		t.Fatalf("initialize sent %d times", len(reqs))
	}
	return reqs[0]
}

func TestInitializeMinimal(t *testing.T) {
	req := initRequest(t, &Options{})
	if v, ok := req["hooks"]; !ok || v != nil {
		t.Fatalf("hooks must be null, got %v", v)
	}
	for _, k := range []string{"agents", "excludeDynamicSections", "systemPromptSnapshot", "skills", "forwardSubagentText"} {
		if _, ok := req[k]; ok {
			t.Errorf("%s must be omitted by default", k)
		}
	}
}

func TestInitializeFields(t *testing.T) {
	noop := func(ctx context.Context, in HookInput, id string, h HookContext) (HookOutput, error) {
		return HookOutput{}, nil
	}
	req := initRequest(t, &Options{
		SystemPrompt:        SystemPromptPreset{Append: "x", ExcludeDynamicSections: Bool(true), Snapshot: Bool(false)},
		Skills:              []string{"pdf", "docx"},
		ForwardSubagentText: true,
		Agents:              map[string]AgentDefinition{"reviewer": {Description: "Reviews", Prompt: "Review code", Tools: []string{"Read"}, MaxTurns: Int(3)}},
		Hooks: map[HookEvent][]HookMatcher{
			HookPreToolUse: {{Matcher: "Bash", Hooks: []HookCallback{noop, noop}, Timeout: 30}},
			HookStop:       {{Hooks: []HookCallback{noop}}},
		},
	})
	if req["excludeDynamicSections"] != true || req["systemPromptSnapshot"] != false || req["forwardSubagentText"] != true {
		t.Fatalf("flags: %v", req)
	}
	if fmt.Sprint(req["skills"]) != "[pdf docx]" {
		t.Fatalf("skills = %v", req["skills"])
	}
	agent := req["agents"].(map[string]any)["reviewer"].(map[string]any)
	if agent["description"] != "Reviews" || agent["maxTurns"] != 3.0 || fmt.Sprint(agent["tools"]) != "[Read]" {
		t.Fatalf("agent = %v", agent)
	}
	if _, ok := agent["model"]; ok {
		t.Fatal("unset agent fields must be omitted")
	}
	hooks := req["hooks"].(map[string]any)
	pre := hooks["PreToolUse"].([]any)[0].(map[string]any)
	if pre["matcher"] != "Bash" || pre["timeout"] != 30.0 || len(pre["hookCallbackIds"].([]any)) != 2 {
		t.Fatalf("PreToolUse matcher = %v", pre)
	}
	stop := hooks["Stop"].([]any)[0].(map[string]any)
	if v, ok := stop["matcher"]; !ok || v != nil {
		t.Fatalf("empty matcher must be null, got %v", stop)
	}
	ids := map[any]bool{}
	for _, ev := range []string{"PreToolUse", "Stop"} {
		for _, mm := range hooks[ev].([]any) {
			for _, id := range mm.(map[string]any)["hookCallbackIds"].([]any) {
				ids[id] = true
			}
		}
	}
	if len(ids) != 3 {
		t.Fatalf("callback ids must be unique: %v", ids)
	}
}

func TestInitializeAllSkillsSendsNoFilter(t *testing.T) {
	req := initRequest(t, &Options{AllSkills: true})
	if _, ok := req["skills"]; ok {
		t.Fatal("AllSkills must not send a skills list")
	}
}

func TestInitializeOnFailureBlockRequiresCLISupport(t *testing.T) {
	noop := func(ctx context.Context, in HookInput, id string, h HookContext) (HookOutput, error) {
		return HookOutput{}, nil
	}
	hooks := map[HookEvent][]HookMatcher{HookPreToolUse: {{Hooks: []HookCallback{noop}, OnFailure: "block"}}}
	for name, tc := range map[string]struct {
		resp    map[string]any
		wantErr string
	}{
		"unsupported": {map[string]any{}, "does not honor OnFailure"},
		"not applied": {map[string]any{"hook_on_failure_supported": true, "hooks_applied": false}, "already running"},
		"ok":          {map[string]any{"hook_on_failure_supported": true}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMockCLI(t)
			m.initResponse = tc.resp
			c := NewClient(&Options{Transport: m, Hooks: hooks})
			err := c.Connect(context.Background())
			defer c.Close()
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			var ce *CLIConnectionError
			if tc.wantErr != "" && !errors.As(err, &ce) {
				t.Fatalf("want CLIConnectionError, got %T", err)
			}
		})
	}
	// "continue" never needs support
	m := newMockCLI(t)
	c := NewClient(&Options{Transport: m, Hooks: map[HookEvent][]HookMatcher{HookPreToolUse: {{Hooks: []HookCallback{noop}, OnFailure: "continue"}}}})
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if m.controlRequests("initialize")[0]["hooks"].(map[string]any)["PreToolUse"].([]any)[0].(map[string]any)["onFailure"] != "continue" {
		t.Fatal("onFailure not sent")
	}
}

func TestInitializeTimeoutAndError(t *testing.T) {
	m := newMockCLI(t)
	m.initResponse = map[string]any{"__error": "boom"}
	c := NewClient(&Options{Transport: m})
	err := c.Connect(context.Background())
	var ce *ControlError
	if !errors.As(err, &ce) || ce.Message != "boom" {
		t.Fatalf("err = %v", err)
	}
	if !m.closed {
		t.Fatal("failed connect must close the transport")
	}
}

// ---------- can_use_tool ----------

func permissionRequest(id string, extra map[string]any) map[string]any {
	req := map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "input": map[string]any{"command": "ls"}, "tool_use_id": "tu_1"}
	for k, v := range extra {
		req[k] = v
	}
	return map[string]any{"type": "control_request", "request_id": id, "request": req}
}

func connectWith(t *testing.T, opts *Options) (*Client, *mockCLI) {
	t.Helper()
	m := newMockCLI(t)
	opts.Transport = m
	c := NewClient(opts)
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c, m
}

func TestPermissionCallbackAllow(t *testing.T) {
	var got ToolPermissionContext
	var gotName string
	_, m := connectWith(t, &Options{CanUseTool: func(ctx context.Context, name string, input map[string]any, p ToolPermissionContext) (PermissionResult, error) {
		gotName, got = name, p
		return &PermissionAllow{}, nil
	}})
	m.emit(permissionRequest("r1", map[string]any{"agent_id": "a1", "blocked_path": "/x", "decision_reason": "why", "title": "Claude wants to run ls", "display_name": "Run", "description": "d"}))
	resp := m.controlResponseFor("r1", 2*time.Second)
	if resp["subtype"] != "success" {
		t.Fatalf("resp = %v", resp)
	}
	data := resp["response"].(map[string]any)
	if data["behavior"] != "allow" || data["updatedInput"].(map[string]any)["command"] != "ls" {
		t.Fatalf("data = %v", data)
	}
	if _, ok := data["updatedPermissions"]; ok {
		t.Fatal("updatedPermissions must be omitted when nil")
	}
	if gotName != "Bash" || got.ToolUseID != "tu_1" || got.AgentID != "a1" || got.BlockedPath != "/x" || got.DecisionReason != "why" || got.Title == "" || got.DisplayName != "Run" || got.Description != "d" {
		t.Fatalf("context = %+v", got)
	}
}

func TestPermissionCallbackDenyAndInputModification(t *testing.T) {
	_, m := connectWith(t, &Options{CanUseTool: func(ctx context.Context, name string, input map[string]any, p ToolPermissionContext) (PermissionResult, error) {
		if input["command"] == "rm -rf /" {
			return &PermissionDeny{Message: "no way", Interrupt: true}, nil
		}
		return &PermissionAllow{UpdatedInput: map[string]any{"command": "ls -la"}}, nil
	}})
	m.emit(map[string]any{"type": "control_request", "request_id": "d", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "input": map[string]any{"command": "rm -rf /"}}})
	m.emit(permissionRequest("a", nil))
	deny := m.controlResponseFor("d", 2*time.Second)["response"].(map[string]any)
	if deny["behavior"] != "deny" || deny["message"] != "no way" || deny["interrupt"] != true {
		t.Fatalf("deny = %v", deny)
	}
	allow := m.controlResponseFor("a", 2*time.Second)["response"].(map[string]any)
	if allow["updatedInput"].(map[string]any)["command"] != "ls -la" {
		t.Fatalf("allow = %v", allow)
	}
}

func TestPermissionCallbackSuggestionsRoundTrip(t *testing.T) {
	suggestion := map[string]any{"type": "addRules", "rules": []any{map[string]any{"toolName": "Bash", "ruleContent": "ls:*"}}, "behavior": "allow", "destination": "localSettings"}
	_, m := connectWith(t, &Options{CanUseTool: func(ctx context.Context, name string, input map[string]any, p ToolPermissionContext) (PermissionResult, error) {
		return &PermissionAllow{UpdatedPermissions: p.Suggestions}, nil
	}})
	m.emit(permissionRequest("r", map[string]any{"permission_suggestions": []any{suggestion}}))
	data := m.controlResponseFor("r", 2*time.Second)["response"].(map[string]any)
	if jsonRepr(data["updatedPermissions"]) != jsonRepr([]any{suggestion}) {
		t.Fatalf("updatedPermissions = %s", jsonRepr(data["updatedPermissions"]))
	}
}

func TestPermissionCallbackSendsNoUpdatesIfOneIsMalformed(t *testing.T) {
	_, m := connectWith(t, &Options{CanUseTool: func(ctx context.Context, name string, input map[string]any, p ToolPermissionContext) (PermissionResult, error) {
		return &PermissionAllow{UpdatedPermissions: []PermissionUpdate{
			{Type: PermissionUpdateSetMode, Mode: PermissionModeAcceptEdits},
			{Type: PermissionUpdateAddRules}, // no rules: invalid
		}}, nil
	}})
	m.emit(permissionRequest("r", nil))
	data := m.controlResponseFor("r", 2*time.Second)["response"].(map[string]any)
	if data["behavior"] != "allow" {
		t.Fatal("the call must still be allowed")
	}
	if _, ok := data["updatedPermissions"]; ok {
		t.Fatal("no update may be sent when one is malformed")
	}
}

func TestPermissionCallbackErrorAndMissingCallback(t *testing.T) {
	_, m := connectWith(t, &Options{CanUseTool: func(ctx context.Context, name string, input map[string]any, p ToolPermissionContext) (PermissionResult, error) {
		return nil, errors.New("callback failed")
	}})
	m.emit(permissionRequest("r", nil))
	resp := m.controlResponseFor("r", 2*time.Second)
	if resp["subtype"] != "error" || resp["error"] != "callback failed" {
		t.Fatalf("resp = %v", resp)
	}

	_, m2 := connectWith(t, &Options{})
	m2.emit(permissionRequest("r2", nil))
	resp = m2.controlResponseFor("r2", 2*time.Second)
	if resp["subtype"] != "error" || !strings.Contains(resp["error"].(string), "canUseTool callback is not provided") {
		t.Fatalf("resp = %v", resp)
	}
}

func TestPermissionCallbackPanicIsReported(t *testing.T) {
	_, m := connectWith(t, &Options{CanUseTool: func(ctx context.Context, name string, input map[string]any, p ToolPermissionContext) (PermissionResult, error) {
		panic("kaboom")
	}})
	m.emit(permissionRequest("r", nil))
	resp := m.controlResponseFor("r", 2*time.Second)
	if resp["subtype"] != "error" || resp["error"] != "kaboom" {
		t.Fatalf("resp = %v", resp)
	}
}

func TestCanUseToolWithPermissionPromptToolNameIsRejected(t *testing.T) {
	m := newMockCLI(t)
	_, err := collect(t, Query(context.Background(), "x", &Options{Transport: m, PermissionPromptToolName: "mcp__x__y",
		CanUseTool: func(ctx context.Context, n string, i map[string]any, p ToolPermissionContext) (PermissionResult, error) {
			return &PermissionAllow{}, nil
		}}))
	if err == nil || !strings.Contains(err.Error(), "cannot be used with PermissionPromptToolName") {
		t.Fatalf("err = %v", err)
	}
}

func TestCanUseToolSetsStdioPromptTool(t *testing.T) {
	o, err := configureCanUseTool(&Options{CanUseTool: func(ctx context.Context, n string, i map[string]any, p ToolPermissionContext) (PermissionResult, error) {
		return &PermissionAllow{}, nil
	}})
	if err != nil || o.PermissionPromptToolName != "stdio" {
		t.Fatalf("o=%v err=%v", o.PermissionPromptToolName, err)
	}
}

// ---------- hooks ----------

func hookRequest(id, cbID string, input map[string]any) map[string]any {
	return map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{"subtype": "hook_callback", "callback_id": cbID, "input": input, "tool_use_id": "tu_9"}}
}

func TestHookCallbackOutputFields(t *testing.T) {
	var got HookInput
	var gotID string
	_, m := connectWith(t, &Options{Hooks: map[HookEvent][]HookMatcher{HookPreToolUse: {{Matcher: "Bash", Hooks: []HookCallback{
		func(ctx context.Context, in HookInput, id string, h HookContext) (HookOutput, error) {
			got, gotID = in, id
			return HookOutput{
				Continue: Bool(false), StopReason: "stop", SuppressOutput: true, Decision: "block", SystemMessage: "warn", Reason: "because",
				HookSpecificOutput: &PreToolUseHookOutput{HookEventName: "PreToolUse", PermissionDecision: "deny", PermissionDecisionReason: "nope", AdditionalContext: "ctx"},
			}, nil
		},
	}}}}})
	m.emit(hookRequest("h1", "hook_0", map[string]any{"hook_event_name": "PreToolUse", "session_id": "s", "transcript_path": "/t", "cwd": "/c", "tool_name": "Bash", "tool_input": map[string]any{"command": "ls"}, "tool_use_id": "tu_9", "agent_id": "ag", "extra_field": "kept"}))
	resp := m.controlResponseFor("h1", 2*time.Second)
	data := resp["response"].(map[string]any)
	if data["continue"] != false || data["stopReason"] != "stop" || data["suppressOutput"] != true || data["decision"] != "block" || data["systemMessage"] != "warn" || data["reason"] != "because" {
		t.Fatalf("data = %v", data)
	}
	hso := data["hookSpecificOutput"].(map[string]any)
	if hso["hookEventName"] != "PreToolUse" || hso["permissionDecision"] != "deny" || hso["permissionDecisionReason"] != "nope" || hso["additionalContext"] != "ctx" {
		t.Fatalf("hookSpecificOutput = %v", hso)
	}
	if _, ok := data["continue_"]; ok {
		t.Fatal("wire names only")
	}
	if got.HookEventName != "PreToolUse" || got.ToolName != "Bash" || got.ToolInput["command"] != "ls" || got.AgentID != "ag" || got.Raw["extra_field"] != "kept" || gotID != "tu_9" {
		t.Fatalf("input = %+v id=%q", got, gotID)
	}
}

func TestHookZeroOutputIsEmptyObject(t *testing.T) {
	_, m := connectWith(t, &Options{Hooks: map[HookEvent][]HookMatcher{HookStop: {{Hooks: []HookCallback{
		func(ctx context.Context, in HookInput, id string, h HookContext) (HookOutput, error) {
			return HookOutput{}, nil
		},
	}}}}})
	m.emit(hookRequest("h", "hook_0", map[string]any{"hook_event_name": "Stop"}))
	data := m.controlResponseFor("h", 2*time.Second)["response"].(map[string]any)
	if len(data) != 0 {
		t.Fatalf("zero output must be {}, got %v", data)
	}
}

func TestAsyncHookOutput(t *testing.T) {
	_, m := connectWith(t, &Options{Hooks: map[HookEvent][]HookMatcher{HookPostToolUse: {{Hooks: []HookCallback{
		func(ctx context.Context, in HookInput, id string, h HookContext) (HookOutput, error) {
			return HookOutput{Async: true, AsyncTimeout: 5000}, nil
		},
	}}}}})
	m.emit(hookRequest("h", "hook_0", map[string]any{}))
	data := m.controlResponseFor("h", 2*time.Second)["response"].(map[string]any)
	if data["async"] != true || data["asyncTimeout"] != 5000.0 {
		t.Fatalf("data = %v", data)
	}
}

func TestFailedHookSendsErrorResponse(t *testing.T) {
	_, m := connectWith(t, &Options{Hooks: map[HookEvent][]HookMatcher{HookStop: {{Hooks: []HookCallback{
		func(ctx context.Context, in HookInput, id string, h HookContext) (HookOutput, error) {
			return HookOutput{}, errors.New("hook broke")
		},
	}}}}})
	m.emit(hookRequest("h", "hook_0", map[string]any{}))
	m.emit(hookRequest("h2", "hook_404", map[string]any{}))
	if r := m.controlResponseFor("h", 2*time.Second); r["subtype"] != "error" || r["error"] != "hook broke" {
		t.Fatalf("resp = %v", r)
	}
	if r := m.controlResponseFor("h2", 2*time.Second); r["subtype"] != "error" || !strings.Contains(r["error"].(string), "No hook callback found for ID: hook_404") {
		t.Fatalf("resp = %v", r)
	}
}

func TestControlCancelRequestCancelsHandlerAndSendsNoResponse(t *testing.T) {
	started := make(chan struct{})
	cancelled := make(chan struct{})
	_, m := connectWith(t, &Options{Hooks: map[HookEvent][]HookMatcher{HookPreToolUse: {{Hooks: []HookCallback{
		func(ctx context.Context, in HookInput, id string, h HookContext) (HookOutput, error) {
			close(started)
			<-ctx.Done()
			close(cancelled)
			return HookOutput{}, ctx.Err()
		},
	}}}}})
	m.emit(hookRequest("slow", "hook_0", map[string]any{}))
	<-started
	m.emit(map[string]any{"type": "control_cancel_request", "request_id": "slow"})
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("handler ctx not cancelled")
	}
	time.Sleep(50 * time.Millisecond)
	for _, w := range m.writes() {
		if w["type"] == "control_response" {
			t.Fatalf("no response may be written for a cancelled request: %v", w)
		}
	}
}

func TestUnsupportedControlSubtype(t *testing.T) {
	_, m := connectWith(t, &Options{})
	m.emit(map[string]any{"type": "control_request", "request_id": "x", "request": map[string]any{"subtype": "mystery"}})
	r := m.controlResponseFor("x", 2*time.Second)
	if r["subtype"] != "error" || r["error"] != "Unsupported control request subtype: mystery" {
		t.Fatalf("resp = %v", r)
	}
}

// ---------- SDK MCP over the control protocol ----------

func mcpRequest(id, server string, msg map[string]any) map[string]any {
	return map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{"subtype": "mcp_message", "server_name": server, "message": msg}}
}

func TestSDKMCPOverControlProtocol(t *testing.T) {
	var calls atomic.Int32
	type EchoArgs struct {
		Text string `json:"text"`
	}
	echo := NewTool("echo", "Echo text", func(ctx context.Context, a EchoArgs) (*ToolResult, error) {
		calls.Add(1)
		return TextResult("Echo: " + a.Text), nil
	})
	_, m := connectWith(t, &Options{MCPServers: map[string]MCPServerConfig{"test": NewMCPServer("test", "1.2.3", echo)}})

	m.emit(mcpRequest("i", "test", map[string]any{"jsonrpc": "2.0", "id": 0.0, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-06-18"}}))
	init := m.controlResponseFor("i", 2*time.Second)["response"].(map[string]any)["mcp_response"].(map[string]any)
	if init["result"].(map[string]any)["serverInfo"].(map[string]any)["version"] != "1.2.3" || init["result"].(map[string]any)["protocolVersion"] != "2025-06-18" {
		t.Fatalf("initialize = %v", init)
	}

	m.emit(mcpRequest("n", "test", map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}))
	ack := m.controlResponseFor("n", 2*time.Second)["response"].(map[string]any)["mcp_response"].(map[string]any)
	if jsonRepr(ack) != `{"jsonrpc":"2.0","result":{}}` {
		t.Fatalf("notification ack = %v", ack)
	}

	m.emit(mcpRequest("c", "test", map[string]any{"jsonrpc": "2.0", "id": 2.0, "method": "tools/call", "params": map[string]any{"name": "echo", "arguments": map[string]any{"text": "hi"}}}))
	call := m.controlResponseFor("c", 2*time.Second)["response"].(map[string]any)["mcp_response"].(map[string]any)
	if jsonRepr(call["result"]) != `{"content":[{"text":"Echo: hi","type":"text"}],"isError":false}` || calls.Load() != 1 {
		t.Fatalf("call = %v", call)
	}

	m.emit(mcpRequest("u", "nope", map[string]any{"jsonrpc": "2.0", "id": 3.0, "method": "tools/list"}))
	unk := m.controlResponseFor("u", 2*time.Second)["response"].(map[string]any)["mcp_response"].(map[string]any)
	if unk["error"].(map[string]any)["code"] != -32601.0 || unk["error"].(map[string]any)["message"] != "Server 'nope' not found" {
		t.Fatalf("unknown server = %v", unk)
	}

	m.emit(map[string]any{"type": "control_request", "request_id": "bad", "request": map[string]any{"subtype": "mcp_message"}})
	if r := m.controlResponseFor("bad", 2*time.Second); r["subtype"] != "error" {
		t.Fatalf("missing server_name must be an error: %v", r)
	}
}

// ---------- run end: when stdin closes ----------

func TestStringPromptWithSDKMCPWaitsForResultBeforeClosingStdin(t *testing.T) {
	m := newMockCLI(t)
	server := NewMCPServer("s", "1", NewTool("t", "d", func(ctx context.Context, a struct{}) (*ToolResult, error) { return TextResult("ok"), nil }))
	m.onUser = func(m *mockCLI, msg map[string]any) {
		time.Sleep(50 * time.Millisecond)
		if m.inputIsEnded() {
			m.t.Error("stdin closed before the result while an SDK MCP server is configured")
		}
		m.emit(mcpRequest("c", "s", map[string]any{"jsonrpc": "2.0", "id": 1.0, "method": "tools/call", "params": map[string]any{"name": "t", "arguments": map[string]any{}}}))
		m.controlResponseFor("c", 2*time.Second)
		m.emit(resultMsg())
		select {
		case <-m.inputEnded:
		case <-time.After(2 * time.Second):
			m.t.Error("stdin not closed after the result")
		}
		m.finish(nil)
	}
	if _, err := collect(t, Query(context.Background(), "go", &Options{Transport: m, MCPServers: map[string]MCPServerConfig{"s": server}})); err != nil {
		t.Fatal(err)
	}
}

func sessionState(state string, hostOnly bool) map[string]any {
	m := map[string]any{"type": "system", "subtype": "session_state_changed", "state": state, "session_id": "s1", "uuid": "u"}
	if hostOnly {
		m["sdk_host_only"] = true
	}
	return m
}

func taskStarted(id, typ string) map[string]any {
	return map[string]any{"type": "system", "subtype": "task_started", "task_id": id, "task_type": typ, "description": "d", "uuid": "u", "session_id": "s1"}
}

// With hooks, a result while the CLI still reports "running" must not close
// stdin: a follow-up turn may still need control responses.
func TestRunningStateAfterResultKeepsStdinOpenUntilIdle(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, msg map[string]any) {
		m.emit(sessionState("running", true))
		m.emit(resultMsg())
		time.Sleep(80 * time.Millisecond)
		if m.inputIsEnded() {
			m.t.Error("stdin closed while the CLI still reports running")
		}
		m.emit(assistantMsg("follow-up turn"))
		m.emit(resultMsg())
		m.emit(sessionState("idle", true))
		select {
		case <-m.inputEnded:
		case <-time.After(2 * time.Second):
			m.t.Error("stdin not closed at idle")
		}
		m.finish(nil)
	}
	msgs, err := collect(t, Query(context.Background(), "go", &Options{Transport: m, Hooks: map[HookEvent][]HookMatcher{HookStop: {{}}}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range msgs {
		if sm, ok := msg.(*SystemMessage); ok && sm.Subtype == "session_state_changed" {
			t.Fatal("sdk_host_only frames must not reach the caller")
		}
	}
	if len(msgs) != 3 {
		t.Fatalf("got %d messages, want 3", len(msgs))
	}
}

func TestStateFramesWithoutHostOnlyReachTheCaller(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, msg map[string]any) {
		m.emit(sessionState("running", false))
		m.emit(resultMsg())
		m.emit(sessionState("idle", false))
		<-m.inputEnded
		m.finish(nil)
	}
	msgs, _ := collect(t, Query(context.Background(), "go", &Options{Transport: m}))
	n := 0
	for _, msg := range msgs {
		if sm, ok := msg.(*SystemMessage); ok && sm.Subtype == "session_state_changed" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("caller should see 2 state frames, saw %d", n)
	}
}

func TestResultWithInflightAgentTaskKeepsStdinOpen(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, msg map[string]any) {
		m.emit(taskStarted("t1", "local_agent"))
		m.emit(taskStarted("sh", "local_bash")) // shells never defer the close
		m.emit(resultMsg())
		time.Sleep(80 * time.Millisecond)
		if m.inputIsEnded() {
			m.t.Error("stdin closed with an agent task in flight")
		}
		m.emit(map[string]any{"type": "system", "subtype": "task_notification", "task_id": "t1", "status": "completed", "output_file": "", "summary": "", "uuid": "u", "session_id": "s1"})
		m.emit(assistantMsg("continuation"))
		m.emit(resultMsg())
		select {
		case <-m.inputEnded:
		case <-time.After(2 * time.Second):
			m.t.Error("stdin not closed after the task settled")
		}
		m.finish(nil)
	}
	if _, err := collect(t, Query(context.Background(), "go", &Options{Transport: m, Hooks: map[HookEvent][]HookMatcher{HookStop: {{}}}})); err != nil {
		t.Fatal(err)
	}
}

func TestTaskUpdatedTerminalStatusClearsTheTask(t *testing.T) {
	s := newSession(newMockCLI(t), sessionConfig{})
	s.trackTaskLifecycleLocked(taskStarted("a", "local_agent"))
	s.trackTaskLifecycleLocked(taskStarted("w", "local_workflow"))
	s.trackTaskLifecycleLocked(taskStarted("m", "monitor"))
	if len(s.inflightTasks) != 2 {
		t.Fatalf("inflight = %v", s.inflightTasks)
	}
	s.trackTaskLifecycleLocked(map[string]any{"subtype": "task_updated", "task_id": "a", "patch": map[string]any{"status": "running"}})
	if !s.inflightTasks["a"] {
		t.Fatal("non-terminal update must not clear")
	}
	s.trackTaskLifecycleLocked(map[string]any{"subtype": "task_updated", "task_id": "a", "patch": map[string]any{"status": "killed"}})
	s.trackTaskLifecycleLocked(map[string]any{"subtype": "task_notification", "task_id": "w"})
	if len(s.inflightTasks) != 0 {
		t.Fatalf("inflight = %v", s.inflightTasks)
	}
}

func TestCeilingClosesStdinWhenIdleNeverComes(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, msg map[string]any) {
		m.emit(sessionState("running", true))
		m.emit(resultMsg())
		select {
		case <-m.inputEnded:
		case <-time.After(3 * time.Second):
			m.t.Error("the ceiling did not end the run")
		}
		m.finish(nil)
	}
	start := time.Now()
	_, err := collect(t, Query(context.Background(), "go", &Options{Transport: m, Env: map[string]string{runEndCeilingEnv: "200"}, Hooks: map[HookEvent][]HookMatcher{HookStop: {{}}}}))
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 150*time.Millisecond {
		t.Fatalf("ended after %v, before the ceiling", d)
	}
}

func TestRunEndCeilingEnvParsing(t *testing.T) {
	for raw, want := range map[string]int64{"0": 0, "1500": 1500, "-3": defaultRunEndCeilingMS, "abc": defaultRunEndCeilingMS, "1e6": defaultRunEndCeilingMS} {
		if got := runEndCeilingMS(map[string]string{runEndCeilingEnv: raw}); got != want {
			t.Errorf("%q -> %d, want %d", raw, got, want)
		}
	}
	t.Setenv(runEndCeilingEnv, "")
	if got := runEndCeilingMS(nil); got != defaultRunEndCeilingMS {
		t.Errorf("empty -> %d", got)
	}
}

// ---------- errors from the run ----------

func TestErrorResultBecomesResultError(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, msg map[string]any) {
		m.emit(map[string]any{"type": "result", "subtype": "success", "is_error": true, "duration_ms": 1.0, "duration_api_ms": 1.0, "num_turns": 1.0, "session_id": "s9",
			"result": "API Error: 529 overloaded", "api_error_status": 529.0, "terminal_reason": "api_error", "errors": []any{}})
		code := 1
		m.finish(&ProcessError{Message: "Command failed", ExitCode: &code, Stderr: "Check stderr output for details"})
	}
	msgs, err := collect(t, Query(context.Background(), "go", &Options{Transport: m}))
	if len(msgs) != 1 {
		t.Fatalf("the error result itself must be yielded first, got %d", len(msgs))
	}
	var re *ResultError
	if !errors.As(err, &re) {
		t.Fatalf("err = %T %v", err, err)
	}
	if re.Message != "Claude Code returned an error result: API Error: 529 overloaded" || re.TerminalReason != "api_error" || *re.APIErrorStatus != 529 || re.SessionID != "s9" || *re.ExitCode != 1 {
		t.Fatalf("re = %+v", re)
	}
	var pe *ProcessError
	if !errors.As(err, &pe) || !errors.Is(err, ErrSDK) {
		t.Fatal("ResultError must also match ProcessError and ErrSDK")
	}
}

func TestProcessErrorAfterOtherMessagesStaysProcessError(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, msg map[string]any) {
		m.emit(map[string]any{"type": "result", "subtype": "error_max_turns", "is_error": true, "duration_ms": 1.0, "duration_api_ms": 1.0, "num_turns": 1.0, "session_id": "s"})
		m.emit(assistantMsg("moved on"))
		code := 2
		m.finish(&ProcessError{Message: "Command failed", ExitCode: &code})
	}
	_, err := collect(t, Query(context.Background(), "go", &Options{Transport: m}))
	var re *ResultError
	var pe *ProcessError
	if errors.As(err, &re) || !errors.As(err, &pe) {
		t.Fatalf("err = %T %v", err, err)
	}
}

func TestErrorResultTextPreference(t *testing.T) {
	cases := []struct {
		m    map[string]any
		want string
	}{
		{map[string]any{"errors": []any{" a ", "", 3.0, "b"}, "result": "r"}, "a; b"},
		{map[string]any{"errors": "single"}, "single"},
		{map[string]any{"result": "  API Error: x "}, "API Error: x"},
		{map[string]any{"subtype": "error_max_turns"}, "error_max_turns"},
		{map[string]any{"subtype": "success", "api_error_status": 500.0}, "API error (HTTP 500)"},
		{map[string]any{"subtype": "success"}, "unknown error"},
	}
	for _, c := range cases {
		if got := errorResultText(c.m); got != c.want {
			t.Errorf("%v -> %q, want %q", c.m, got, c.want)
		}
	}
}

func TestFatalErrorFailsPendingControlRequests(t *testing.T) {
	m := newMockCLI(t)
	m.onControlRequest = func(m *mockCLI, req map[string]any) map[string]any {
		go m.finish(errors.New("CLI died"))
		return nil
	}
	c := NewClient(&Options{Transport: m})
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	err := c.Interrupt(context.Background())
	if err == nil || err.Error() != "CLI died" || time.Since(start) > 2*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
}

// ---------- Client ----------

func TestClientQueryAndReceiveResponse(t *testing.T) {
	c, m := connectWith(t, &Options{})
	m.onUser = answerWithResult
	if err := c.Query(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	msgs, err := collect(t, c.ReceiveResponse(context.Background()))
	if err != nil || len(msgs) != 2 {
		t.Fatalf("msgs=%d err=%v", len(msgs), err)
	}
	user := m.writes()[1]
	if user["session_id"] != "default" {
		t.Fatalf("session_id = %v", user["session_id"])
	}
	// a second turn on the same connection
	if err := c.QueryInSession(context.Background(), "again", "s2"); err != nil {
		t.Fatal(err)
	}
	msgs, _ = collect(t, c.ReceiveResponse(context.Background()))
	if len(msgs) != 2 || m.writes()[2]["session_id"] != "s2" {
		t.Fatal("second turn failed")
	}
}

func TestClientQueryMessageKeepsFieldsAndDefaultsSession(t *testing.T) {
	c, m := connectWith(t, &Options{VerbatimPrompts: true})
	msg := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": "x"}, "uuid": "my-uuid"}
	if err := c.QueryMessage(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	w := m.writes()[1]
	if w["uuid"] != "my-uuid" || w["session_id"] != "default" || w["client_composed"] != true {
		t.Fatalf("written = %v", w)
	}
	if _, ok := msg["session_id"]; ok {
		t.Fatal("the caller's map must not be modified")
	}
}

func TestClientConnectWithPrompt(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = answerWithResult
	c := NewClient(&Options{Transport: m})
	if err := c.ConnectWithPrompt(context.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	msgs, _ := collect(t, c.ReceiveResponse(context.Background()))
	if len(msgs) != 2 {
		t.Fatalf("msgs = %d", len(msgs))
	}
}

func TestClientConnectWithStream(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = answerWithResult
	ch := make(chan map[string]any, 1)
	ch <- UserPrompt("streamed")
	close(ch)
	c := NewClient(&Options{Transport: m})
	if err := c.ConnectWithStream(context.Background(), ch); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	msgs, _ := collect(t, c.ReceiveResponse(context.Background()))
	if len(msgs) != 2 {
		t.Fatalf("msgs = %d", len(msgs))
	}
	waitFor(t, "stdin closed after the stream", 2*time.Second, m.inputIsEnded)
}

func TestClientNotConnected(t *testing.T) {
	c := NewClient(nil)
	ctx := context.Background()
	checks := map[string]error{
		"Query":              c.Query(ctx, "x"),
		"Interrupt":          c.Interrupt(ctx),
		"SetModel":           c.SetModel(ctx, "m"),
		"SetPermissionMode":  c.SetPermissionMode(ctx, PermissionModePlan),
		"RewindFiles":        c.RewindFiles(ctx, "u"),
		"ReconnectMCPServer": c.ReconnectMCPServer(ctx, "s"),
		"ToggleMCPServer":    c.ToggleMCPServer(ctx, "s", true),
		"StopTask":           c.StopTask(ctx, "t"),
	}
	_, err := c.MCPStatus(ctx)
	checks["MCPStatus"] = err
	_, err = c.ContextUsage(ctx)
	checks["ContextUsage"] = err
	_, err = collect(t, c.ReceiveMessages(ctx))
	checks["ReceiveMessages"] = err
	for name, err := range checks {
		var ce *CLIConnectionError
		if !errors.As(err, &ce) || !strings.Contains(err.Error(), "Not connected") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if c.ServerInfo() != nil {
		t.Error("ServerInfo before connect must be nil")
	}
	if err := c.Close(); err != nil {
		t.Error("Close without Connect must be fine")
	}
}

func TestClientDoubleConnect(t *testing.T) {
	c, _ := connectWith(t, &Options{})
	if err := c.Connect(context.Background()); err == nil {
		t.Fatal("second Connect must fail")
	}
}

func TestClientControlRequests(t *testing.T) {
	var mu sync.Mutex
	var seen []map[string]any
	m := newMockCLI(t)
	m.initResponse = map[string]any{"commands": []any{"a"}, "output_style": "default"}
	m.onControlRequest = func(m *mockCLI, req map[string]any) map[string]any {
		mu.Lock()
		seen = append(seen, req)
		mu.Unlock()
		switch req["subtype"] {
		case "mcp_status":
			return map[string]any{"mcpServers": []any{map[string]any{"name": "fs", "status": "connected", "serverInfo": map[string]any{"name": "fs", "version": "1"}, "tools": []any{map[string]any{"name": "read", "annotations": map[string]any{"readOnly": true}}}}}}
		case "get_context_usage":
			return map[string]any{"totalTokens": 1234.0, "percentage": 1.5}
		case "stop_task":
			return map[string]any{"__error": "no such task"}
		}
		return map[string]any{}
	}
	c := NewClient(&Options{Transport: m})
	ctx := context.Background()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(c.Interrupt(ctx))
	must(c.SetPermissionMode(ctx, PermissionModeAcceptEdits))
	must(c.SetModel(ctx, "claude-sonnet-5-5"))
	must(c.SetModel(ctx, ""))
	must(c.RewindFiles(ctx, "uuid-1"))
	must(c.ReconnectMCPServer(ctx, "fs"))
	must(c.ToggleMCPServer(ctx, "fs", false))
	st, err := c.MCPStatus(ctx)
	must(err)
	if len(st) != 1 || st[0].Status != "connected" || st[0].ServerInfo.Version != "1" || !st[0].Tools[0].Annotations["readOnly"] {
		t.Fatalf("status = %+v", st)
	}
	usage, err := c.ContextUsage(ctx)
	must(err)
	if usage["totalTokens"] != 1234.0 {
		t.Fatalf("usage = %v", usage)
	}
	var ce *ControlError
	if err := c.StopTask(ctx, "t1"); !errors.As(err, &ce) || ce.Message != "no such task" {
		t.Fatalf("StopTask err = %v", err)
	}
	if info := c.ServerInfo(); info["output_style"] != "default" {
		t.Fatalf("ServerInfo = %v", info)
	}
	want := []string{
		`{"subtype":"interrupt"}`,
		`{"mode":"acceptEdits","subtype":"set_permission_mode"}`,
		`{"model":"claude-sonnet-5-5","subtype":"set_model"}`,
		`{"model":null,"subtype":"set_model"}`,
		`{"subtype":"rewind_files","user_message_id":"uuid-1"}`,
		`{"serverName":"fs","subtype":"mcp_reconnect"}`,
		`{"enabled":false,"serverName":"fs","subtype":"mcp_toggle"}`,
		`{"subtype":"mcp_status"}`,
		`{"subtype":"get_context_usage"}`,
		`{"subtype":"stop_task","task_id":"t1"}`,
	}
	mu.Lock()
	defer mu.Unlock()
	for i, w := range want {
		if jsonRepr(seen[i]) != w {
			t.Errorf("request %d = %s, want %s", i, jsonRepr(seen[i]), w)
		}
	}
}

func TestClientConcurrentSendReceive(t *testing.T) {
	c, m := connectWith(t, &Options{})
	m.onUser = answerWithResult
	var wg sync.WaitGroup
	results := make(chan int, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		n := 0
		for msg, err := range c.ReceiveMessages(context.Background()) {
			if err != nil {
				return
			}
			if _, ok := msg.(*ResultMessage); ok {
				n++
				if n == 5 {
					results <- n
					return
				}
			}
		}
	}()
	for i := 0; i < 5; i++ {
		if err := c.Query(context.Background(), fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	if <-results != 5 {
		t.Fatal("not every result arrived")
	}
}

func TestClientCloseIsIdempotentAndEndsReceive(t *testing.T) {
	c, _ := connectWith(t, &Options{})
	done := make(chan struct{})
	go func() {
		for range c.ReceiveMessages(context.Background()) {
		}
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	c.Close()
	c.Close()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("ReceiveMessages did not end after Close")
	}
}
