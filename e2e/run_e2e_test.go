//go:build e2e

package e2e

import (
	"strings"
	"testing"
	"time"

	claude "github.com/orshih6/claude-agent-sdk-go"
)

func TestRunAndRunJSON(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-invalid-key-that-must-not-be-used")
	o := opts(t, &claude.Options{Tools: []string{}, StrictMCPConfig: true, PersistSession: claude.Bool(false), UnsetEnv: []string{"ANTHROPIC_API_KEY"}})
	res, err := claude.Run(ctxFor(t, 2*time.Minute), "Reply with exactly: pong", o)
	if err != nil || !strings.Contains(strings.ToLower(res.Result), "pong") {
		t.Fatalf("Run = %+v, %v (an exported bad key must be ignored with UnsetEnv)", res, err)
	}
	var out struct {
		Capital string `json:"capital"`
		Country string `json:"country"`
	}
	schema := `{"type":"object","properties":{"capital":{"type":"string"},"country":{"type":"string"}},"required":["capital","country"]}`
	if _, err := claude.RunJSON(ctxFor(t, 2*time.Minute), "What is the capital of Mongolia?", schema, &out, o); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Capital, "Ulaanbaatar") && !strings.Contains(out.Capital, "Ulan Bator") {
		t.Fatalf("out = %+v", out)
	}
	// Without UnsetEnv the bad key is used and the run fails as an auth error.
	bad := opts(t, &claude.Options{Tools: []string{}, StrictMCPConfig: true, PersistSession: claude.Bool(false), MaxTurns: 1})
	_, err = claude.Run(ctxFor(t, 2*time.Minute), "Reply with exactly: pong", bad)
	if err == nil {
		t.Skip("the CLI ignored the exported key (subscription login wins on this machine)")
	}
	if !claude.IsAuthError(err) {
		t.Fatalf("want an auth error, got %v", err)
	}
}
