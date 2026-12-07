package claude

// Message types the TypeScript SDK models and the Python SDK does not.

// ToolProgressMessage reports a running tool call (elapsed time, heartbeat).
type ToolProgressMessage struct {
	ToolUseID          string
	ToolName           string
	ParentToolUseID    string
	ElapsedTimeSeconds float64
	TaskID             string
	Heartbeat          bool
	SubagentType       string
	Description        string
	UUID               string
	SessionID          string
	Raw                map[string]any
}

// ToolUseSummaryMessage summarises the tool calls that preceded it.
type ToolUseSummaryMessage struct {
	Summary             string
	PrecedingToolUseIDs []string
	UUID                string
	SessionID           string
	Raw                 map[string]any
}

// AuthStatusMessage reports an authentication in progress.
type AuthStatusMessage struct {
	IsAuthenticating bool
	Output           []string
	Error            string
	UUID             string
	SessionID        string
	Raw              map[string]any
}

// PromptSuggestionMessage suggests a next prompt (Options.PromptSuggestions).
type PromptSuggestionMessage struct {
	Suggestion string
	UUID       string
	SessionID  string
	Raw        map[string]any
}

// ActiveGoalMessage reports the session's active goal (/goal); Value is nil
// when the goal was cleared.
type ActiveGoalMessage struct {
	Value     map[string]any
	UUID      string
	SessionID string
	Raw       map[string]any
}

func (*ToolProgressMessage) isMessage()     {}
func (*ToolUseSummaryMessage) isMessage()   {}
func (*AuthStatusMessage) isMessage()       {}
func (*PromptSuggestionMessage) isMessage() {}
func (*ActiveGoalMessage) isMessage()       {}

func parseTSMessage(typ string, f fields) Message {
	switch typ {
	case "tool_progress":
		el, _ := asFloat(f["elapsed_time_seconds"])
		hb, _ := f["heartbeat"].(bool)
		return &ToolProgressMessage{ToolUseID: f.str("tool_use_id"), ToolName: f.str("tool_name"), ParentToolUseID: f.str("parent_tool_use_id"),
			ElapsedTimeSeconds: el, TaskID: f.str("task_id"), Heartbeat: hb, SubagentType: f.str("subagent_type"), Description: f.str("description"),
			UUID: f.str("uuid"), SessionID: f.str("session_id"), Raw: f}
	case "tool_use_summary":
		return &ToolUseSummaryMessage{Summary: f.str("summary"), PrecedingToolUseIDs: f.strList("preceding_tool_use_ids"), UUID: f.str("uuid"), SessionID: f.str("session_id"), Raw: f}
	case "auth_status":
		a, _ := f["isAuthenticating"].(bool)
		return &AuthStatusMessage{IsAuthenticating: a, Output: f.strList("output"), Error: f.str("error"), UUID: f.str("uuid"), SessionID: f.str("session_id"), Raw: f}
	case "prompt_suggestion":
		return &PromptSuggestionMessage{Suggestion: f.str("suggestion"), UUID: f.str("uuid"), SessionID: f.str("session_id"), Raw: f}
	case "active_goal":
		return &ActiveGoalMessage{Value: f.mapv("value"), UUID: f.str("uuid"), SessionID: f.str("session_id"), Raw: f}
	}
	return nil
}
