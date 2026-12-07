package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBuildCommandTSFlags(t *testing.T) {
	cmd := buildCmd(t, &Options{
		Agent: "reviewer", PersistSession: Bool(false), DebugFile: "/tmp/d.log", Debug: true,
		AllowDangerouslySkipPermissions: true, PermissionPrompts: "none", ProjectConfigRoot: "/repo",
		ManagedSettings: map[string]any{"permissions": map[string]any{"deny": []string{"Bash"}}},
		Plugins:         []PluginConfig{{Type: "local", Path: "/p1", SkipMCPDiscovery: true}, {Type: "local", Path: "/p2"}},
	})
	for _, want := range []string{"--agent=reviewer", "--no-session-persistence", "--debug-file=/tmp/d.log", "--allow-dangerously-skip-permissions",
		"--permission-prompts=none", "--project-config-root=/repo", `--managed-settings={"permissions":{"deny":["Bash"]}}`, "--plugin-dir-no-mcp=/p1", "--plugin-dir=/p2"} {
		if !hasArg(cmd, want) {
			t.Errorf("missing %q in %q", want, cmd)
		}
	}
	if hasArg(cmd, "--debug") {
		t.Error("DebugFile wins over Debug")
	}
	if !hasArg(buildCmd(t, &Options{Debug: true}), "--debug") {
		t.Error("--debug")
	}
	if hasArg(buildCmd(t, &Options{PersistSession: Bool(true)}), "--no-session-persistence") {
		t.Error("PersistSession true is the default")
	}
	env := strings.Join(NewSubprocessTransport(&Options{QuestionPreviewFormat: "html"}).buildEnv(), "\n")
	if !strings.Contains(env, "CLAUDE_CODE_QUESTION_PREVIEW_FORMAT=html") {
		t.Error("QuestionPreviewFormat env")
	}
}

func TestInitializeTSFields(t *testing.T) {
	req := initRequest(t, &Options{
		Title: "My session", PlanModeInstructions: "plan carefully", AppendSubagentSystemPrompt: "be brief",
		ToolAliases: map[string]string{"Bash": "mcp__sb__bash"}, PromptSuggestions: true, AgentProgressSummaries: true,
		PerTaskStopAffordance: true, SupportedDialogKinds: []string{"ask_user_question"},
		OnUserDialog: func(ctx context.Context, r UserDialogRequest) (*UserDialogResult, error) { return nil, nil },
	})
	want := map[string]string{
		"title": `"My session"`, "planModeInstructions": `"plan carefully"`, "appendSubagentSystemPrompt": `"be brief"`,
		"toolAliases": `{"Bash":"mcp__sb__bash"}`, "promptSuggestions": "true", "agentProgressSummaries": "true",
		"perTaskStopAffordance": "true", "supportedDialogKinds": `["ask_user_question"]`,
	}
	for k, v := range want {
		if jsonRepr(req[k]) != v {
			t.Errorf("%s = %s, want %s", k, jsonRepr(req[k]), v)
		}
	}
	plain := initRequest(t, &Options{})
	for k := range want {
		if _, ok := plain[k]; ok {
			t.Errorf("%s must be omitted by default", k)
		}
	}
}

func TestSupportedDialogKindsRequiresHandler(t *testing.T) {
	_, err := collect(t, Query(context.Background(), "x", &Options{Transport: newMockCLI(t), SupportedDialogKinds: []string{"x"}}))
	if err == nil || !strings.Contains(err.Error(), "requires an OnUserDialog") {
		t.Fatalf("err = %v", err)
	}
}

