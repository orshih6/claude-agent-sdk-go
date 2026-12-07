package claudetest_test

import (
	"context"
	"errors"
	"testing"
	"time"

	claude "github.com/orshih6/claude-agent-sdk-go"
	"github.com/orshih6/claude-agent-sdk-go/claudetest"
)

func TestFakeCLIRun(t *testing.T) {
	fake := claudetest.NewFakeCLI(func(p string) []map[string]any {
		return []map[string]any{claudetest.Assistant("thinking"), claudetest.Result("echo: " + p)}
	})
	res, err := claude.Run(context.Background(), "hello", &claude.Options{Transport: fake, Agents: map[string]claude.AgentDefinition{"a": {Description: "d", Prompt: "p"}}})
	if err != nil || res.Result != "echo: hello" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if got := fake.Prompts(); len(got) != 1 || got[0] != "hello" {
		t.Fatalf("prompts = %v", got)
	}
	if fake.InitializeRequest()["agents"] == nil {
		t.Fatal("initialize request not recorded")
	}
}

func TestFakeCLIStructuredAndErrors(t *testing.T) {
	var out struct{ N int }
	fake := claudetest.NewFakeCLI(func(string) []map[string]any {
		return []map[string]any{claudetest.StructuredResult(map[string]any{"N": 3})}
	})
	if _, err := claude.RunJSON(context.Background(), "x", `{"type":"object"}`, &out, &claude.Options{Transport: fake}); err != nil || out.N != 3 {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	fake = claudetest.NewFakeCLI(func(string) []map[string]any {
		return []map[string]any{claudetest.ErrorResult("Claude AI usage limit reached")}
	})
	fake.ExitError = claudetest.Exit(1)
	_, err := claude.Run(context.Background(), "x", &claude.Options{Transport: fake})
	var re *claude.ResultError
	if !errors.As(err, &re) || !claude.IsUsageLimit(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestFakeCLIClient(t *testing.T) {
	fake := claudetest.NewFakeCLI(func(p string) []map[string]any { return []map[string]any{claudetest.Result(p + "!")} })
	c := claude.NewClient(&claude.Options{Transport: fake})
	ctx := context.Background()
	if err := c.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, p := range []string{"one", "two"} {
		c.Query(ctx, p)
		for m, err := range c.ReceiveResponse(ctx) {
			if err != nil {
				t.Fatal(err)
			}
			if r, ok := m.(*claude.ResultMessage); ok && r.Result != p+"!" {
				t.Fatalf("result %q", r.Result)
			}
		}
	}
	if len(fake.Prompts()) != 2 {
		t.Fatal("prompts")
	}
}

func TestFakeCLIHoldOpen(t *testing.T) {
	fake := claudetest.NewFakeCLI(nil)
	fake.HoldOpen = true
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := claude.Run(ctx, "x", &claude.Options{Transport: fake}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
}

func TestFakeCLIHonoursHookOnFailure(t *testing.T) {
	block := map[claude.HookEvent][]claude.HookMatcher{claude.HookPreToolUse: {{Matcher: "Bash", OnFailure: "block",
		Hooks: []claude.HookCallback{func(context.Context, claude.HookInput, string, claude.HookContext) (claude.HookOutput, error) {
			return claude.HookOutput{}, nil
		}}}}}
	fake := claudetest.NewFakeCLI(func(string) []map[string]any { return []map[string]any{claudetest.Result("ok")} })
	if _, err := claude.Run(context.Background(), "x", &claude.Options{Transport: fake, Hooks: block}); err != nil {
		t.Fatalf("a current CLI honours OnFailure: %v", err)
	}
	old := claudetest.NewFakeCLI(nil)
	old.InitResponse = map[string]any{}
	if _, err := claude.Run(context.Background(), "x", &claude.Options{Transport: old, Hooks: block}); err == nil {
		t.Fatal("an old CLI must be refused")
	}
}
