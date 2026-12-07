// Package claude is a Go SDK for building agents with Claude Code: a port of
// Anthropic's official Claude Agent SDK for Python and TypeScript.
//
// It runs the Claude Code CLI as a subprocess and speaks its stream-json
// control protocol, so a Go program gets everything Claude Code can do
// (its tools, MCP servers, subagents, skills, sessions) plus Go callbacks
// for permissions and hooks, and Go functions as in-process MCP tools.
//
// One-shot:
//
//	for msg, err := range claude.Query(ctx, "What is 2+2?", nil) {
//		if err != nil { log.Fatal(err) }
//		if r, ok := msg.(*claude.ResultMessage); ok { fmt.Println(r.Result) }
//	}
//
// Interactive: see Client. In-process tools: see NewTool and NewMCPServer.
// Permissions: Options.CanUseTool. Hooks: Options.Hooks.
//
// The Claude Code CLI must be installed (curl -fsSL https://claude.ai/install.sh | bash)
// and signed in, or ANTHROPIC_API_KEY set.
package claude
