package claude

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func mustJSON(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func parse(t *testing.T, s string) Message {
	t.Helper()
	m, err := ParseMessage(mustJSON(t, s))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	return m
}

func parseErr(t *testing.T, s string) *MessageParseError {
	t.Helper()
	_, err := ParseMessage(mustJSON(t, s))
	var pe *MessageParseError
	if !errors.As(err, &pe) {
		t.Fatalf("want MessageParseError, got %v", err)
	}
	if !errors.Is(err, ErrSDK) {
		t.Fatal("MessageParseError must match ErrSDK")
	}
	return pe
}

func TestParseUserMessages(t *testing.T) {
	u := parse(t, `{"type":"user","message":{"content":"Hello"},"uuid":"u1"}`).(*UserMessage)
	if u.Text != "Hello" || u.Content != nil || u.UUID != "u1" {
		t.Fatalf("%+v", u)
	}
	u = parse(t, `{"type":"user","message":{"content":[
		{"type":"text","text":"Run it"},
		{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"/x"}},
		{"type":"tool_result","tool_use_id":"t1","content":"ok","is_error":true},
		{"type":"image","source":{}}]},
		"parent_tool_use_id":"toolu_p","tool_use_result":{"stdout":"x"}}`).(*UserMessage)
	if len(u.Content) != 3 {
		t.Fatalf("unknown blocks must be dropped: %d", len(u.Content))
	}
	if u.Content[0].(*TextBlock).Text != "Run it" || u.Content[1].(*ToolUseBlock).Input["file_path"] != "/x" {
		t.Fatal("blocks")
	}
	tr := u.Content[2].(*ToolResultBlock)
	if tr.Content != "ok" || tr.IsError == nil || !*tr.IsError || u.ParentToolUseID != "toolu_p" {
		t.Fatalf("%+v", tr)
	}
	if u.ToolUseResult.(map[string]any)["stdout"] != "x" {
		t.Fatal("tool_use_result")
	}
	// tool_use_result can be a bare string
	u = parse(t, `{"type":"user","message":{"content":"x"},"tool_use_result":"Error: nope"}`).(*UserMessage)
	if u.ToolUseResult != "Error: nope" {
		t.Fatalf("%v", u.ToolUseResult)
	}
}

func TestParseUserMessageOrigin(t *testing.T) {
	u := parse(t, `{"type":"user","message":{"content":"x"},"origin":{"kind":"peer","from":"a","extra":1}}`).(*UserMessage)
	if u.Origin["kind"] != "peer" || u.Origin["extra"] != 1.0 {
		t.Fatalf("%v", u.Origin)
	}
	for _, bad := range []string{`"origin":"human"`, `"origin":{"from":"a"}`, `"origin":{"kind":3}`} {
		u = parse(t, `{"type":"user","message":{"content":"x"},`+bad+`}`).(*UserMessage)
		if u.Origin != nil {
			t.Fatalf("malformed origin %s must be nil", bad)
		}
	}
}

func TestParseAssistantMessages(t *testing.T) {
	a := parse(t, `{"type":"assistant","message":{"id":"msg_1","model":"claude-opus-5","stop_reason":"end_turn","usage":{"input_tokens":5},"content":[
		{"type":"thinking","thinking":"hmm","signature":"sig"},
		{"type":"text","text":"Hi"},
		{"type":"tool_use","id":"t","name":"Bash","input":{"command":"ls"}},
		{"type":"server_tool_use","id":"s","name":"web_search","input":{"query":"q"}},
		{"type":"advisor_tool_result","tool_use_id":"s","content":{"type":"advisor_redacted_result"}},
		{"type":"fallback","x":1}]},
		"parent_tool_use_id":"p","session_id":"sid","uuid":"u","error":"rate_limit","user_message_uuid":"um","user_message_uuids":["um"]}`).(*AssistantMessage)
	if len(a.Content) != 5 {
		t.Fatalf("content = %d", len(a.Content))
	}
	if th := a.Content[0].(*ThinkingBlock); th.Thinking != "hmm" || th.Signature != "sig" {
		t.Fatal("thinking")
	}
	if a.Text() != "Hi" || a.Model != "claude-opus-5" || a.MessageID != "msg_1" || a.StopReason != "end_turn" || a.Usage["input_tokens"] != 5.0 {
		t.Fatalf("%+v", a)
	}
	if a.Content[3].(*ServerToolUseBlock).Name != "web_search" || a.Content[4].(*ServerToolResultBlock).Content["type"] != "advisor_redacted_result" {
		t.Fatal("server tool blocks")
	}
	if a.ParentToolUseID != "p" || a.SessionID != "sid" || a.UUID != "u" || a.Error != "rate_limit" || a.UserMessageUUID != "um" || len(a.UserMessageUUIDs) != 1 {
		t.Fatalf("%+v", a)
	}
	a = parse(t, `{"type":"assistant","message":{"model":"m","content":[]}}`).(*AssistantMessage)
	if a.Usage != nil || len(a.Content) != 0 {
		t.Fatal("no usage")
	}
}

func TestParseSystemAndTaskMessages(t *testing.T) {
	s := parse(t, `{"type":"system","subtype":"init","model":"m","tools":["Read"]}`).(*SystemMessage)
	if s.Subtype != "init" || s.Data["model"] != "m" {
		t.Fatal("init")
	}
	ts := parse(t, `{"type":"system","subtype":"task_started","task_id":"t","description":"d","uuid":"u","session_id":"s","tool_use_id":"tu","task_type":"local_agent"}`).(*TaskStartedMessage)
	if ts.TaskID != "t" || ts.TaskType != "local_agent" || ts.ToolUseID != "tu" || ts.Subtype != "task_started" || ts.Data["task_id"] != "t" {
		t.Fatalf("%+v", ts)
	}
	tp := parse(t, `{"type":"system","subtype":"task_progress","task_id":"t","description":"d","usage":{"total_tokens":10,"tool_uses":2,"duration_ms":30},"uuid":"u","session_id":"s","last_tool_name":"Read"}`).(*TaskProgressMessage)
	if tp.Usage.TotalTokens != 10 || tp.Usage.ToolUses != 2 || tp.LastToolName != "Read" {
		t.Fatalf("%+v", tp)
	}
	tn := parse(t, `{"type":"system","subtype":"task_notification","task_id":"t","status":"completed","output_file":"/o","summary":"done","uuid":"u","session_id":"s"}`).(*TaskNotificationMessage)
	if tn.Status != "completed" || tn.Usage != nil || tn.OutputFile != "/o" {
		t.Fatalf("%+v", tn)
	}
	tu := parse(t, `{"type":"system","subtype":"task_updated","task_id":"t","patch":{"status":"killed","end_time":1}}`).(*TaskUpdatedMessage)
	if tu.Status != "killed" || !TerminalTaskStatuses[tu.Status] || tu.Patch["end_time"] != 1.0 {
		t.Fatalf("%+v", tu)
	}
	tu = parse(t, `{"type":"system","subtype":"task_updated","patch":"weird"}`).(*TaskUpdatedMessage)
	if tu.Status != "" || len(tu.Patch) != 0 || tu.TaskID != "" {
		t.Fatal("task_updated must parse defensively")
	}
	if sm, ok := AsSystemMessage(tu); !ok || sm.Subtype != "task_updated" {
		t.Fatal("AsSystemMessage")
	}
	h := parse(t, `{"type":"system","subtype":"hook_response","hook_event":"PreToolUse","session_id":"s","uuid":"u","exit_code":0}`).(*HookEventMessage)
	if h.HookEventName != "PreToolUse" || h.Data["exit_code"] != 0.0 {
		t.Fatalf("%+v", h)
	}
	h = parse(t, `{"type":"system","subtype":"hook_started","hook_name":"Stop"}`).(*HookEventMessage)
	if h.HookEventName != "Stop" {
		t.Fatal("hook_name fallback")
	}
	parseErr(t, `{"type":"system","subtype":"task_started","task_id":"t"}`)
	parseErr(t, `{"type":"system"}`)
}

func TestParseResultMessage(t *testing.T) {
	r := parse(t, `{"type":"result","subtype":"success","duration_ms":1000,"duration_api_ms":800,"is_error":false,"num_turns":2,
		"session_id":"s","total_cost_usd":0.25,"usage":{"output_tokens":9},"result":"done","structured_output":{"answer":4},
		"modelUsage":{"m":{"costUSD":0.25}},"permission_denials":[{"tool_name":"Bash"}],"errors":["e"],"api_error_status":529,
		"terminal_reason":"completed","stop_reason":"end_turn","uuid":"u","deferred_tool_use":{"id":"d","name":"Bash","input":{"command":"ls"}},
		"origin":{"kind":"human"},"user_message_uuid":"a","user_message_uuids":["a","b"]}`).(*ResultMessage)
	if r.DurationMS != 1000 || r.DurationAPIMS != 800 || r.NumTurns != 2 || *r.TotalCostUSD != 0.25 || r.Result != "done" {
		t.Fatalf("%+v", r)
	}
	if r.StructuredOutput.(map[string]any)["answer"] != 4.0 || r.ModelUsage["m"] == nil || len(r.PermissionDenials) != 1 || r.Errors[0] != "e" || *r.APIErrorStatus != 529 {
		t.Fatalf("%+v", r)
	}
	if r.DeferredToolUse.Input["command"] != "ls" || r.TerminalReason != "completed" || r.Origin["kind"] != "human" || len(r.UserMessageUUIDs) != 2 {
		t.Fatalf("%+v", r)
	}
	r = parse(t, `{"type":"result","subtype":"success","duration_ms":1,"duration_api_ms":1,"is_error":false,"num_turns":1,"session_id":"s","result":{"text":"obj"}}`).(*ResultMessage)
	if r.Result != `{"text":"obj"}` || r.TotalCostUSD != nil || r.APIErrorStatus != nil || r.DeferredToolUse != nil {
		t.Fatalf("%+v", r)
	}
	pe := parseErr(t, `{"type":"result","subtype":"success"}`)
	if !strings.Contains(pe.Message, "Missing required field in result message") {
		t.Fatal(pe.Message)
	}
}

func TestParseStreamRateLimitReset(t *testing.T) {
	se := parse(t, `{"type":"stream_event","uuid":"u","session_id":"s","event":{"type":"content_block_delta"},"parent_tool_use_id":"p"}`).(*StreamEvent)
	if se.Event["type"] != "content_block_delta" || se.ParentToolUseID != "p" {
		t.Fatal("stream_event")
	}
	rl := parse(t, `{"type":"rate_limit_event","uuid":"u","session_id":"s","rate_limit_info":{"status":"allowed_warning","resetsAt":1700000000,"rateLimitType":"five_hour","utilization":0.9,"overageStatus":"rejected","newField":true}}`).(*RateLimitEvent)
	ri := rl.RateLimitInfo
	if ri.Status != "allowed_warning" || *ri.ResetsAt != 1700000000 || ri.RateLimitType != "five_hour" || *ri.Utilization != 0.9 || ri.OverageStatus != "rejected" || ri.Raw["newField"] != true {
		t.Fatalf("%+v", ri)
	}
	rl = parse(t, `{"type":"rate_limit_event","uuid":"u","session_id":"s","rate_limit_info":{"status":"allowed"}}`).(*RateLimitEvent)
	if rl.RateLimitInfo.ResetsAt != nil || rl.RateLimitInfo.Utilization != nil {
		t.Fatal("optional fields")
	}
	parseErr(t, `{"type":"rate_limit_event","uuid":"u","session_id":"s"}`)
	cr := parse(t, `{"type":"conversation_reset","new_conversation_id":"n","uuid":"u","session_id":"s"}`).(*ConversationResetMessage)
	if cr.NewConversationID != "n" {
		t.Fatal("reset")
	}
}

func TestParseErrorsAndUnknown(t *testing.T) {
	if m, err := ParseMessage(mustJSON(t, `{"type":"brand_new_type","x":1}`)); m != nil || err != nil {
		t.Fatal("unknown types must be skipped")
	}
	if _, err := ParseMessage(nil); err == nil {
		t.Fatal("nil data")
	}
	pe := parseErr(t, `{"message":{}}`)
	if pe.Message != "Message missing 'type' field" {
		t.Fatal(pe.Message)
	}
	parseErr(t, `{"type":"user"}`)
	parseErr(t, `{"type":"user","message":{"content":["not a block"]}}`)
	parseErr(t, `{"type":"assistant","message":{"model":"m","content":"str"}}`)
	parseErr(t, `{"type":"assistant","message":{"model":"m","content":[{"type":"text"}]}}`)
	parseErr(t, `{"type":"assistant","message":{"content":[]}}`)
	parseErr(t, `{"type":"stream_event","uuid":"u"}`)
	parseErr(t, `{"type":"conversation_reset","uuid":"u","session_id":"s"}`)
	pe = parseErr(t, `{"type":"user","message":{"content":[{"type":"text"}]}}`)
	if pe.Data == nil {
		t.Fatal("MessageParseError must carry the data")
	}
}