func TestElicitation(t *testing.T) {
	req := func(id string) map[string]any {
		return map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{
			"subtype": "elicitation", "mcp_server_name": "gh", "message": "Pick a repo", "mode": "form",
			"elicitation_id": "e1", "requested_schema": map[string]any{"type": "object"}, "title": "Repo",
		}}
	}
	// no handler: decline
	_, m := connectWith(t, &Options{})
	m.emit(req("a"))
	if r := m.controlResponseFor("a", 2*time.Second); jsonRepr(r["response"]) != `{"action":"decline"}` {
		t.Fatalf("no handler: %v", r)
	}
	gotCh := make(chan ElicitationRequest, 3)
	_, m = connectWith(t, &Options{OnElicitation: func(ctx context.Context, r ElicitationRequest) (*ElicitationResult, error) {
		gotCh <- r
		if r.ElicitationID == "skip" {
			return nil, ErrNoReply
		}
		return &ElicitationResult{Action: "accept", Content: map[string]any{"repo": "x/y"}}, nil
	}})
	m.emit(req("b"))
	if r := m.controlResponseFor("b", 2*time.Second); jsonRepr(r["response"]) != `{"action":"accept","content":{"repo":"x/y"}}` {
		t.Fatalf("handler: %v", r)
	}
	if got := <-gotCh; got.ServerName != "gh" || got.Message != "Pick a repo" || got.Mode != "form" || got.Title != "Repo" || got.RequestedSchema["type"] != "object" {
		t.Fatalf("request = %+v", got)
	}
	r := req("c")
	r["request"].(map[string]any)["elicitation_id"] = "skip"
	m.emit(r)
	time.Sleep(50 * time.Millisecond)
	for _, w := range m.writes() {
		if w["type"] == "control_response" && w["response"].(map[string]any)["request_id"] == "c" {
			t.Fatal("ErrNoReply must send nothing")
		}
	}
}

func TestUserDialog(t *testing.T) {
	req := func(id, kind string) map[string]any {
		return map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{"subtype": "request_user_dialog", "dialog_kind": kind, "payload": map[string]any{"q": 1.0}, "tool_use_id": "tu"}}
	}
	_, m := connectWith(t, &Options{})
	m.emit(req("silent", "k"))
	time.Sleep(50 * time.Millisecond)
	for _, w := range m.writes() {
		if w["type"] == "control_response" {
			t.Fatal("without a handler a dialog gets no reply")
		}
	}
	_, m = connectWith(t, &Options{SupportedDialogKinds: []string{"ok", "cancel"}, OnUserDialog: func(ctx context.Context, r UserDialogRequest) (*UserDialogResult, error) {
		if r.DialogKind == "cancel" {
			return &UserDialogResult{Cancelled: true}, nil
		}
		return &UserDialogResult{Result: map[string]any{"answer": r.Payload, "tool": r.ToolUseID}}, nil
	}})
	m.emit(req("1", "ok"))
	m.emit(req("2", "cancel"))
	if r := m.controlResponseFor("1", 2*time.Second); jsonRepr(r["response"]) != `{"behavior":"completed","result":{"answer":{"q":1},"tool":"tu"}}` {
		t.Fatalf("completed: %v", r)
	}
	if r := m.controlResponseFor("2", 2*time.Second); jsonRepr(r["response"]) != `{"behavior":"cancelled"}` {
		t.Fatalf("cancelled: %v", r)
	}
}

func TestCanUseToolNoReplyAndRaw(t *testing.T) {
	rawCh := make(chan map[string]any, 1)
	_, m := connectWith(t, &Options{CanUseTool: func(ctx context.Context, n string, in map[string]any, p ToolPermissionContext) (PermissionResult, error) {
		rawCh <- p.Raw
		return nil, ErrNoReply
	}})
	m.emit(permissionRequest("r", map[string]any{"mcp_server": map[string]any{"name": "gh"}}))
	time.Sleep(50 * time.Millisecond)
	for _, w := range m.writes() {
		if w["type"] == "control_response" {
			t.Fatal("ErrNoReply must send nothing")
		}
	}
	if raw := <-rawCh; raw["mcp_server"].(map[string]any)["name"] != "gh" {
		t.Fatalf("raw = %v", raw)
	}
}

