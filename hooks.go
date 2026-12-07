package claude

import (
	"context"
	"encoding/json"
)

// HookEvent names a Claude Code hook event.
type HookEvent string

const (
	HookPreToolUse         HookEvent = "PreToolUse"
	HookPostToolUse        HookEvent = "PostToolUse"
	HookPostToolUseFailure HookEvent = "PostToolUseFailure"
	HookUserPromptSubmit   HookEvent = "UserPromptSubmit"
	HookStop               HookEvent = "Stop"
	HookSubagentStop       HookEvent = "SubagentStop"
	HookPreCompact         HookEvent = "PreCompact"
	HookNotification       HookEvent = "Notification"
	HookSubagentStart      HookEvent = "SubagentStart"
	HookPermissionRequest  HookEvent = "PermissionRequest"
	// Events the TypeScript SDK types (any event name works as a HookEvent).
	HookPostToolBatch        HookEvent = "PostToolBatch"
	HookUserPromptExpansion  HookEvent = "UserPromptExpansion"
	HookSessionStart         HookEvent = "SessionStart"
	HookSessionEnd           HookEvent = "SessionEnd"
	HookStopFailure          HookEvent = "StopFailure"
	HookInterrupt            HookEvent = "Interrupt"
	HookPostCompact          HookEvent = "PostCompact"
	HookPreModelSwitch       HookEvent = "PreModelSwitch"
	HookPostModelSwitch      HookEvent = "PostModelSwitch"
	HookPermissionDenied     HookEvent = "PermissionDenied"
	HookSetup                HookEvent = "Setup"
	HookTeammateIdle         HookEvent = "TeammateIdle"
	HookTaskCreated          HookEvent = "TaskCreated"
	HookTaskCompleted        HookEvent = "TaskCompleted"
	HookElicitation          HookEvent = "Elicitation"
	HookElicitationResult    HookEvent = "ElicitationResult"
	HookConfigChange         HookEvent = "ConfigChange"
	HookWorktreeCreate       HookEvent = "WorktreeCreate"
	HookWorktreeRemove       HookEvent = "WorktreeRemove"
	HookInstructionsLoaded   HookEvent = "InstructionsLoaded"
	HookCwdChanged           HookEvent = "CwdChanged"
	HookFileChanged          HookEvent = "FileChanged"
	HookDirectoryAdded       HookEvent = "DirectoryAdded"
	HookMessageDisplay       HookEvent = "MessageDisplay"
	HookPreSkillShellCommand HookEvent = "PreSkillShellCommand"
)

// HookEvents lists every hook event Claude Code fires, as the TypeScript
// SDK's HOOK_EVENTS.
var HookEvents = []HookEvent{
	HookPreToolUse, HookPostToolUse, HookPostToolUseFailure, HookPostToolBatch, HookNotification,
	HookUserPromptSubmit, HookUserPromptExpansion, HookSessionStart, HookSessionEnd, HookStop,
	HookStopFailure, HookInterrupt, HookSubagentStart, HookSubagentStop, HookPreCompact, HookPostCompact,
	HookPreModelSwitch, HookPostModelSwitch, HookPermissionRequest, HookPermissionDenied, HookSetup,
	HookTeammateIdle, HookTaskCreated, HookTaskCompleted, HookElicitation, HookElicitationResult,
	HookConfigChange, HookWorktreeCreate, HookWorktreeRemove, HookInstructionsLoaded, HookCwdChanged,
	HookFileChanged, HookDirectoryAdded, HookMessageDisplay, HookPreSkillShellCommand,
}

// HookCallback runs when a hook event fires. Return the zero HookOutput for
// "no opinion". ctx is cancelled if Claude Code abandons the request.
type HookCallback func(ctx context.Context, input HookInput, toolUseID string, hctx HookContext) (HookOutput, error)

// HookContext is reserved for future use (the official SDKs pass an abort
// signal here; in Go that is the ctx argument).
type HookContext struct{}

