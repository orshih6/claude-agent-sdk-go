// A permission callback: decide in Go, per call, whether Claude may use a
// tool, and optionally rewrite its input.
package main

import (
	"context"
	"fmt"
	"log"
	"strings"

	claude "github.com/orshih6/claude-agent-sdk-go"
)

func main() {
	opts := &claude.Options{
		CanUseTool: func(ctx context.Context, tool string, input map[string]any, p claude.ToolPermissionContext) (claude.PermissionResult, error) {
			fmt.Printf("Permission asked: %s %v\n", tool, input)
			if path, _ := input["file_path"].(string); strings.HasPrefix(path, "/etc") {
				return &claude.PermissionDeny{Message: "System files are off limits."}, nil
			}
			return &claude.PermissionAllow{}, nil
		},
	}
	for msg, err := range claude.Query(context.Background(), "Create hello.txt containing 'hi', then try to write /etc/hello.txt.", opts) {
		if err != nil {
			log.Fatal(err)
		}
		if m, ok := msg.(*claude.AssistantMessage); ok {
			fmt.Println("Claude:", m.Text())
		}
	}
}
