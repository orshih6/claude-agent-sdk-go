package claude

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

type Ctx = context.Context

func asErr[T any](err error, target *T) bool { return errors.As(err, target) }

func call(t *testing.T, h MCPHandler, method string, id any, params map[string]any) map[string]any {
	t.Helper()
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != nil {
		msg["id"] = id
	}
	if params != nil {
		msg["params"] = params
	}
	out, err := h.HandleMCP(context.Background(), msg)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

type greetArgs struct {
	Name     string   `json:"name" description:"who to greet"`
	Times    int      `json:"times,omitempty"`
	Loud     *bool    `json:"loud"`
	Tags     []string `json:"tags,omitempty"`
	Mood     string   `json:"mood,omitempty" enum:"happy,sad"`
	internal string
	Skip     string `json:"-"`
}

func TestSchemaFor(t *testing.T) {
	s := SchemaFor(reflect.TypeOf(greetArgs{}))
	want := `{"properties":{"loud":{"type":"boolean"},"mood":{"enum":["happy","sad"],"type":"string"},"name":{"description":"who to greet","type":"string"},"tags":{"items":{"type":"string"},"type":"array"},"times":{"type":"integer"}},"required":["name"],"type":"object"}`
	if jsonRepr(s) != want {
		t.Fatalf("got  %s\nwant %s", jsonRepr(s), want)
	}
	if jsonRepr(SchemaFor(reflect.TypeOf(struct{}{}))) != `{"properties":{},"type":"object"}` {
		t.Fatal("empty struct")
	}
	if jsonRepr(SchemaFor(reflect.TypeOf(map[string]float64{}))) != `{"type":"object"}` || jsonRepr(SchemaFor(reflect.TypeOf(1.5))) != `{"type":"number"}` {
		t.Fatal("scalars")
	}
}

func newTestServer() (*SDKMCPServer, *[]string) {
	calls := &[]string{}
	greet := NewTool("greet", "Greet someone", func(ctx context.Context, a greetArgs) (*ToolResult, error) {
		*calls = append(*calls, a.Name)
		return TextResult("Hello, " + a.Name), nil
	})
	greet.Annotations = &ToolAnnotations{ReadOnlyHint: Bool(true), MaxResultSizeChars: Int(100000)}
	fail := NewTool("fail", "Always fails", func(ctx context.Context, a struct{}) (*ToolResult, error) {
		return nil, errors.New("tool exploded")
	})
	panics := NewTool("panics", "Panics", func(ctx context.Context, a struct{}) (*ToolResult, error) { panic("boom") })
	img := &Tool{Name: "img", Description: "Image", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		Handler: func(ctx context.Context, args map[string]any) (*ToolResult, error) {
			return &ToolResult{IsError: true, Content: []ToolContent{
				{Type: "image", Data: "aGk=", MimeType: "image/png"},
				{Type: "resource_link", Name: "doc", URI: "file:///d"},
				{Type: "resource", Resource: map[string]any{"text": "inline"}},
				{Type: "resource", Resource: map[string]any{"blob": "xx"}},
				{Type: "audio"},
			}}, nil
		}}
	return NewMCPServer("demo", "2.0.0", greet, fail, panics, img), calls
}

func TestMCPServerHandshakeAndList(t *testing.T) {
	srv, _ := newTestServer()
	init := call(t, srv.Handler, "initialize", 0.0, map[string]any{"protocolVersion": "2024-11-05"})
	res := init["result"].(map[string]any)
	if res["protocolVersion"] != "2024-11-05" || res["serverInfo"].(map[string]any)["name"] != "demo" || res["capabilities"].(map[string]any)["tools"] == nil {
		t.Fatalf("%v", init)
	}
	if call(t, srv.Handler, "initialize", 1.0, map[string]any{"protocolVersion": "1999-01-01"})["result"].(map[string]any)["protocolVersion"] != mcpProtocolVersions[0] {
		t.Fatal("an unknown version gets our newest")
	}
	if call(t, srv.Handler, "notifications/initialized", nil, nil) != nil {
		t.Fatal("notifications get no reply")
	}
	if jsonRepr(call(t, srv.Handler, "ping", 2.0, nil)["result"]) != "{}" {
		t.Fatal("ping")
	}
	list := call(t, srv.Handler, "tools/list", 3.0, nil)["result"].(map[string]any)["tools"].([]any)
	if len(list) != 4 || list[0].(map[string]any)["name"] != "greet" {
		t.Fatalf("tools keep their order: %v", list)
	}
	g := list[0].(map[string]any)
	if jsonRepr(g["annotations"]) != `{"readOnlyHint":true}` || jsonRepr(g["_meta"]) != `{"anthropic/maxResultSizeChars":100000}` {
		t.Fatalf("annotations/_meta = %v %v", g["annotations"], g["_meta"])
	}
	if _, ok := list[1].(map[string]any)["annotations"]; ok {
		t.Fatal("no annotations unless set")
	}
	nf := call(t, srv.Handler, "resources/list", 4.0, nil)
	if nf["error"].(map[string]any)["code"] != -32601 {
		t.Fatalf("%v", nf)
	}
	if out, _ := srv.Handler.HandleMCP(context.Background(), map[string]any{"jsonrpc": "2.0", "id": 9.0, "result": map[string]any{}}); out != nil {
		t.Fatal("responses get no reply")
	}
}

func TestMCPToolCalls(t *testing.T) {
	srv, calls := newTestServer()
	res := func(name string, args map[string]any) map[string]any {
		return call(t, srv.Handler, "tools/call", 5.0, map[string]any{"name": name, "arguments": args})["result"].(map[string]any)
	}
	r := res("greet", map[string]any{"name": "Ann", "loud": true})
	if jsonRepr(r) != `{"content":[{"text":"Hello, Ann","type":"text"}],"isError":false}` || (*calls)[0] != "Ann" {
		t.Fatalf("%v", r)
	}
	for args, want := range map[string]string{
		`{}`:                          "Input validation error: 'name' is a required property",
		`{"name":3}`:                  `Input validation error: name: 3 is not of type 'string'`,
		`{"name":"a","times":1.5}`:    `Input validation error: times: 1.5 is not of type 'integer'`,
		`{"name":"a","mood":"angry"}`: `Input validation error: mood: "angry" is not one of ["happy","sad"]`,
	} {
		r := res("greet", mustJSON(t, args))
		if r["isError"] != true || r["content"].([]any)[0].(map[string]any)["text"] != want {
			t.Errorf("%s -> %v", args, r)
		}
	}
	if len(*calls) != 1 {
		t.Fatal("invalid input must not reach the handler")
	}
	for name, want := range map[string]string{"nope": "Tool 'nope' not found", "fail": "tool exploded", "panics": "boom"} {
		r := res(name, nil)
		if r["isError"] != true || r["content"].([]any)[0].(map[string]any)["text"] != want {
			t.Errorf("%s -> %v", name, r)
		}
	}
	r = res("img", nil)
	want := `{"content":[{"data":"aGk=","mimeType":"image/png","type":"image"},{"text":"doc\nfile:///d","type":"text"},{"text":"inline","type":"text"}],"isError":true}`
	if jsonRepr(r) != want {
		t.Fatalf("got  %s\nwant %s", jsonRepr(r), want)
	}
}

func TestMCPToolCallCancellation(t *testing.T) {
	started := make(chan struct{})
	slow := NewTool("slow", "Slow", func(ctx context.Context, a struct{}) (*ToolResult, error) {
		close(started)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return TextResult("finished"), nil
		}
	})
	srv := NewMCPServer("s", "", slow)
	done := make(chan map[string]any)
	go func() {
		out, _ := srv.Handler.HandleMCP(context.Background(), map[string]any{"jsonrpc": "2.0", "id": 7.0, "method": "tools/call", "params": map[string]any{"name": "slow"}})
		done <- out
	}()
	<-started
	call(t, srv.Handler, "notifications/cancelled", nil, map[string]any{"requestId": 7.0, "reason": "user"})
	select {
	case out := <-done:
		if out["error"].(map[string]any)["code"] != -32800 {
			t.Fatalf("%v", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not reach the tool")
	}
}

func TestValidateJSONSchema(t *testing.T) {
	schema := mustJSON(t, `{"type":"object","properties":{
		"a":{"type":["string","null"]},
		"n":{"type":"number","minimum":0,"maximum":10},
		"s":{"type":"string","minLength":2,"maxLength":3},
		"l":{"type":"array","items":{"type":"integer"},"minItems":1,"maxItems":2},
		"o":{"type":"object","properties":{"x":{"const":1}},"required":["x"],"additionalProperties":false},
		"u":{"anyOf":[{"type":"string"},{"type":"boolean"}]},
		"one":{"oneOf":[{"type":"integer"},{"type":"number"}]}
	}}`)
	ok := []string{`{}`, `{"a":null}`, `{"a":"x"}`, `{"n":10}`, `{"s":"ab"}`, `{"l":[1,2]}`, `{"o":{"x":1}}`, `{"u":true}`, `{"one":1.5}`}
	bad := []string{`{"a":1}`, `{"n":-1}`, `{"n":11}`, `{"s":"a"}`, `{"s":"abcd"}`, `{"l":[]}`, `{"l":[1,2,3]}`, `{"l":["x"]}`,
		`{"o":{}}`, `{"o":{"x":2}}`, `{"o":{"x":1,"y":2}}`, `{"u":1}`, `{"one":1}`}
	for _, s := range ok {
		if err := ValidateJSONSchema(mustJSON(t, s), schema); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range bad {
		if err := ValidateJSONSchema(mustJSON(t, s), schema); err == nil {
			t.Errorf("%s must fail", s)
		}
	}
	if err := ValidateJSONSchema(map[string]any{"x": 1}, nil); err != nil {
		t.Fatal("nil schema accepts anything")
	}
	if err := ValidateJSONSchema([]any{1.0}, mustJSON(t, `{"type":"object"}`)); err == nil || !strings.Contains(err.Error(), "is not of type 'object'") {
		t.Fatal(err)
	}
}

func TestPermissionUpdateWire(t *testing.T) {
	u := PermissionUpdate{Type: PermissionUpdateAddRules, Rules: []PermissionRuleValue{{ToolName: "Bash", RuleContent: String("npm test")}, {ToolName: "Read"}, {ToolName: "Edit", RuleContent: String("")}}, Behavior: "allow"}
	w, err := u.ToWire()
	if err != nil {
		t.Fatal(err)
	}
	if jsonRepr(w) != `{"behavior":"allow","destination":"session","rules":[{"ruleContent":"npm test","toolName":"Bash"},{"toolName":"Read"},{"ruleContent":"","toolName":"Edit"}],"type":"addRules"}` {
		t.Fatal(jsonRepr(w))
	}
	back := permissionUpdateFromWire(w)
	if back.Rules[1].RuleContent != nil || *back.Rules[0].RuleContent != "npm test" || back.Destination != "session" {
		t.Fatalf("%+v", back)
	}
	for _, u := range []PermissionUpdate{
		{Type: PermissionUpdateAddRules, Behavior: "allow"},
		{Type: PermissionUpdateRemoveRules, Rules: []PermissionRuleValue{}},
		{Type: PermissionUpdateSetMode},
		{Type: PermissionUpdateAddDirectories},
		{Type: "teleport"},
	} {
		if _, err := u.ToWire(); err == nil {
			t.Errorf("%+v must fail", u)
		}
	}
	w, _ = PermissionUpdate{Type: PermissionUpdateSetMode, Mode: PermissionModePlan, Destination: "userSettings"}.ToWire()
	if jsonRepr(w) != `{"destination":"userSettings","mode":"plan","type":"setMode"}` {
		t.Fatal(jsonRepr(w))
	}
	w, _ = PermissionUpdate{Type: PermissionUpdateAddDirectories, Directories: []string{"/a"}}.ToWire()
	if jsonRepr(w) != `{"destination":"session","directories":["/a"],"type":"addDirectories"}` {
		t.Fatal(jsonRepr(w))
	}
}

func TestCanUseToolShadowWarning(t *testing.T) {
	if canUseToolShadowedWarning(PermissionModeBypassPermissions, nil) == "" {
		t.Fatal("bypass shadows")
	}
	w := canUseToolShadowedWarning("", []string{"Read", "Read()", "Edit(*)", "Bash(ls:*)", "(x)", " "})
	if !strings.Contains(w, "for: Read, Edit.") {
		t.Fatalf("%q", w)
	}
	if canUseToolShadowedWarning("", []string{"Bash(git:*)"}) != "" {
		t.Fatal("narrow rules do not shadow")
	}
}

func TestErrors(t *testing.T) {
	code := 2
	pe := &ProcessError{Message: "Command failed", ExitCode: &code, Stderr: "boom"}
	if pe.Error() != "Command failed (exit code: 2)\nError output: boom" || !errors.Is(pe, ErrSDK) {
		t.Fatal(pe.Error())
	}
	nf := &CLINotFoundError{Message: "Claude Code not found at", CLIPath: "/x"}
	var ce *CLIConnectionError
	if nf.Error() != "Claude Code not found at: /x" || !errors.As(nf, &ce) || !errors.Is(nf, ErrSDK) {
		t.Fatal("CLINotFoundError must be a CLIConnectionError")
	}
	re := newResultError("msg", map[string]any{"subtype": "error_max_turns", "errors": "only", "api_error_status": "nope", "session_id": 5.0}, &code, nil)
	if re.Subtype != "error_max_turns" || len(re.Errors) != 1 || re.APIErrorStatus != nil || re.SessionID != "" || re.Error() != "msg (exit code: 2)" {
		t.Fatalf("%+v", re)
	}
	if !errors.As(re, &pe) {
		t.Fatal("ResultError must be a ProcessError")
	}
	if newResultError("m", nil, nil, nil).Data == nil {
		t.Fatal("tolerates nil data")
	}
	je := &JSONDecodeError{Line: strings.Repeat("x", 300), Err: errors.New("bad")}
	if len(je.Error()) != len("Failed to decode JSON: ")+100+3 || !errors.Is(je, ErrSDK) {
		t.Fatal(je.Error())
	}
}
