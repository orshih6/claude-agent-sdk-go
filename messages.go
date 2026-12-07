package claude

// Message is one message from Claude Code: *UserMessage, *AssistantMessage,
// *SystemMessage (and its specialised forms *TaskStartedMessage,
// *TaskProgressMessage, *TaskNotificationMessage, *TaskUpdatedMessage,
// *HookEventMessage), *ResultMessage, *StreamEvent, *RateLimitEvent or
// *ConversationResetMessage. Switch on the concrete type.
type Message interface{ isMessage() }

// ContentBlock is *TextBlock, *ThinkingBlock, *ToolUseBlock,
// *ToolResultBlock, *ServerToolUseBlock or *ServerToolResultBlock.
type ContentBlock interface{ isContentBlock() }

// TextBlock is text from Claude (or the user).
type TextBlock struct {
	Text string
}

// ThinkingBlock is Claude's extended thinking.
type ThinkingBlock struct {
	Thinking  string
	Signature string
}

// ToolUseBlock is a tool call.
type ToolUseBlock struct {
	ID    string
	Name  string
	Input map[string]any
}

// ToolResultBlock is the result of a tool call.
type ToolResultBlock struct {
	ToolUseID string
	// Content is a string, a []any of content blocks, or nil.
	Content any
	IsError *bool
}

// ServerToolUseBlock is a tool the API runs server-side (advisor,
// web_search, web_fetch, code_execution, ...). Name tells which.
type ServerToolUseBlock struct {
	ID    string
	Name  string
	Input map[string]any
}

// ServerToolResultBlock is the result of a server-side tool call; Content is
// the raw object from the API.
type ServerToolResultBlock struct {
	ToolUseID string
	Content   map[string]any
}

func (*TextBlock) isContentBlock()             {}
func (*ThinkingBlock) isContentBlock()         {}
func (*ToolUseBlock) isContentBlock()          {}
func (*ToolResultBlock) isContentBlock()       {}
func (*ServerToolUseBlock) isContentBlock()    {}
func (*ServerToolResultBlock) isContentBlock() {}

// UserMessage is a user turn: a prompt, or tool results.
type UserMessage struct {
	// Content holds the blocks when the message content is a list.
	Content []ContentBlock
	// Text holds the content when it is a plain string (then Content is nil).
	Text            string
	UUID            string
	ParentToolUseID string
	// ToolUseResult is the tool's structured result: usually an object,
	// sometimes a plain string.
	ToolUseResult any
	// Origin tells what started this message (see the official SDK's
	// MessageOrigin); nil when Claude Code did not attribute it. Key "kind" is
	// always present.
	Origin map[string]any
	// Raw is the whole message, including fields this type does not model
	// (timestamp, isReplay, isSynthetic, agent_id, ...).
	Raw map[string]any
}

// AssistantMessage is a message from Claude.
type AssistantMessage struct {
	Content []ContentBlock
	Model   string
	// ParentToolUseID is set on messages from a subagent: the id of the Agent
	// tool call that spawned it.
	ParentToolUseID string
	// Error is "authentication_failed", "billing_error", "rate_limit",
	// "invalid_request", "server_error" or "unknown" when the turn failed.
	Error            string
	Usage            map[string]any
	MessageID        string
	StopReason       string
	SessionID        string
	UUID             string
	UserMessageUUID  string
	UserMessageUUIDs []string
	// Raw is the whole message (request_id, timestamp, context_usage, ...).
	Raw map[string]any
}

// SystemMessage is a system message. For Subtype "init", Data is the session
// metadata (tools, model, MCP servers, claude_code_version, ...).
type SystemMessage struct {
	Subtype string
	Data    map[string]any
}

// TaskStartedMessage is emitted when a task (e.g. a subagent) starts.
type TaskStartedMessage struct {
	SystemMessage
	TaskID      string
	Description string
	UUID        string
	SessionID   string
	ToolUseID   string
	TaskType    string
}

// TaskUsage is reported on task progress and notification messages.
type TaskUsage struct {
	TotalTokens int64
	ToolUses    int64
	DurationMS  int64
}

// TaskProgressMessage is emitted while a task runs.
type TaskProgressMessage struct {
	SystemMessage
	TaskID       string
	Description  string
	Usage        TaskUsage
	UUID         string
	SessionID    string
	ToolUseID    string
	LastToolName string
}

// TaskNotificationMessage is emitted when a task completes, fails or is
// stopped. Not every finished task emits one: also watch TaskUpdatedMessage
// (see TerminalTaskStatuses).
type TaskNotificationMessage struct {
	SystemMessage
	TaskID     string
	Status     string // "completed", "failed" or "stopped"
	OutputFile string
	Summary    string
	UUID       string
	SessionID  string
	ToolUseID  string
	Usage      *TaskUsage
}

