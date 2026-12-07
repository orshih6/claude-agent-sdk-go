// In-process tools: a Go function becomes a tool Claude can call, served by
// an MCP server that runs inside this program (no subprocess).
package main

import (
	"context"
	"fmt"
	"log"

	claude "github.com/orshih6/claude-agent-sdk-go"
)

type addArgs struct {
	A float64 `json:"a" description:"first number"`
	B float64 `json:"b" description:"second number"`
}

func main() {
	add := claude.NewTool("add", "Add two numbers", func(ctx context.Context, a addArgs) (*claude.ToolResult, error) {
		return claude.TextResult(fmt.Sprint(a.A + a.B)), nil
	})
	calc := claude.NewMCPServer("calc", "1.0.0", add)

	opts := &claude.Options{
		MCPServers:   map[string]claude.MCPServerConfig{"calc": calc},
		AllowedTools: []string{"mcp__calc__add"}, // tools are named mcp__<server>__<tool>
	}
	for msg, err := range claude.Query(context.Background(), "Use the add tool to compute 1234.5 + 8765.5.", opts) {
		if err != nil {
			log.Fatal(err)
		}
		switch m := msg.(type) {
		case *claude.AssistantMessage:
			for _, b := range m.Content {
				switch b := b.(type) {
				case *claude.TextBlock:
					fmt.Println("Claude:", b.Text)
				case *claude.ToolUseBlock:
					fmt.Printf("Tool call: %s %v\n", b.Name, b.Input)
				}
			}
		case *claude.ResultMessage:
			fmt.Println("Done in", m.NumTurns, "turns")
		}
	}
}
