package claude

import (
	"log/slog"
	"os"
	"os/exec"
)

// PermissionMode controls how Claude Code asks for permission to use tools.
type PermissionMode string

const (
	// PermissionModeDefault prompts (through CanUseTool) for dangerous tools.
	PermissionModeDefault PermissionMode = "default"
	// PermissionModeAcceptEdits auto-accepts file edits.
	PermissionModeAcceptEdits PermissionMode = "acceptEdits"
	// PermissionModePlan plans only; no tool is executed.
	PermissionModePlan PermissionMode = "plan"
	// PermissionModeBypassPermissions allows every tool (use with caution).
	PermissionModeBypassPermissions PermissionMode = "bypassPermissions"
	// PermissionModeDontAsk denies anything not pre-approved by allow rules.
	PermissionModeDontAsk PermissionMode = "dontAsk"
	// PermissionModeAuto lets a model classifier approve or deny each call.
	PermissionModeAuto PermissionMode = "auto"
)

// SettingSource names a settings layer Claude Code may load from disk.
type SettingSource string

const (
	SettingSourceUser    SettingSource = "user"    // ~/.claude/settings.json
	SettingSourceProject SettingSource = "project" // .claude/settings.json (and CLAUDE.md)
	SettingSourceLocal   SettingSource = "local"   // .claude/settings.local.json
)

// Effort levels for Options.Effort.
const (
	EffortLow    = "low"
	EffortMedium = "medium"
	EffortHigh   = "high"
	EffortXHigh  = "xhigh"
	EffortMax    = "max"
)

// ToolsPresetClaudeCode, as Options.Tools, enables every default Claude Code
// tool (the Python SDK's {"type": "preset", "preset": "claude_code"}).
var ToolsPresetClaudeCode = []string{"default"}

// SystemPrompt is one of SystemPromptText, SystemPromptPreset,
// SystemPromptCustom or SystemPromptFile.
type SystemPrompt interface{ isSystemPrompt() }

// SystemPromptText is a custom system prompt that replaces Claude Code's own.
type SystemPromptText string

// SystemPromptPreset uses Claude Code's default system prompt, optionally with
// text appended.
type SystemPromptPreset struct {
	// Append is added to the end of the preset prompt.
	Append string
	// ExcludeDynamicSections strips per-user dynamic sections (working
	// directory, auto-memory, git status) so the prompt stays cacheable across
	// users; they are re-injected into the first user message instead.
	ExcludeDynamicSections *bool
	// Snapshot keeps the prompt the session recorded on its first request
	// (true), or rebuilds it on every request (false). Unset acts as true,
	// except in bare mode. Needs Claude Code 2.1.257 or later.
	Snapshot *bool
}

// SystemPromptCustom is a custom prompt in the form that can also set Snapshot.
type SystemPromptCustom struct {
	Prompt   string
	Snapshot *bool
}

// SystemPromptFile reads the system prompt from a file.
type SystemPromptFile struct {
	Path string
}

func (SystemPromptText) isSystemPrompt()   {}
func (SystemPromptPreset) isSystemPrompt() {}
func (SystemPromptCustom) isSystemPrompt() {}
func (SystemPromptFile) isSystemPrompt()   {}

// AgentDefinition defines a subagent that Claude can call through the Agent
// tool. Field names follow the wire format sent to Claude Code.
type AgentDefinition struct {
	Description     string   `json:"description"`
	Prompt          string   `json:"prompt"`
	Tools           []string `json:"tools,omitempty"`
	DisallowedTools []string `json:"disallowedTools,omitempty"`
	// Model is an alias ("sonnet", "opus", "haiku", "inherit") or a model ID.
	Model  string   `json:"model,omitempty"`
	Skills []string `json:"skills,omitempty"`
	// Memory is "user", "project" or "local".
	Memory string `json:"memory,omitempty"`
	// MCPServers: each entry is a server name (string) or an inline
	// map[string]any{name: config}.
	MCPServers     []any          `json:"mcpServers,omitempty"`
	InitialPrompt  string         `json:"initialPrompt,omitempty"`
	MaxTurns       *int           `json:"maxTurns,omitempty"`
	Background     *bool          `json:"background,omitempty"`
	Effort         any            `json:"effort,omitempty"` // an effort level string or an int
	PermissionMode PermissionMode `json:"permissionMode,omitempty"`
}

