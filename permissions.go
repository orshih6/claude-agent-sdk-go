package claude

import (
	"context"
	"fmt"
	"strings"
)

// CanUseToolFunc decides whether Claude may run a tool call. It replaces the
// interactive permission prompt. Return *PermissionAllow or *PermissionDeny.
// An error is reported to Claude Code as a failed permission request.
//
// ctx is cancelled if Claude Code abandons the request.
type CanUseToolFunc func(ctx context.Context, toolName string, input map[string]any, pctx ToolPermissionContext) (PermissionResult, error)

// ToolPermissionContext carries what Claude Code knows about a permission
// request.
type ToolPermissionContext struct {
	// Suggestions are permission updates Claude Code proposes (e.g. "always
	// allow this command"); return some of them in PermissionAllow to apply.
	Suggestions []PermissionUpdate
	// ToolUseID identifies this tool call within the assistant message.
	ToolUseID string
	// AgentID is the subagent's ID when the call comes from a subagent.
	AgentID string
	// BlockedPath is the file path that triggered the request, if any.
	BlockedPath string
	// DecisionReason explains why the request was raised, e.g. the reason a
	// PreToolUse hook gave with permissionDecision "ask".
	DecisionReason string
	// Title is the full prompt sentence ("Claude wants to read foo.txt").
	Title string
	// DisplayName is a short noun phrase for the action ("Read file").
	DisplayName string
	// Description is a human-readable subtitle for a permission UI.
	Description string
	// Raw is the whole request, including fields this type does not model
	// (mcp_server, matched_ask_rule, decision_reason_type, ...).
	Raw map[string]any
}

// PermissionResult is *PermissionAllow or *PermissionDeny.
type PermissionResult interface{ isPermissionResult() }

// PermissionAllow lets the tool call run.
type PermissionAllow struct {
	// UpdatedInput replaces the tool's input; nil keeps the original.
	UpdatedInput map[string]any
	// UpdatedPermissions are applied together with this decision. If any of
	// them is invalid none are sent (a warning is logged) and the call is
	// still allowed.
	UpdatedPermissions []PermissionUpdate
}

// PermissionDeny refuses the tool call.
type PermissionDeny struct {
	// Message tells Claude why.
	Message string
	// Interrupt stops the whole turn, not just this call.
	Interrupt bool
}

func (*PermissionAllow) isPermissionResult() {}
func (*PermissionDeny) isPermissionResult()  {}

// Permission update types.
const (
	PermissionUpdateAddRules          = "addRules"
	PermissionUpdateReplaceRules      = "replaceRules"
	PermissionUpdateRemoveRules       = "removeRules"
	PermissionUpdateSetMode           = "setMode"
	PermissionUpdateAddDirectories    = "addDirectories"
	PermissionUpdateRemoveDirectories = "removeDirectories"
)

// PermissionRuleValue is one permission rule.
type PermissionRuleValue struct {
	ToolName string
	// RuleContent is what the rule matches within the tool ("npm test" for
	// Bash). nil (or "") makes a rule for every use of the tool.
	RuleContent *string
}

// PermissionUpdate changes permission rules, mode or directories.
type PermissionUpdate struct {
	Type        string // one of the PermissionUpdate* constants
	Rules       []PermissionRuleValue
	Behavior    string // "allow", "deny" or "ask"
	Mode        PermissionMode
	Directories []string
	// Destination is "session" (default when empty), "localSettings",
	// "projectSettings" or "userSettings".
	Destination string
}

// ToWire converts the update to the control protocol format. It returns an
// error when a field the type needs is missing, because Claude Code would
// reject the update (and every other update sent with it).
func (u PermissionUpdate) ToWire() (map[string]any, error) {
	dest := u.Destination
	if dest == "" {
		dest = "session"
	}
	out := map[string]any{"type": u.Type, "destination": dest}
	switch u.Type {
	case PermissionUpdateAddRules, PermissionUpdateReplaceRules, PermissionUpdateRemoveRules:
		if u.Rules == nil {
			return nil, fmt.Errorf("PermissionUpdate(type=%q) has no rules. Set Rules to a list of PermissionRuleValue", u.Type)
		}
		if u.Behavior == "" {
			return nil, fmt.Errorf("PermissionUpdate(type=%q) has no behavior. Set Behavior to \"allow\", \"deny\" or \"ask\"", u.Type)
		}
		rules := make([]any, 0, len(u.Rules))
		for _, r := range u.Rules {
			w := map[string]any{"toolName": r.ToolName}
			if r.RuleContent != nil {
				w["ruleContent"] = *r.RuleContent
			}
			rules = append(rules, w)
		}
		out["rules"] = rules
		out["behavior"] = u.Behavior
	case PermissionUpdateSetMode:
		if u.Mode == "" {
			return nil, fmt.Errorf("PermissionUpdate(type=\"setMode\") has no mode. Set Mode to a permission mode such as \"acceptEdits\"")
		}
		out["mode"] = string(u.Mode)
	case PermissionUpdateAddDirectories, PermissionUpdateRemoveDirectories:
		if u.Directories == nil {
			return nil, fmt.Errorf("PermissionUpdate(type=%q) has no directories. Set Directories to a list of paths", u.Type)
		}
		dirs := make([]any, len(u.Directories))
		for i, d := range u.Directories {
			dirs[i] = d
		}
		out["directories"] = dirs
	default:
		return nil, fmt.Errorf("PermissionUpdate has type %q, which this version of the SDK cannot send. Use one of addRules, replaceRules, removeRules, setMode, addDirectories or removeDirectories, or upgrade the SDK if this update came from Claude Code", u.Type)
	}
	return out, nil
}

