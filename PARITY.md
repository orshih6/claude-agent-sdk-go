# Parity with the official SDKs

References:
- Python: `anthropics/claude-agent-sdk-python` at commit `6a1d71e` (2026-12-04). This port
  follows it file by file, and its unit tests are ported to Go.
- TypeScript: npm `@anthropic-ai/claude-agent-sdk` **0.3.337**, audited from its type
  definitions (`sdk.d.ts`). Its repository has no source, so the TypeScript-only
  features below are implemented from the declarations and the wire names they use.

## Everything the Python SDK has

| Python | Go |
|---|---|
| `query()` | `Query`, `QueryStream` |
| `ClaudeSDKClient` (all methods) | `Client` |
| `ClaudeAgentOptions` (every field) | `Options` (`user` is `Options.User`) |
| `Transport`, `SubprocessCLITransport` | `Transport`, `SubprocessTransport` |
| Control protocol (`initialize`, `can_use_tool`, `hook_callback`, `mcp_message`, cancel requests, run-end logic, `ResultError`) | `session` |
| `message_parser.py`: every message and content block | `ParseMessage` and the message types |
| `create_sdk_mcp_server`, `tool`, `ToolAnnotations` | `NewMCPServer`, `NewTool`, `ToolAnnotations` |
| Errors | `CLIConnectionError`, `CLINotFoundError`, `ProcessError`, `ResultError`, `JSONDecodeError`, `MessageParseError` (+ `ControlError`, `ErrSDK`) |
| `list_sessions`, `get_session_info`, `get_session_messages`, `list_subagents`, `get_subagent_messages` | `ListSessions`, `GetSessionInfo`, `GetSessionMessages`, `ListSubagents`, `GetSubagentMessages` |
| `rename_session`, `tag_session`, `delete_session`, `fork_session` | `RenameSession`, `TagSession`, `DeleteSession`, `ForkSession` |
| `SessionStore` protocol, `InMemorySessionStore`, `fold_session_summary`, `project_key_for_directory`, `file_path_to_session_key` | `SessionStore` (+ the optional `SessionLister`, `SessionSummaryLister`, `SessionDeleter`, `SubkeyLister`), `InMemorySessionStore`, `FoldSessionSummary`, `ProjectKeyForDirectory`, `FilePathToSessionKey` |
| `*_from_store`, `*_via_store`, `import_session_to_store` | `ListSessionsFromStore`, `GetSessionInfoFromStore`, `GetSessionMessagesFromStore`, `ListSubagentsFromStore`, `GetSubagentMessagesFromStore`, `RenameSessionViaStore`, `TagSessionViaStore`, `DeleteSessionViaStore`, `ForkSessionViaStore`, `ImportSessionToStore` |
| Transcript mirroring (`--session-mirror`, batching, retries, `MirrorErrorMessage`), store-backed resume (temporary config dir, credentials with the refresh token removed) | `Options.SessionStore`, `SessionStoreFlush`, `LoadTimeoutMS`, `MirrorErrorMessage` |
| `claude_agent_sdk.testing.run_session_store_conformance` | `claudetest.RunSessionStoreConformance` |

## TypeScript-only features, also in Go

- Options: `Agent`, `PersistSession`, `Debug`/`DebugFile`, `AllowDangerouslySkipPermissions`,
  `PermissionPrompts`, `ProjectConfigRoot`, `ManagedSettings`, `Title`, `PlanModeInstructions`,
  `AppendSubagentSystemPrompt`, `ToolAliases`, `PromptSuggestions`, `AgentProgressSummaries`,
  `PerTaskStopAffordance`, `QuestionPreviewFormat`, `PluginConfig.SkipMCPDiscovery`.
- Requests the CLI sends: MCP elicitation (`OnElicitation`; declined without a handler) and
  host dialogs (`OnUserDialog` + `SupportedDialogKinds`; no reply without a handler).
  `ErrNoReply` from any callback sends no answer, like returning `null` in TypeScript.
  `ToolPermissionContext.Raw` exposes the extra permission fields (`mcp_server`,
  `matched_ask_rule`, ...).