// HookMatcher registers callbacks for the tool calls (or other events) its
// Matcher selects.
type HookMatcher struct {
	// Matcher selects what the hooks run for, e.g. "Bash" or
	// "Write|MultiEdit|Edit" for PreToolUse. Empty matches everything.
	Matcher string
	Hooks   []HookCallback
	// Timeout in seconds for all hooks in this matcher (0 = CLI default, 60).
	Timeout float64
	// OnFailure is "continue" (default) or "block". With "block" a callback
	// that fails blocks the action, so a callback with no opinion must return
	// the zero HookOutput.
	OnFailure string
}

// HookInput is what Claude Code sends to a hook. Which fields are set depends
// on HookEventName; Raw holds the whole payload, including fields this SDK
// version does not model.
type HookInput struct {
	HookEventName  string         `json:"hook_event_name"`
	SessionID      string         `json:"session_id"`
	TranscriptPath string         `json:"transcript_path"`
	Cwd            string         `json:"cwd"`
	PermissionMode string         `json:"permission_mode,omitempty"`
	PromptID       string         `json:"prompt_id,omitempty"`
	Effort         *HookEffort    `json:"effort,omitempty"`
	AgentID        string         `json:"agent_id,omitempty"`
	AgentType      string         `json:"agent_type,omitempty"`
	ToolName       string         `json:"tool_name,omitempty"`
	ToolInput      map[string]any `json:"tool_input,omitempty"`
	ToolResponse   any            `json:"tool_response,omitempty"`
	ToolUseID      string         `json:"tool_use_id,omitempty"`
	DurationMS     *int64         `json:"duration_ms,omitempty"`
	// PostToolUseFailure
	Error       string `json:"error,omitempty"`
	IsInterrupt bool   `json:"is_interrupt,omitempty"`
	// UserPromptSubmit
	Prompt string `json:"prompt,omitempty"`
	// Stop, SubagentStop
	StopHookActive       bool             `json:"stop_hook_active,omitempty"`
	LastAssistantMessage string           `json:"last_assistant_message,omitempty"`
	AgentTranscriptPath  string           `json:"agent_transcript_path,omitempty"`
	BackgroundTasks      []map[string]any `json:"background_tasks,omitempty"`
	SessionCrons         []map[string]any `json:"session_crons,omitempty"`
	// PreCompact
	Trigger            string  `json:"trigger,omitempty"`
	CustomInstructions *string `json:"custom_instructions,omitempty"`
	// Notification
	Message          string `json:"message,omitempty"`
	Title            string `json:"title,omitempty"`
	NotificationType string `json:"notification_type,omitempty"`
	// PermissionRequest
	PermissionSuggestions []any `json:"permission_suggestions,omitempty"`
	// Tool hooks of MCP tools: the server ({name, source, built_in}).
	MCPServer map[string]any `json:"mcp_server,omitempty"`
	// SessionStart ("startup", "resume", "clear", "compact"), Interrupt,
	// UserPromptSubmit
	Source string `json:"source,omitempty"`
	Model  string `json:"model,omitempty"`
	// UserPromptSubmit
	SessionTitle string `json:"session_title,omitempty"`
	// SessionEnd, Interrupt
	Reason string `json:"reason,omitempty"`
	// StopFailure
	ErrorDetails any `json:"error_details,omitempty"`
	// PostCompact
	CompactSummary string `json:"compact_summary,omitempty"`
	// PostToolBatch
	ToolCalls []map[string]any `json:"tool_calls,omitempty"`

	Raw map[string]any `json:"-"`
}

// HookEffort is the reasoning effort in effect when a hook fires.
type HookEffort struct {
	Level string `json:"level"`
}

