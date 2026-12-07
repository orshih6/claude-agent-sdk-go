package claude

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestUnsetEnv(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-should-not-leak")
	t.Setenv("KEEP_ME", "1")
	env := strings.Join(NewSubprocessTransport(&Options{UnsetEnv: []string{"ANTHROPIC_API_KEY"}}).buildEnv(), "\n")
	if strings.Contains(env, "ANTHROPIC_API_KEY") || !strings.Contains(env, "KEEP_ME=1") {
		t.Fatal("UnsetEnv must remove only the named inherited variables")
	}
	env = strings.Join(NewSubprocessTransport(&Options{UnsetEnv: []string{"X"}, Env: map[string]string{"X": "explicit"}}).buildEnv(), "\n")
	if !strings.Contains(env, "X=explicit") {
		t.Fatal("an explicit Env entry still applies")
	}
}

func runMock(t *testing.T, result map[string]any, exit error) *mockCLI {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, msg map[string]any) {
		m.emit(assistantMsg("thinking out loud"))
		m.emit(result)
		<-m.inputEnded
		m.finish(exit)
	}
	return m
}

func TestRunReturnsResult(t *testing.T) {
	res, err := Run(context.Background(), "hi", &Options{Transport: runMock(t, resultMsg(), nil)})
	if err != nil || res.Result != "done" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestRunNoResult(t *testing.T) {
	m := newMockCLI(t)
	m.onUser = func(m *mockCLI, msg map[string]any) { <-m.inputEnded; m.finish(nil) }
	if _, err := Run(context.Background(), "hi", &Options{Transport: m}); err == nil || !strings.Contains(err.Error(), "without a result") {
		t.Fatalf("err = %v", err)
	}
}

func errResult(text string, status float64) map[string]any {
	r := resultMsg()
	r["is_error"] = true
	r["result"] = text
	if status != 0 {
		r["api_error_status"] = status
	}
	return r
}

func TestRunErrorClassification(t *testing.T) {
	code := 1
	exit := &ProcessError{Message: "Command failed", ExitCode: &code}
	cases := []struct {
		text         string
		status       float64
		auth, limits bool
	}{
		{"Not logged in · Please run /login", 0, true, false},
		{"API Error: 401 {\"type\":\"authentication_error\"}", 401, true, false},
		{"Claude AI usage limit reached|1765000000", 0, false, true},
		{"You've hit your session limit · resets 5pm", 0, false, true},
		{"API Error: 429 rate_limit_error", 429, false, true},
		{"API Error: 500 overloaded", 500, false, false},
	}
	for _, c := range cases {
		_, err := Run(context.Background(), "hi", &Options{Transport: runMock(t, errResult(c.text, c.status), exit)})
		var re *ResultError
		if !errors.As(err, &re) {
			t.Fatalf("%q: err = %T %v", c.text, err, err)
		}
		if IsAuthError(err) != c.auth || IsUsageLimit(err) != c.limits {
			t.Errorf("%q: auth=%v limit=%v", c.text, IsAuthError(err), IsUsageLimit(err))
		}
	}
	if IsAuthError(errors.New("Not logged in")) || IsUsageLimit(nil) {
		t.Error("only ResultErrors are classified")
	}
}

func TestRunJSON(t *testing.T) {
	type answer struct {
		N    int    `json:"n"`
		Word string `json:"word"`
	}
	r := resultMsg()
	r["structured_output"] = map[string]any{"n": 4.0, "word": "four"}
	m := runMock(t, r, nil)
	var a answer
	res, err := RunJSON(context.Background(), "2+2", `{"type":"object","properties":{"n":{"type":"integer"}}}`, &a, &Options{Transport: m})
	if err != nil || a.N != 4 || a.Word != "four" || res == nil {
		t.Fatalf("a=%+v err=%v", a, err)
	}
	// the caller's options are not modified
	o := &Options{Transport: runMock(t, r, nil)}
	if _, err := RunJSON(context.Background(), "x", map[string]any{"type": "object"}, nil, o); err != nil || o.OutputFormat != nil {
		t.Fatalf("err=%v OutputFormat=%v", err, o.OutputFormat)
	}
	// fallback: the last JSON object in the text
	r2 := resultMsg()
	r2["result"] = `Here you go: {"n": 1} and finally {"n": 7, "word": "seven"}`
	a = answer{}
	if _, err := RunJSON(context.Background(), "x", SchemaFor(nil), &a, &Options{Transport: runMock(t, r2, nil)}); err != nil || a.N != 7 {
		t.Fatalf("fallback: a=%+v err=%v", a, err)
	}
	r3 := resultMsg()
	r3["result"] = "no json here"
	if _, err := RunJSON(context.Background(), "x", `{"type":"object"}`, &a, &Options{Transport: runMock(t, r3, nil)}); err == nil || !strings.Contains(err.Error(), "no structured answer") {
		t.Fatalf("err = %v", err)
	}
	r4 := resultMsg()
	r4["structured_output"] = map[string]any{"n": "not a number"}
	if _, err := RunJSON(context.Background(), "x", `{"type":"object"}`, &a, &Options{Transport: runMock(t, r4, nil)}); err == nil || !strings.Contains(err.Error(), "does not fit") {
		t.Fatalf("err = %v", err)
	}
	if _, err := RunJSON(context.Background(), "x", "not json", &a, &Options{}); err == nil {
		t.Fatal("bad schema must fail")
	}
}