// ThinkingConfig controls extended thinking. Type is "adaptive", "enabled"
// (with BudgetTokens) or "disabled". Display is "summarized" or "omitted".
type ThinkingConfig struct {
	Type         string
	BudgetTokens int
	Display      string
}

// PluginConfig loads a plugin. Only Type "local" (a directory) is supported.
type PluginConfig struct {
	Type string `json:"type"`
	Path string `json:"path"`
	// SkipMCPDiscovery loads the plugin without its MCP servers.
	SkipMCPDiscovery bool `json:"-"`
}

// Options configures a Query or a Client. The zero value is valid.
//
// Most fields become command-line flags of the Claude Code CLI; a few
// (Agents, hooks, skills) travel in the initialize control request.
type Options struct {
	// Tools is the base set of built-in tools. nil leaves the CLI default; an
	// empty non-nil slice disables every built-in tool; ToolsPresetClaudeCode
	// enables the default set.
	Tools []string
	// AllowedTools are auto-allowed without asking for permission.
	AllowedTools []string
	// DisallowedTools are removed from the model's context.
	DisallowedTools []string
	// SystemPrompt: nil gives an empty system prompt (the SDK default, as in
	// the official SDKs); use SystemPromptPreset{} for Claude Code's own.
	SystemPrompt SystemPrompt

	// MCPServers maps server names to their configuration: MCPStdioServer,
	// MCPSSEServer, MCPHTTPServer, or an in-process server from NewMCPServer.
	MCPServers map[string]MCPServerConfig
	// MCPConfig is a path to an MCP config JSON file, or inline JSON, passed
	// as-is to --mcp-config. Used only when MCPServers is empty.
	MCPConfig string
	// StrictMCPConfig ignores every MCP configuration except MCPServers.
	StrictMCPConfig bool

	PermissionMode PermissionMode
	// PermissionPromptToolName routes permission prompts to this MCP tool.
	// Cannot be combined with CanUseTool.
	PermissionPromptToolName string
	// CanUseTool is asked whenever the CLI's permission rules evaluate to
	// "ask" for a tool call. It is not asked for calls that AllowedTools,
	// PermissionMode or settings already permit; use a PreToolUse hook to see
	// every call.
	CanUseTool CanUseToolFunc
	// Hooks run Go callbacks on Claude Code hook events.
	Hooks map[HookEvent][]HookMatcher

	// ContinueConversation continues the most recent conversation in Cwd.
	ContinueConversation bool
	// Resume loads the conversation of this session ID.
	Resume string
	// SessionID uses this UUID for the new session.
	SessionID string
	// ForkSession, with Resume, forks to a new session ID.
	ForkSession bool
	// ResumeSessionAt, with Resume, loads the conversation only up to and
	// including the message with this UUID.
	ResumeSessionAt string
	// ResumeDropsTurn, with ResumeSessionAt, is the UUID of the user prompt
	// whose turn the truncating resume discards; the CLI refuses the resume
	// if anything else would be discarded. nil leaves it unset.
	ResumeDropsTurn *string

	// MaxTurns stops the query after this many turns (0 = no limit).
	MaxTurns int
	// MaxBudgetUSD stops the query once this much has been spent.
	MaxBudgetUSD *float64
	// TaskBudget is an API-side token budget the model paces itself against.
	TaskBudget *int

	Model         string
	FallbackModel string
	// Betas enables beta features, e.g. "context-1m-2025-08-07".
	Betas []string
	// Thinking controls extended thinking; it wins over MaxThinkingTokens.
	Thinking *ThinkingConfig
	// MaxThinkingTokens is deprecated: use Thinking.
	MaxThinkingTokens *int
	// Effort is one of the Effort* constants.
	Effort string
	// OutputFormat requests structured output, e.g.
	// {"type": "json_schema", "schema": {...}}. The result arrives in
	// ResultMessage.StructuredOutput.
	OutputFormat map[string]any

	// Cwd is the working directory of the CLI (default: this process's).
	Cwd string
	// CLIPath is the claude executable (default: found on PATH).
	CLIPath string
	// Settings is a settings file path or inline JSON (--settings).
	Settings string
	// Sandbox settings, merged into Settings (see Claude Code's
	// "sandbox" settings key).
	Sandbox map[string]any
	// AddDirs are additional directories Claude may access.
	AddDirs []string
	// Env is merged over this process's environment for the CLI.
	Env map[string]string
	// BaseEnv, when non-nil, is the whole environment the CLI starts from
	// ("KEY=value" entries) instead of this process's: nothing else is
	// inherited. Use it to run the CLI with a scrubbed environment (e.g. as a
	// sandbox user that must not see your tokens). Env, UnsetEnv and the
	// SDK's own variables still apply on top.
	BaseEnv []string
	// User runs the CLI as this OS user (name or numeric uid), with that
	// user's primary group and no supplementary groups. Needs the privilege
	// to switch users (root, or CAP_SETUID/CAP_SETGID). Unix only.
	User string
	// ConfigureCommand, when set, is called with the CLI's *exec.Cmd just
	// before it starts: set SysProcAttr (credentials, a process group),
	// Cancel, WaitDelay, or keep the pointer to watch or kill the process.
	// Do not change Stdin, Stdout, Stderr or Args.
	ConfigureCommand func(cmd *exec.Cmd)
	// OnProcessStart, when set, is called with the CLI's process right after
	// it starts (e.g. to watch its memory or kill its process group later).
	OnProcessStart func(p *os.Process)
	// UnsetEnv removes inherited variables from the CLI's environment, e.g.
	// "ANTHROPIC_API_KEY" so the run bills the signed-in subscription even
	// when a key is exported in the shell. Env entries still apply.
	UnsetEnv []string
	// OAuthTokenFile is a file holding a `claude setup-token` token. When
	// set, the CLI signs in with it (as CLAUDE_CODE_OAUTH_TOKEN), unless its
	// environment already has CLAUDE_CODE_OAUTH_TOKEN or CLAUDE_CONFIG_DIR
	// (another login was chosen). A leading "~/" is the home folder. A
	// missing or empty file is ignored: the CLI's own login is used. Use
	// DefaultOAuthTokenFile for the conventional place. Read at each start,
	// so a replaced token takes effect on the next run.
	OAuthTokenFile string
	// ExtraArgs are extra CLI flags, without "--". An empty value gives a bare
	// flag ("--flag"); any other value gives "--flag value".
	ExtraArgs map[string]string
	// SettingSources selects which settings files load. nil loads the CLI
	// default (all); an empty non-nil slice loads none (isolation mode, which
	// you want when Cwd may be untrusted: project settings can run hooks).
	SettingSources []SettingSource
	// Agents defines subagents for the Agent tool.
	Agents map[string]AgentDefinition
	// Skills enables only the listed skills (nil = no SDK configuration, an
	// empty non-nil slice = none). Use AllSkills to enable every skill.
	Skills []string
	// AllSkills enables every discovered skill (the Python SDK's skills="all").
	AllSkills bool
	// Plugins to load for this session.
	Plugins []PluginConfig

	IncludePartialMessages bool // emit StreamEvent messages
	IncludeHookEvents      bool // emit HookEventMessage messages
	ForwardSubagentText    bool // forward subagents' text and thinking blocks
	// VerbatimPrompts delivers every prompt as written: no @path expansion and
	// no slash-command dispatch. Needs Claude Code 2.1.248 or later.
	VerbatimPrompts bool
	// EnableFileCheckpointing allows Client.RewindFiles.
	EnableFileCheckpointing bool
	// ClientApp identifies your app in API requests ("my-app/1.0.0").
	// nil leaves it unset; an empty string sends no identifier.
	ClientApp *string

	// MaxBufferSize bounds a single message from the CLI (default 32 MiB;
	// memory grows only as large messages arrive).
	MaxBufferSize int
	// Stderr receives the CLI's stderr, one line per call.
	Stderr func(line string)

	// Agent runs the main thread as this named agent (--agent).
	Agent string
	// PersistSession false stops Claude Code writing the session to disk
	// (nil or true: the default, persist).
	PersistSession *bool
	// Debug turns on Claude Code's debug logging; DebugFile writes it to a
	// file (and implies Debug).
	Debug     bool
	DebugFile string
	// AllowDangerouslySkipPermissions must be set with
	// PermissionModeBypassPermissions on current Claude Code versions.
	AllowDangerouslySkipPermissions bool
	// PermissionPrompts "none" denies, without asking, any call that would
	// prompt (CanUseTool is never called); "host" is the default.
	PermissionPrompts string
	// ProjectConfigRoot loads project settings, .mcp.json and .claude from
	// this absolute path instead of Cwd.
	ProjectConfigRoot string
	// ManagedSettings are policy-tier settings from the parent process.
	ManagedSettings map[string]any
	// Title names a new session.
	Title string
	// PlanModeInstructions replaces the plan-mode workflow text.
	PlanModeInstructions string
	// AppendSubagentSystemPrompt is appended to every subagent's system
	// prompt.
	AppendSubagentSystemPrompt string
	// ToolAliases maps tool names, e.g. {"Bash": "mcp__sandbox__bash"}.
	ToolAliases map[string]string
	// PromptSuggestions emits a PromptSuggestionMessage after each result.
	PromptSuggestions bool
	// AgentProgressSummaries adds periodic summaries to task progress.
	AgentProgressSummaries bool
	// PerTaskStopAffordance makes Interrupt spare background tasks.
	PerTaskStopAffordance bool
	// QuestionPreviewFormat is "markdown" or "html" for AskUserQuestion
	// previews.
	QuestionPreviewFormat string
	// OnElicitation answers MCP elicitation requests (a server asking the
	// user for input). Without it they are declined.
	OnElicitation ElicitationFunc
	// OnUserDialog renders host dialogs of the kinds in SupportedDialogKinds.
	// Without it such dialogs get no answer from this process.
	OnUserDialog UserDialogFunc
	// SupportedDialogKinds lists the dialog kinds OnUserDialog can render;
	// it requires OnUserDialog.
	SupportedDialogKinds []string

	// SessionStore mirrors every transcript line to external storage, and
	// lets Resume / ContinueConversation load a session from it when it is
	// not on this machine. Cannot be combined with EnableFileCheckpointing.
	SessionStore SessionStore
	// SessionStoreFlush is SessionStoreFlushBatched (default) or
	// SessionStoreFlushEager.
	SessionStoreFlush string
	// LoadTimeoutMS bounds each store call while resuming from the store
	// (default 60000).
	LoadTimeoutMS int

	// Transport replaces the default subprocess transport. Command-line
	// options above are not applied to a custom transport; hooks, agents and
	// the other initialize settings still are.
	Transport Transport
	// Logger receives the SDK's warnings and debug messages
	// (default: slog.Default()).
	Logger *slog.Logger
}

func (o *Options) logger() *slog.Logger {
	if o != nil && o.Logger != nil {
		return o.Logger
	}
	return slog.Default()
}

func (o *Options) loadTimeoutMS() int {
	if o.LoadTimeoutMS > 0 {
		return o.LoadTimeoutMS
	}
	return 60_000
}

// clone returns a shallow copy that is safe to modify at the top level.
func (o *Options) clone() *Options {
	if o == nil {
		return &Options{}
	}
	c := *o
	return &c
}

// String returns a pointer to s, for optional fields such as
// Options.ResumeDropsTurn and Options.ClientApp.
func String(s string) *string { return &s }

// Bool returns a pointer to b, for optional fields.
func Bool(b bool) *bool { return &b }

// Int returns a pointer to n, for optional fields.
func Int(n int) *int { return &n }

// Float returns a pointer to f, for optional fields.
func Float(f float64) *float64 { return &f }