// permissionUpdateFromWire is the inverse of ToWire.
func permissionUpdateFromWire(data map[string]any) PermissionUpdate {
	u := PermissionUpdate{}
	u.Type, _ = data["type"].(string)
	u.Behavior, _ = data["behavior"].(string)
	if m, ok := data["mode"].(string); ok {
		u.Mode = PermissionMode(m)
	}
	u.Destination, _ = data["destination"].(string)
	if rules, ok := data["rules"].([]any); ok {
		u.Rules = []PermissionRuleValue{}
		for _, r := range rules {
			rm, _ := r.(map[string]any)
			v := PermissionRuleValue{}
			v.ToolName, _ = rm["toolName"].(string)
			if c, ok := rm["ruleContent"].(string); ok {
				v.RuleContent = &c
			}
			u.Rules = append(u.Rules, v)
		}
	}
	if dirs, ok := data["directories"].([]any); ok {
		u.Directories = []string{}
		for _, d := range dirs {
			if s, ok := d.(string); ok {
				u.Directories = append(u.Directories, s)
			}
		}
	}
	return u
}

// wholeToolAllowed returns the tool an AllowedTools entry allows outright
// ("Read", "Read()", "Read(*)"), or "" for a narrower or malformed entry.
func wholeToolAllowed(entry string) string {
	if strings.TrimSpace(entry) == "" {
		return ""
	}
	open := strings.Index(entry, "(")
	if open == -1 {
		return entry
	}
	if open == 0 || !strings.HasSuffix(entry, ")") {
		return ""
	}
	spec := entry[open+1 : len(entry)-1]
	if spec == "" || spec == "*" {
		return entry[:open]
	}
	return ""
}

// canUseToolShadowedWarning returns the warning for options where some tool
// calls are approved before CanUseTool runs, or "".
func canUseToolShadowedWarning(mode PermissionMode, allowed []string) string {
	if mode == PermissionModeBypassPermissions {
		return "CanUseTool will not be invoked: permission mode 'bypassPermissions' auto-approves every tool call (except explicit deny rules) before the callback is consulted. To gate every tool call, use a PreToolUse hook instead."
	}
	var shadowed []string
	seen := map[string]bool{}
	for _, e := range allowed {
		if t := wholeToolAllowed(e); t != "" && !seen[t] {
			seen[t] = true
			shadowed = append(shadowed, t)
		}
	}
	if len(shadowed) == 0 {
		return ""
	}
	return "CanUseTool will not be invoked for: " + strings.Join(shadowed, ", ") +
		". An AllowedTools entry that allows a whole tool auto-approves it before the callback is consulted. To gate every tool call, use a PreToolUse hook; or narrow the entry so calls fall through to CanUseTool. Allow rules from settings files can also shadow the callback but are not visible here."
}

// configureCanUseTool validates CanUseTool and routes permission prompts over
// the control protocol ("stdio"), as both official SDKs do.
func configureCanUseTool(o *Options) (*Options, error) {
	if len(o.SupportedDialogKinds) > 0 && o.OnUserDialog == nil {
		return nil, &CLIConnectionError{Message: "SupportedDialogKinds requires an OnUserDialog callback: declaring dialog kinds without a handler would park dialogs nothing can answer."}
	}
	if o.CanUseTool == nil {
		return o, nil
	}
	if o.PermissionPromptToolName != "" {
		return nil, &CLIConnectionError{Message: "CanUseTool callback cannot be used with PermissionPromptToolName. Please use one or the other."}
	}
	allowed := o.AllowedTools
	if o.AllSkills && !contains(allowed, "Skill") {
		allowed = append(append([]string{}, allowed...), "Skill")
	}
	if w := canUseToolShadowedWarning(o.PermissionMode, allowed); w != "" {
		o.logger().Warn(w)
	}
	c := o.clone()
	c.PermissionPromptToolName = "stdio"
	return c, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
