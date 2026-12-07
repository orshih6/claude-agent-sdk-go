# Parity with the official SDKs

Reference: `anthropics/claude-agent-sdk-python` at commit `6a1d71e` (2026-12-04).
The TypeScript SDK's repository ships compiled code only; the Python SDK is the
source this port follows, file by file.

## Ported

| Python | Go |
|---|---|
| `query()` | `Query`, `QueryStream` |
| `ClaudeSDKClient` (`connect`, `query`, `receive_messages`, `receive_response`, `interrupt`, `set_permission_mode`, `set_model`, `rewind_files`, `reconnect_mcp_server`, `toggle_mcp_server`, `stop_task`, `get_mcp_status`, `get_context_usage`, `get_server_info`, `disconnect`) | `Client` with the same methods |
| `ClaudeAgentOptions` (every field except those listed below) | `Options` |
| `Transport`, `SubprocessCLITransport` (command line, env, Windows batch-file and metacharacter refusal, settings + sandbox merge, skills validation, version warnings, line framing, buffer limit, stderr lines, close escalation) | `Transport`, `SubprocessTransport` |
| `_internal/query.py` control protocol: initialize (hooks, agents, skills, `excludeDynamicSections`, `systemPromptSnapshot`, `forwardSubagentText`, `on_failure` checks), `can_use_tool`, `hook_callback`, `mcp_message`, `control_cancel_request`, run-end logic (session state, in-flight agent tasks, the `CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS` ceiling), `ResultError` for error results | `session` |
| `message_parser.py`, every message and content block type | `ParseMessage` and the message types |
| `create_sdk_mcp_server`, `tool`, `SdkMcpTool`, `ToolAnnotations` (`maxResultSizeChars` in `_meta`), argument validation, content conversion | `NewMCPServer`, `NewTool`, `Tool`, `ToolAnnotations`, `ValidateJSONSchema` |
| Errors | `CLIConnectionError`, `CLINotFoundError`, `ProcessError`, `ResultError`, `JSONDecodeError`, `MessageParseError` (+ `ControlError`, `ErrSDK`) |
| `PermissionUpdate.to_dict/from_dict`, the `can_use_tool` shadowing warning | `PermissionUpdate.ToWire`, logged with `Options.Logger` |

## Not ported yet

- Session helpers: `list_sessions`, `get_session_info`, `get_session_messages`,
  `list_subagents`, `get_subagent_messages`, `rename_session`, `tag_session`,
  `delete_session`, `fork_session`.
- Session stores: `SessionStore`, `InMemorySessionStore`, transcript mirroring
  (`--session-mirror`), the `*_from_store` / `*_via_store` functions and the
  conformance suite. `transcript_mirror` frames are dropped, never surfaced.
- OpenTelemetry trace-context propagation to the CLI.
- `ClaudeAgentOptions.user` (run the CLI as another OS user).
- The bundled CLI: the Python wheel ships a `claude` binary. This module finds
  the installed one instead (`PATH`, then the usual install locations).
- Requests an in-process MCP server sends to the client (sampling,
  elicitation, roots). The Python SDK does not forward them either.

## Go-specific choices

- Iteration is `iter.Seq2[Message, error]`, so an error can never be dropped
  silently. Breaking out of the loop stops the run and the CLI.
- Callbacks take a `context.Context`, which is cancelled when Claude Code
  cancels the request (`control_cancel_request`). The Python SDK passes a
  placeholder `signal: None`.
- `Options.MaxBufferSize` defaults to 32 MiB, growing on demand. The official
  SDKs default to 1 MiB, which a Read of an image or PDF can exceed.
- After the CLI exits, a process it started (an MCP server, a background
  shell) can keep stdout open. The reader stops waiting 2 s after exit, once
  buffered output is drained, instead of blocking forever.
- If the CLI exits while a control request waits, the request fails at once
  instead of waiting for its timeout.
- `CLAUDE_CODE_ENTRYPOINT` is `sdk-go` (the official SDKs send `sdk-py` and
  `sdk-ts`). `Options.Env` can override it.
- In-process MCP tools are served by a small built-in JSON-RPC server rather
  than an MCP library, which keeps the module free of dependencies. Implement
  `MCPHandler` to serve resources or prompts too.
- `ExtraArgs` values are strings; an empty value means a bare flag (Python
  uses `None` for that).
- Optional scalars use pointers (`MaxBudgetUSD *float64`, `ResumeDropsTurn
  *string`, ...), with `claude.Float`, `claude.String`, `claude.Bool` and
  `claude.Int` helpers.
