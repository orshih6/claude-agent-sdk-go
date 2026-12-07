# claude-agent-sdk-go

Go port of Anthropic's official Claude Agent SDK (Python is the reference; the
TypeScript repo ships no source). Public module `github.com/orshih6/claude-agent-sdk-go`,
package `claude`, MIT. Commits use the GitHub noreply email.

## Commands

```bash
go vet ./... && go vet -tags e2e ./...
go test -race ./...                       # unit + fake-CLI subprocess tests (no network)
go test -tags e2e -v -timeout 45m ./e2e/  # real Claude Code CLI, real model calls
```

## Invariants

- Behaviour follows `claude-agent-sdk-python` (and the TypeScript SDK's extras, from its
  `sdk.d.ts`); PARITY.md records the reference commit and npm version, what is not ported, and every deliberate Go difference. When porting a
  newer Python change, update PARITY.md with it.
- No dependencies outside the standard library except `golang.org/x/text` (pinned to a
  release that still supports Go 1.23: keep `go 1.23` in go.mod).
- Always stream-json in both directions; agents travel in `initialize`, never
  argv. Never add a `--print` path.
- Flag values go out as `--flag=value` (except where `buildCommand` comments
  say otherwise), so a value starting with `-` can never become a flag.
- Control requests from the CLI run on their own goroutine with a context that
  `control_cancel_request` cancels; never on the reader goroutine. A cancelled
  request gets no response.
- stdin stays open while hooks, `CanUseTool` or SDK MCP servers may still need
  it: see the run-end logic in `session.go` (session state, in-flight agent
  tasks, ceiling). Tests in `session_test.go` and `subprocess_test.go` pin it.
- Unknown message types are skipped, never fatal.
- e2e tests run with `SettingSources: []` so the developer's own hooks and
  plugins (which may notify or record sessions) never fire.
- The test binary is also the fake CLI (`FAKE_CLAUDE_SCENARIO`, see TestMain).
