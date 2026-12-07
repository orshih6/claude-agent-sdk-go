package claude

import (
	"context"
	"errors"
)

// ErrNoReply, returned by CanUseTool, OnElicitation or OnUserDialog, sends
// no answer to Claude Code: another client (or Claude Code's own timeout)
// settles the request. This is the TypeScript SDK's "return null".
var ErrNoReply = errors.New("no reply")

// ElicitationRequest is an MCP server asking the user for input.
type ElicitationRequest struct {
	ServerName string
	Message    string
	// Mode is "form" (answer RequestedSchema) or "url" (the user visits URL).
	Mode            string
	URL             string
	ElicitationID   string
	RequestedSchema map[string]any
	Title           string
	DisplayName     string
	Description     string
	Raw             map[string]any
}

// ElicitationResult answers an elicitation: Action is "accept" (with
// Content), "decline" or "cancel".
type ElicitationResult struct {
	Action  string         `json:"action"`
	Content map[string]any `json:"content,omitempty"`
}

// ElicitationFunc answers MCP elicitations (Options.OnElicitation).
type ElicitationFunc func(ctx context.Context, req ElicitationRequest) (*ElicitationResult, error)

// UserDialogRequest asks the host to render a dialog of a kind listed in
// Options.SupportedDialogKinds.
type UserDialogRequest struct {
	DialogKind string
	Payload    any
	ToolUseID  string
	Raw        map[string]any
}

// UserDialogResult answers a dialog: Cancelled, or completed with Result.
type UserDialogResult struct {
	Cancelled bool
	Result    any
}

// UserDialogFunc renders host dialogs (Options.OnUserDialog).
type UserDialogFunc func(ctx context.Context, req UserDialogRequest) (*UserDialogResult, error)

func handleElicitation(ctx context.Context, f ElicitationFunc, req map[string]any) (map[string]any, error) {
	if f == nil {
		return map[string]any{"action": "decline"}, nil
	}
	r := fields(req)
	schema, _ := req["requested_schema"].(map[string]any)
	res, err := f(ctx, ElicitationRequest{
		ServerName: r.str("mcp_server_name"), Message: r.str("message"), Mode: r.str("mode"), URL: r.str("url"),
		ElicitationID: r.str("elicitation_id"), RequestedSchema: schema, Title: r.str("title"),
		DisplayName: r.str("display_name"), Description: r.str("description"), Raw: req,
	})
	if err != nil {
		return nil, err
	}
	if res == nil {
		return map[string]any{"action": "decline"}, nil
	}
	out := map[string]any{"action": res.Action}
	if res.Content != nil {
		out["content"] = res.Content
	}
	return out, nil
}

func handleUserDialog(ctx context.Context, f UserDialogFunc, req map[string]any) (map[string]any, error) {
	if f == nil {
		return nil, ErrNoReply
	}
	r := fields(req)
	res, err := f(ctx, UserDialogRequest{DialogKind: r.str("dialog_kind"), Payload: req["payload"], ToolUseID: r.str("tool_use_id"), Raw: req})
	if err != nil {
		return nil, err
	}
	if res == nil || res.Cancelled {
		return map[string]any{"behavior": "cancelled"}, nil
	}
	return map[string]any{"behavior": "completed", "result": res.Result}, nil
}
