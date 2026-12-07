// Hooks: a PreToolUse hook that blocks dangerous shell commands before they
// run, whatever the permission rules say.
package main

import (
	"context"
	"fmt"
	"log"
	"strings"

	claude "github.com/orshih6/claude-agent-sdk-go"
)

func blockDangerous(ctx context.Context, in claude.HookInput, toolUseID string, _ claude.HookContext) (claude.HookOutput, error) {
	cmd, _ := in.ToolInput["command"].(string)
	if strings.Contains(cmd, "rm -rf") {
		return claude.HookOutput{HookSpecificOutput: &claude.PreToolUseHookOutput{
			HookEventName:            "PreToolUse",
			PermissionDecision:       "deny",
			PermissionDecisionReason: "rm -rf is not allowed here",
		}}, nil
	}
	return claude.HookOutput{}, nil // no opinion
}

func main() {
	opts := &claude.Options{
		AllowedTools: []string{"Bash"},
		Hooks: map[claude.HookEvent][]claude.HookMatcher{
			claude.HookPreToolUse: {{Matcher: "Bash", Hooks: []claude.HookCallback{blockDangerous}}},
		},
	}
	for msg, err := range claude.Query(context.Background(), "Run: rm -rf /tmp/does-not-matter", opts) {
		if err != nil {
			log.Fatal(err)
		}
		if m, ok := msg.(*claude.AssistantMessage); ok {
			fmt.Println("Claude:", m.Text())
		}
	}
}
