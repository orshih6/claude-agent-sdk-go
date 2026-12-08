# Claude Agent SDK for Go

[![CI](https://github.com/orshih6/claude-agent-sdk-go/actions/workflows/ci.yml/badge.svg)](https://github.com/orshih6/claude-agent-sdk-go/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/orshih6/claude-agent-sdk-go.svg)](https://pkg.go.dev/github.com/orshih6/claude-agent-sdk-go)

A Go port of Anthropic's official Claude Agent SDK
([Python](https://github.com/anthropics/claude-agent-sdk-python),
[TypeScript](https://github.com/anthropics/claude-agent-sdk-typescript)).
It runs the [Claude Code](https://code.claude.com) CLI and speaks its control protocol,
so a Go program gets all of Claude Code's tools, MCP servers, subagents and sessions, plus
Go callbacks for permissions and hooks, and Go functions as in-process tools.

This is an unofficial port. It is not affiliated with or endorsed by Anthropic.

```go
for msg, err := range claude.Query(ctx, "What is 2 + 2?", nil) {
	if err != nil {
		log.Fatal(err)
	}
	if m, ok := msg.(*claude.AssistantMessage); ok {
		fmt.Println(m.Text())
	}
}
```

## Install

```bash
go get github.com/orshih6/claude-agent-sdk-go
```

Requires Go 1.23+ and the Claude Code CLI, signed in (or `ANTHROPIC_API_KEY` set):

```bash
curl -fsSL https://claude.ai/install.sh | bash
```

The package name is `claude`:

```go
import claude "github.com/orshih6/claude-agent-sdk-go"
```

The only dependency outside the standard library is `golang.org/x/text`.

## Query: one-shot

`Query` sends a prompt and yields every message of the run as an
`iter.Seq2[Message, error]`. Breaking out of the loop stops the run and the CLI.

```go
opts := &claude.Options{
	SystemPrompt:   claude.SystemPromptText("You are a careful Go reviewer."),
	AllowedTools:   []string{"Read", "Grep"},
	PermissionMode: claude.PermissionModeAcceptEdits,
	Cwd:            "/path/to/project",
	MaxTurns:       5,
}
for msg, err := range claude.Query(ctx, "Review main.go", opts) {
	...
}
```

`QueryStream` takes prompts from a channel instead (`claude.UserPrompt("...")`).

For one-shot calls that only need the outcome, `Run` returns the final `ResultMessage`, and
`RunJSON` decodes a schema-checked JSON answer into a Go value:

```go
var out struct{ Capital string `json:"capital"` }
_, err := claude.RunJSON(ctx, "Capital of Mongolia?", schema, &out, &claude.Options{
	Tools:     []string{},                    // no tools: a plain completion
	UnsetEnv:  []string{"ANTHROPIC_API_KEY"}, // bill the signed-in subscription
	// Optional: sign in with a `claude setup-token` token kept in a file
	// (useful under launchd or cron, where no shell exports one).
	OAuthTokenFile: claude.DefaultOAuthTokenFile,
})
if claude.IsUsageLimit(err) { /* back off */ }
if claude.IsAuthError(err)  { /* someone must sign in again */ }
```

## Client: a conversation

```go
c := claude.NewClient(&claude.Options{})
if err := c.Connect(ctx); err != nil { ... }
defer c.Close()

c.Query(ctx, "Pick a random animal.")
for msg, err := range c.ReceiveResponse(ctx) { ... } // up to and including the ResultMessage

c.Query(ctx, "How many legs does it have?")        // same conversation
for msg, err := range c.ReceiveResponse(ctx) { ... }
```

While connected: `Interrupt`, `SetModel`, `SetPermissionMode`, `RewindFiles`,
`MCPStatus`, `ReconnectMCPServer`, `ToggleMCPServer`, `StopTask`,
`ContextUsage` and `ServerInfo`. A Client is safe for concurrent use: one goroutine can
read messages while another sends prompts or interrupts.

## Messages

Switch on the concrete type: `*AssistantMessage` (content blocks `*TextBlock`,
`*ThinkingBlock`, `*ToolUseBlock`, ...), `*UserMessage`, `*SystemMessage` (and its task and hook forms),
`*ResultMessage` (cost, usage, `Result`, `StructuredOutput`), `*StreamEvent`
(with `IncludePartialMessages`), `*RateLimitEvent`, `*ConversationResetMessage`.
Message types this version does not know are skipped, so a newer CLI does not
break your program.

## Tools in your program (in-process MCP)

```go
type AddArgs struct {
	A float64 `json:"a" description:"first number"`
	B float64 `json:"b"`
}
add := claude.NewTool("add", "Add two numbers", func(ctx context.Context, a AddArgs) (*claude.ToolResult, error) {
	return claude.TextResult(fmt.Sprint(a.A + a.B)), nil
})
opts := &claude.Options{
	MCPServers:   map[string]claude.MCPServerConfig{"calc": claude.NewMCPServer("calc", "1.0.0", add)},
	AllowedTools: []string{"mcp__calc__add"},
}
```

The input schema is derived from the struct. A field is required unless it is a
pointer or tagged `omitempty`. Arguments are validated before your handler runs.
Invalid input, unknown tools, returned errors and panics all reach Claude as error results.
If Claude Code cancels the call, the handler's `ctx` is cancelled. External servers work too:
`MCPStdioServer`, `MCPHTTPServer`, `MCPSSEServer`.

## Permissions

```go
opts.CanUseTool = func(ctx context.Context, tool string, input map[string]any, p claude.ToolPermissionContext) (claude.PermissionResult, error) {
	if tool == "Bash" && strings.Contains(input["command"].(string), "rm -rf") {
		return &claude.PermissionDeny{Message: "not here"}, nil
	}
	return &claude.PermissionAllow{}, nil
}
```

`CanUseTool` is asked only when Claude Code's rules say "ask". Calls already allowed by
`AllowedTools`, `PermissionMode` or settings never reach it, and the SDK logs a warning
when your options shadow it. To see every call, use a `PreToolUse` hook.

## Hooks

```go
opts.Hooks = map[claude.HookEvent][]claude.HookMatcher{
	claude.HookPreToolUse: {{Matcher: "Bash", Hooks: []claude.HookCallback{
		func(ctx context.Context, in claude.HookInput, toolUseID string, _ claude.HookContext) (claude.HookOutput, error) {
			return claude.HookOutput{HookSpecificOutput: &claude.PreToolUseHookOutput{
				HookEventName: "PreToolUse", PermissionDecision: "deny", PermissionDecisionReason: "no shell today",
			}}, nil
		},
	}}},
}
```

## Sessions

Read and manage Claude Code's saved conversations (`~/.claude/projects`):

```go
for _, s := range claude.ListSessions(claude.ListSessionsOptions{Directory: "/path/to/project", Limit: 20}) {
	fmt.Println(s.SessionID, s.Summary)
}
msgs := claude.GetSessionMessages(sessionID, "/path/to/project", 0, 0)
claude.RenameSession(sessionID, "Refactor auth", "")
fork, _ := claude.ForkSession(sessionID, claude.ForkOptions{UpToMessageID: msgUUID})
```

Also: `GetSessionInfo`, `TagSession`, `DeleteSession`, `ListSubagents`, `GetSubagentMessages`.

## Session stores

`Options.SessionStore` mirrors every transcript line to your storage (Postgres, Redis, S3, ...),
and `Resume` can then load a session from the store on a machine that never saw it. Implement
`Append` and `Load`; `ListSessions`, `ListSessionSummaries`, `Delete` and `ListSubkeys` are
optional interfaces. `NewInMemorySessionStore` is the reference implementation, and
`claudetest.RunSessionStoreConformance(t, makeStore)` checks your store against the 14
contracts. The `*FromStore` / `*ViaStore` functions and `ImportSessionToStore` work on stores.

## More

- Structured output: `OutputFormat: {"type": "json_schema", "schema": ...}` gives
  `ResultMessage.StructuredOutput`. `claude.SchemaFor(reflect.TypeOf(T{}))` builds a schema from a struct.
- Subagents: `Agents: map[string]claude.AgentDefinition{...}`.
- Sessions: `Resume`, `ContinueConversation`, `ForkSession`, `ResumeSessionAt`, `SessionID`.
- Isolation: `SettingSources: []claude.SettingSource{}` loads no settings files. Use it when
  `Cwd` may be untrusted, because project settings can run hooks.
- Errors work with `errors.As`/`errors.Is`: `*CLINotFoundError`, `*CLIConnectionError`,
  `*ProcessError`, `*ResultError` (carries the failing result: subtype, terminal reason,
  API status), `*JSONDecodeError`, `*MessageParseError`, `*ControlError`; all match `claude.ErrSDK`.
- Custom transport: `Options.Transport` (e.g. to run Claude Code somewhere else).
- TypeScript-SDK extras: MCP elicitation (`OnElicitation`), host dialogs (`OnUserDialog`),
  `SetMCPServers` mid-session, `SetMaxThinkingTokens`, `ApplyFlagSettings`, `ReadFile`,
  `PermissionPrompts: "none"`, `PersistSession`, `Title`, all 35 hook events, and more.

Runnable programs are in [`examples/`](examples/).

## How it is tested

The test suite follows the official SDK's three layers:

1. **Unit tests** with a scriptable mock transport, including ports of the official
   session, store, resume and mirroring test files. They cover the control protocol
   (initialize, permissions, hooks, MCP, cancellation, the rules for when stdin may close),
   message parsing, CLI flag building, schema validation and errors.
2. **Subprocess tests against a fake CLI.** The test binary re-runs itself as `claude` and plays
   scripted scenarios: line framing across chunks, oversized lines, crashes and exit codes,
   startup failures, stderr, a grandchild process holding stdout open, and SIGTERM→SIGKILL
   escalation on close.
3. **End-to-end tests against the real Claude Code CLI** (`e2e/`, build tag `e2e`), ported
   from the official `e2e-tests/`. They make real model calls:

```bash
go test -race ./...                      # 1 and 2: no network, no cost
go test -tags e2e -v -timeout 45m ./e2e/ # 3: needs a signed-in claude CLI
```

## Differences from the official SDKs

See [PARITY.md](PARITY.md): what is ported, what is not yet, and where Go differs on purpose.

## License

MIT