// TaskUpdatedMessage is emitted when a background task's state changes.
// Patch holds the changed fields; Status is Patch["status"] when present.
type TaskUpdatedMessage struct {
	SystemMessage
	TaskID    string
	Patch     map[string]any
	Status    string
	SessionID string
	UUID      string
}

// HookEventMessage is a hook lifecycle event, emitted when
// Options.IncludeHookEvents is set. Subtype is "hook_started" or
// "hook_response".
type HookEventMessage struct {
	SystemMessage
	HookEventName string
	SessionID     string
	UUID          string
}

// TerminalTaskStatuses are the task statuses that mean a task has finished,
// from both TaskNotificationMessage ("stopped") and TaskUpdatedMessage
// ("killed").
var TerminalTaskStatuses = map[string]bool{
	"completed": true, "failed": true, "stopped": true, "killed": true,
}

// DeferredToolUse is a tool call a PreToolUse hook deferred with
// permissionDecision "defer".
type DeferredToolUse struct {
	ID    string
	Name  string
	Input map[string]any
}

// ResultMessage ends a turn, with cost and usage.
type ResultMessage struct {
	Subtype       string // "success", "error_max_turns", "error_during_execution", ...
	DurationMS    int64
	DurationAPIMS int64
	IsError       bool
	NumTurns      int
	SessionID     string
	StopReason    string
	TotalCostUSD  *float64
	Usage         map[string]any
	Result        string
	// StructuredOutput is the parsed JSON when Options.OutputFormat was set.
	StructuredOutput any
	// ModelUsage is keyed by model, in the CLI's camelCase shape.
	ModelUsage        map[string]any
	PermissionDenials []any
	DeferredToolUse   *DeferredToolUse
	Errors            []string
	APIErrorStatus    *int
	UUID              string
	// TerminalReason is why the query loop ended ("completed", "max_turns",
	// "aborted_streaming", ...), when reported.
	TerminalReason   string
	Origin           map[string]any
	UserMessageUUID  string
	UserMessageUUIDs []string
	// Raw is the whole message (ttft_ms, fast_mode_state, ...).
	Raw map[string]any
}

// StreamEvent is a raw Anthropic API stream event, emitted when
// Options.IncludePartialMessages is set.
type StreamEvent struct {
	UUID             string
	SessionID        string
	Event            map[string]any
	ParentToolUseID  string
	UserMessageUUID  string
	UserMessageUUIDs []string
	Raw              map[string]any
}

// RateLimitInfo describes the current rate limit state.
type RateLimitInfo struct {
	Status                string // "allowed", "allowed_warning" or "rejected"
	ResetsAt              *int64
	RateLimitType         string
	Utilization           *float64
	OverageStatus         string
	OverageResetsAt       *int64
	OverageDisabledReason string
	Raw                   map[string]any
}

// RateLimitEvent is emitted when the rate limit status changes.
type RateLimitEvent struct {
	RateLimitInfo RateLimitInfo
	UUID          string
	SessionID     string
	Raw           map[string]any
}

// ConversationResetMessage is emitted when the conversation is replaced
// without ending the connection (e.g. after /clear). Running totals on later
// results start again from zero.
type ConversationResetMessage struct {
	NewConversationID string
	UUID              string
	SessionID         string
	Raw               map[string]any
}

func (*UserMessage) isMessage()              {}
func (*AssistantMessage) isMessage()         {}
func (*SystemMessage) isMessage()            {}
func (*TaskStartedMessage) isMessage()       {}
func (*TaskProgressMessage) isMessage()      {}
func (*TaskNotificationMessage) isMessage()  {}
func (*TaskUpdatedMessage) isMessage()       {}
func (*HookEventMessage) isMessage()         {}
func (*ResultMessage) isMessage()            {}
func (*StreamEvent) isMessage()              {}
func (*RateLimitEvent) isMessage()           {}
func (*ConversationResetMessage) isMessage() {}

// AsSystemMessage returns the SystemMessage part of any system message,
// including the specialised task and hook forms.
func AsSystemMessage(m Message) (*SystemMessage, bool) {
	switch v := m.(type) {
	case *SystemMessage:
		return v, true
	case *TaskStartedMessage:
		return &v.SystemMessage, true
	case *TaskProgressMessage:
		return &v.SystemMessage, true
	case *TaskNotificationMessage:
		return &v.SystemMessage, true
	case *TaskUpdatedMessage:
		return &v.SystemMessage, true
	case *HookEventMessage:
		return &v.SystemMessage, true
	case *MirrorErrorMessage:
		return &v.SystemMessage, true
	}
	return nil, false
}

// Text returns the concatenated text blocks of an assistant message.
func (m *AssistantMessage) Text() string {
	s := ""
	for _, b := range m.Content {
		if t, ok := b.(*TextBlock); ok {
			s += t.Text
		}
	}
	return s
}