- Client methods: `InterruptWithOptions` (receipt, `cancel_queued`), `RewindFilesWithResult`
  (`dry_run`), `ContextUsageDetail`, `SetMaxThinkingTokens`, `SetMCPPermissionModeOverride`,
  `ApplyFlagSettings`, `UpdateSettings`, `SetMCPServers` (including in-process servers),
  `ReadMCPResource`, `BackgroundTasks`, `ReloadPlugins`, `ReloadSkills`, `ReloadOutputStyles`,
  `ReadFile`, `SeedReadState`, `Reinitialize`, `SupportedCommands`, `SupportedModels`,
  `SupportedAgents`, `AccountInfo`, plus `Control` for any other control request.
- Messages: `ToolProgressMessage`, `ToolUseSummaryMessage`, `AuthStatusMessage`,
  `PromptSuggestionMessage`, `ActiveGoalMessage`; `keep_alive` is skipped. Every message
  carries `Raw`, so fields not modelled here (`ttft_ms`, `request_id`, `timestamp`, ...) stay
  reachable.
- Hooks: all 35 events (`HookEvents`), extra inputs (`mcp_server`, `source`, `model`, ...) and
  outputs (`SessionStartHookOutput`, `PermissionRequestHookOutput`,
  `PermissionDeniedHookOutput`, `updatedToolOutput`, `sessionTitle`, `terminalSequence`, ...).
- Tools: `Tool.SearchHint`, `Tool.AlwaysLoad` (sent in `_meta`), `SDKMCPServer.WithInstructions`.

## Not ported

- `archiveSession` / `unarchiveSession` and `listSessions({includeProgrammatic})`
  (TypeScript only). The format of the archive mark is not in the public type definitions.
- Delivering MCP servers, plugins and the system prompt inside `initialize` instead of on
  the command line (`mcpServersDelivery`, `pluginDelivery`, `--await-initialize`). The
  command line still works; this only keeps MCP `env`/`headers` out of the process list.
- `startup()` / `prewarm()` (TypeScript). `Client.Connect` without a prompt already starts the
  CLI and runs `initialize` before the first prompt.
- `spawnClaudeCodeProcess`: `Options.ConfigureCommand` (and `BaseEnv`, `User`) cover what it is
  used for; a custom `Transport` covers the rest.
- OpenTelemetry trace-context propagation.
- The bundled CLI: Python ships a `claude` binary inside its package. This module finds the
  installed one.
- Browser and bridge entry points of the TypeScript package (`browser-sdk`, `bridge`).

## Go-only additions

- `Run`, `RunJSON`, `StructuredJSON`: one-shot helpers for callers that only want the result
  or a schema-checked JSON answer (falling back to the last JSON object in the text).
- `IsAuthError`, `IsUsageLimit`: classify a failed run's `*ResultError`.
- `claudetest.FakeCLI`: a stand-in Claude Code for testing code built on the SDK.
- `Options.BaseEnv` (start from an exact environment, nothing inherited) and
  `Options.ConfigureCommand` (adjust the CLI's `exec.Cmd`: process group, credentials) and
  `Options.OnProcessStart` (the started process, to watch or kill its group).
- `Options.UnsetEnv`: remove inherited variables (e.g. `ANTHROPIC_API_KEY`, so a run bills
  the signed-in subscription).
- `Options.OAuthTokenFile` (and `DefaultOAuthTokenFile`): sign the CLI in with a
  `claude setup-token` token kept in a file, for programs started where no shell sets
  `CLAUDE_CODE_OAUTH_TOKEN` (launchd, cron). An inherited token or `CLAUDE_CONFIG_DIR` wins.

## Go-specific choices

- Iteration is `iter.Seq2[Message, error]`, so an error can never be dropped silently.
  Breaking out of the loop stops the run and the CLI.
- Callbacks take a `context.Context`, cancelled when Claude Code cancels the request.
- `Options.MaxBufferSize` defaults to 32 MiB, growing on demand (official: 1 MiB, which an
  image or PDF can exceed).
- After the CLI exits, a process it started can keep stdout open; the reader stops waiting
  2 s after exit, once buffered output is drained.
- If the CLI exits while a control request waits, the request fails at once.
- `CLAUDE_CODE_ENTRYPOINT` is `sdk-go`. `Options.Env` can override it.
- In-process MCP tools are served by a small built-in JSON-RPC server, not an MCP library.
  Implement `MCPHandler` to serve resources or prompts too.
- The only dependency is `golang.org/x/text` (Unicode normalisation of paths and tags, as
  the official SDKs do).
- Optional SessionStore methods are separate interfaces; returning `ErrNotImplemented`
  counts as not implementing one.
- Optional scalars use pointers, with the `claude.Float`, `String`, `Bool` and `Int` helpers.