func parseHookInput(raw any) HookInput {
	in := HookInput{}
	m, _ := raw.(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	if b, err := json.Marshal(m); err == nil {
		_ = json.Unmarshal(b, &in)
	}
	in.Raw = m
	return in
}

// HookOutput is what a hook returns. The zero value means "no opinion".
type HookOutput struct {
	// Continue false stops Claude after the hook (with StopReason shown).
	Continue *bool `json:"continue,omitempty"`
	// SuppressOutput hides stdout from transcript mode.
	SuppressOutput bool   `json:"suppressOutput,omitempty"`
	StopReason     string `json:"stopReason,omitempty"`
	// Decision "block" blocks the action (for PreToolUse prefer
	// PreToolUseHookOutput.PermissionDecision).
	Decision string `json:"decision,omitempty"`
	// SystemMessage is a warning shown to the user.
	SystemMessage string `json:"systemMessage,omitempty"`
	// Reason is feedback for Claude about the decision.
	Reason string `json:"reason,omitempty"`
	// HookSpecificOutput holds event-specific controls: a
	// *PreToolUseHookOutput, *PostToolUseHookOutput, ... or any value that
	// marshals to the wire shape.
	HookSpecificOutput any `json:"hookSpecificOutput,omitempty"`
	// TerminalSequence is written to the user's terminal.
	TerminalSequence string `json:"terminalSequence,omitempty"`
	// Async defers the hook; AsyncTimeout is in milliseconds.
	Async        bool `json:"async,omitempty"`
	AsyncTimeout int  `json:"asyncTimeout,omitempty"`
}

// PreToolUseHookOutput is HookOutput.HookSpecificOutput for PreToolUse.
type PreToolUseHookOutput struct {
	HookEventName string `json:"hookEventName"` // set to "PreToolUse"
	// PermissionDecision is "allow", "deny", "ask" or "defer".
	PermissionDecision       string         `json:"permissionDecision,omitempty"`
	PermissionDecisionReason string         `json:"permissionDecisionReason,omitempty"`
	UpdatedInput             map[string]any `json:"updatedInput,omitempty"`
	AdditionalContext        string         `json:"additionalContext,omitempty"`
}

// PostToolUseHookOutput is HookOutput.HookSpecificOutput for PostToolUse.
type PostToolUseHookOutput struct {
	HookEventName        string `json:"hookEventName"` // set to "PostToolUse"
	AdditionalContext    string `json:"additionalContext,omitempty"`
	UpdatedMCPToolOutput any    `json:"updatedMCPToolOutput,omitempty"`
	// UpdatedToolOutput replaces any tool's output (TypeScript SDK).
	UpdatedToolOutput any `json:"updatedToolOutput,omitempty"`
}

// UserPromptSubmitHookOutput is HookOutput.HookSpecificOutput for
// UserPromptSubmit.
type UserPromptSubmitHookOutput struct {
	HookEventName          string `json:"hookEventName"` // set to "UserPromptSubmit"
	AdditionalContext      string `json:"additionalContext,omitempty"`
	SessionTitle           string `json:"sessionTitle,omitempty"`
	SuppressOriginalPrompt bool   `json:"suppressOriginalPrompt,omitempty"`
}

// SessionStartHookOutput is HookOutput.HookSpecificOutput for SessionStart.
type SessionStartHookOutput struct {
	HookEventName      string   `json:"hookEventName"` // set to "SessionStart"
	AdditionalContext  string   `json:"additionalContext,omitempty"`
	InitialUserMessage string   `json:"initialUserMessage,omitempty"`
	SessionTitle       string   `json:"sessionTitle,omitempty"`
	WatchPaths         []string `json:"watchPaths,omitempty"`
	ReloadSkills       bool     `json:"reloadSkills,omitempty"`
}

// PermissionRequestHookOutput is HookOutput.HookSpecificOutput for
// PermissionRequest. Decision is e.g. {"behavior": "allow"} or
// {"behavior": "deny", "message": "..."}.
type PermissionRequestHookOutput struct {
	HookEventName string         `json:"hookEventName"` // set to "PermissionRequest"
	Decision      map[string]any `json:"decision,omitempty"`
}

// PermissionDeniedHookOutput is HookOutput.HookSpecificOutput for
// PermissionDenied: Retry lets the model try the call again.
type PermissionDeniedHookOutput struct {
	HookEventName string `json:"hookEventName"` // set to "PermissionDenied"
	Retry         bool   `json:"retry,omitempty"`
}

// hookOutputToWire renders a HookOutput as the JSON object Claude Code reads.
func hookOutputToWire(out HookOutput) (map[string]any, error) {
	b, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	m := map[string]any{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}