func TestClientExtraControlRequests(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	m := newMockCLI(t)
	m.initResponse = map[string]any{
		"commands": []any{map[string]any{"name": "review", "description": "Review", "argumentHint": "<pr>"}},
		"models":   []any{map[string]any{"value": "opus", "displayName": "Opus", "description": "big"}},
		"agents":   []any{map[string]any{"name": "a"}},
		"account":  map[string]any{"email": "x"},
	}
	m.onControlRequest = func(m *mockCLI, req map[string]any) map[string]any {
		mu.Lock()
		seen = append(seen, jsonRepr(req))
		mu.Unlock()
		switch req["subtype"] {
		case "interrupt":
			return map[string]any{"still_queued": []any{"q1"}, "cancelled": []any{}}
		case "set_mcp_permission_mode_override":
			return map[string]any{"warning": "careful"}
		case "mcp_set_servers":
			return map[string]any{"added": []any{"calc"}, "removed": []any{"old"}, "errors": map[string]any{"bad": "boom"}}
		}
		return map[string]any{"ok": true}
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
	ir, err := c.InterruptWithOptions(ctx, true)
	must(err)
	if len(ir.StillQueued) != 1 {
		t.Fatalf("%+v", ir)
	}
	_, err = c.RewindFilesWithResult(ctx, "u1", true)
	must(err)
	_, err = c.ContextUsageDetail(ctx, "full")
	must(err)
	must(c.SetMaxThinkingTokens(ctx, Int(2048), "summarized"))
	must(c.SetMaxThinkingTokens(ctx, nil, ""))
	w, err := c.SetMCPPermissionModeOverride(ctx, "gh", "auto")
	must(err)
	if w != "careful" {
		t.Fatal(w)
	}
	must(c.ApplyFlagSettings(ctx, map[string]any{"model": "x"}))
	must(c.UpdateSettings(ctx, "localSettings", map[string]any{"a": 1}))
	calc := NewMCPServer("calc", "1", NewTool("add", "d", func(ctx context.Context, a struct{}) (*ToolResult, error) { return TextResult("2"), nil }))
	res, err := c.SetMCPServers(ctx, map[string]MCPServerConfig{"calc": calc, "web": MCPHTTPServer{URL: "https://x"}})
	must(err)
	if len(res.Added) != 1 || res.Removed[0] != "old" || res.Errors["bad"] != "boom" {
		t.Fatalf("%+v", res)
	}
	// the newly added in-process server answers MCP traffic
	m.emit(mcpRequest("mc", "calc", map[string]any{"jsonrpc": "2.0", "id": 1.0, "method": "tools/list"}))
	if r := m.controlResponseFor("mc", 2*time.Second); !strings.Contains(jsonRepr(r), `"name":"add"`) {
		t.Fatalf("dynamic server: %v", r)
	}
	_, err = c.ReadMCPResource(ctx, "gh", "repo://x")
	must(err)
	_, err = c.BackgroundTasks(ctx, "tu1")
	must(err)
	_, err = c.ReloadPlugins(ctx, map[string]any{"refuse_if_busy": true})
	must(err)
	_, err = c.ReloadSkills(ctx)
	must(err)
	_, err = c.ReloadOutputStyles(ctx)
	must(err)
	_, err = c.ReadFile(ctx, "/a", 100, "base64")
	must(err)
	must(c.SeedReadState(ctx, "/a", 1700000000000))
	_, err = c.Control(ctx, "get_settings", nil)
	must(err)
	if cmds := c.SupportedCommands(); len(cmds) != 1 || cmds[0].ArgumentHint != "<pr>" {
		t.Fatalf("%+v", cmds)
	}
	if ms := c.SupportedModels(); len(ms) != 1 || ms[0].DisplayName != "Opus" {
		t.Fatalf("%+v", ms)
	}
	if len(c.SupportedAgents()) != 1 || c.AccountInfo()["email"] != "x" {
		t.Fatal("agents/account")
	}
	_, err = c.Reinitialize(ctx)
	must(err)
	want := []string{
		`{"cancel_queued":true,"subtype":"interrupt"}`,
		`{"dry_run":true,"subtype":"rewind_files","user_message_id":"u1"}`,
		`{"detail":"full","subtype":"get_context_usage"}`,
		`{"max_thinking_tokens":2048,"subtype":"set_max_thinking_tokens","thinking_display":"summarized"}`,
		`{"max_thinking_tokens":null,"subtype":"set_max_thinking_tokens"}`,
		`{"mode":"auto","serverName":"gh","subtype":"set_mcp_permission_mode_override"}`,
		`{"settings":{"model":"x"},"subtype":"apply_flag_settings"}`,
		`{"settings":{"a":1},"source":"localSettings","subtype":"update_settings"}`,
		`{"servers":{"calc":{"name":"calc","type":"sdk"},"web":{"type":"http","url":"https://x"}},"subtype":"mcp_set_servers"}`,
		`{"serverName":"gh","subtype":"mcp_read_resource","uri":"repo://x"}`,
		`{"subtype":"background_tasks","tool_use_id":"tu1"}`,
		`{"refuse_if_busy":true,"subtype":"reload_plugins"}`,
		`{"subtype":"reload_skills"}`,
		`{"subtype":"reload_output_styles"}`,
		`{"encoding":"base64","max_bytes":100,"path":"/a","subtype":"read_file"}`,
		`{"mtime":1700000000000,"path":"/a","subtype":"seed_read_state"}`,
		`{"subtype":"get_settings"}`,
	}
	mu.Lock()
	defer mu.Unlock()
	for i, w := range want {
		if i >= len(seen) || seen[i] != w {
			got := ""
			if i < len(seen) {
				got = seen[i]
			}
			t.Errorf("request %d = %s, want %s", i, got, w)
		}
	}
	if len(m.controlRequests("initialize")) != 2 {
		t.Error("Reinitialize must send initialize again")
	}
}

func TestParseTSMessages(t *testing.T) {
	cases := map[string]func(Message) bool{
		`{"type":"tool_progress","tool_use_id":"t","tool_name":"Bash","parent_tool_use_id":null,"elapsed_time_seconds":2.5,"heartbeat":true,"uuid":"u","session_id":"s"}`: func(m Message) bool {
			v := m.(*ToolProgressMessage)
			return v.ToolName == "Bash" && v.ElapsedTimeSeconds == 2.5 && v.Heartbeat
		},
		`{"type":"tool_use_summary","summary":"Read 3 files","preceding_tool_use_ids":["a","b"],"uuid":"u","session_id":"s"}`: func(m Message) bool {
			v := m.(*ToolUseSummaryMessage)
			return v.Summary == "Read 3 files" && len(v.PrecedingToolUseIDs) == 2
		},
		`{"type":"auth_status","isAuthenticating":true,"output":["Open the browser"],"uuid":"u","session_id":"s"}`: func(m Message) bool {
			v := m.(*AuthStatusMessage)
			return v.IsAuthenticating && v.Output[0] == "Open the browser"
		},
		`{"type":"prompt_suggestion","suggestion":"Run the tests","uuid":"u","session_id":"s"}`: func(m Message) bool {
			return m.(*PromptSuggestionMessage).Suggestion == "Run the tests"
		},
		`{"type":"active_goal","value":{"condition":"tests pass","iterations":2},"uuid":"u","session_id":"s"}`: func(m Message) bool {
			return m.(*ActiveGoalMessage).Value["condition"] == "tests pass"
		},
		`{"type":"active_goal","value":null,"uuid":"u","session_id":"s"}`: func(m Message) bool {
			return m.(*ActiveGoalMessage).Value == nil
		},
		`{"type":"assistant","message":{"model":"m","content":[]},"request_id":"req_1","timestamp":"2026"}`: func(m Message) bool {
			return m.(*AssistantMessage).Raw["request_id"] == "req_1"
		},
		`{"type":"result","subtype":"success","duration_ms":1,"duration_api_ms":1,"is_error":false,"num_turns":1,"session_id":"s","ttft_ms":120}`: func(m Message) bool {
			return m.(*ResultMessage).Raw["ttft_ms"] == 120.0
		},
		`{"type":"system","subtype":"mirror_error","error":"boom","key":{"project_key":"p","session_id":"s","subpath":"subagents/agent-1"}}`: func(m Message) bool {
			v := m.(*MirrorErrorMessage)
			return v.Error == "boom" && v.Key.Subpath == "subagents/agent-1"
		},
	}
	for raw, check := range cases {
		var data map[string]any
		json.Unmarshal([]byte(raw), &data)
		m, err := ParseMessage(data)
		if err != nil || m == nil || !check(m) {
			t.Errorf("%s -> %#v, %v", raw, m, err)
		}
	}
	if m, err := ParseMessage(map[string]any{"type": "keep_alive"}); m != nil || err != nil {
		t.Error("keep_alive must be skipped")
	}
}

func TestToolMetaAndInstructions(t *testing.T) {
	tool := NewTool("find", "Find things", func(ctx context.Context, a struct{}) (*ToolResult, error) { return nil, nil })
	tool.SearchHint = "search files"
	tool.AlwaysLoad = true
	tool.Annotations = &ToolAnnotations{MaxResultSizeChars: Int(500)}
	srv := NewMCPServer("s", "1", tool).WithInstructions("Use find for lookups.")
	list := call(t, srv.Handler, "tools/list", 1.0, nil)["result"].(map[string]any)["tools"].([]any)
	if got := jsonRepr(list[0].(map[string]any)["_meta"]); got != `{"anthropic/alwaysLoad":true,"anthropic/maxResultSizeChars":500,"anthropic/searchHint":"search files"}` {
		t.Fatal(got)
	}
	init := call(t, srv.Handler, "initialize", 0.0, map[string]any{})["result"].(map[string]any)
	if init["instructions"] != "Use find for lookups." {
		t.Fatalf("%v", init)
	}
	if len(HookEvents) != 35 {
		t.Fatalf("HookEvents = %d", len(HookEvents))
	}
	_ = fmt.Sprint
}
