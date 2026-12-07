package claude

import (
	"context"
	"encoding/json"
)

// Control sends any control request ("subtype" plus fields) and returns
// Claude Code's response. Use it for requests this SDK has no method for
// yet.
func (c *Client) Control(ctx context.Context, subtype string, fields map[string]any) (map[string]any, error) {
	req := map[string]any{"subtype": subtype}
	for k, v := range fields {
		req[k] = v
	}
	return c.control(ctx, req)
}

// InterruptResult is Claude Code's receipt for an interrupt.
type InterruptResult struct {
	// StillQueued lists prompts still waiting; Cancelled those removed (with
	// cancelQueued).
	StillQueued []any
	Cancelled   []any
	Raw         map[string]any
}

// InterruptWithOptions stops the current turn; cancelQueued also drops
// prompts that are queued behind it.
func (c *Client) InterruptWithOptions(ctx context.Context, cancelQueued bool) (*InterruptResult, error) {
	req := map[string]any{"subtype": "interrupt"}
	if cancelQueued {
		req["cancel_queued"] = true
	}
	resp, err := c.control(ctx, req)
	if err != nil {
		return nil, err
	}
	return &InterruptResult{StillQueued: anyList(resp["still_queued"]), Cancelled: anyList(resp["cancelled"]), Raw: resp}, nil
}

// RewindFilesResult reports what a rewind changed (or would change).
type RewindFilesResult = map[string]any

// RewindFilesWithResult rewinds tracked files to a user message, or with
// dryRun only reports what would change.
func (c *Client) RewindFilesWithResult(ctx context.Context, userMessageID string, dryRun bool) (RewindFilesResult, error) {
	req := map[string]any{"subtype": "rewind_files", "user_message_id": userMessageID}
	if dryRun {
		req["dry_run"] = true
	}
	return c.control(ctx, req)
}

// ContextUsageDetail is ContextUsage with a level of detail: "summary" or
// "full".
func (c *Client) ContextUsageDetail(ctx context.Context, detail string) (map[string]any, error) {
	return c.control(ctx, map[string]any{"subtype": "get_context_usage", "detail": detail})
}

// SetMaxThinkingTokens changes the thinking budget mid-session; nil clears
// it. display is "summarized", "omitted" or "".
func (c *Client) SetMaxThinkingTokens(ctx context.Context, tokens *int, display string) error {
	req := map[string]any{"subtype": "set_max_thinking_tokens", "max_thinking_tokens": nil}
	if tokens != nil {
		req["max_thinking_tokens"] = *tokens
	}
	if display != "" {
		req["thinking_display"] = display
	}
	_, err := c.control(ctx, req)
	return err
}

// SetMCPPermissionModeOverride sets an MCP server's permission mode
// ("default", "auto", or "" to clear). It returns Claude Code's warning, if
// any.
func (c *Client) SetMCPPermissionModeOverride(ctx context.Context, server, mode string) (string, error) {
	var m any
	if mode != "" {
		m = mode
	}
	resp, err := c.control(ctx, map[string]any{"subtype": "set_mcp_permission_mode_override", "serverName": server, "mode": m})
	if err != nil {
		return "", err
	}
	w, _ := resp["warning"].(string)
	return w, nil
}

// ApplyFlagSettings merges settings into the session's flag-settings layer.
func (c *Client) ApplyFlagSettings(ctx context.Context, settings map[string]any) error {
	_, err := c.control(ctx, map[string]any{"subtype": "apply_flag_settings", "settings": settings})
	return err
}

// UpdateSettings writes settings to "localSettings" or "userSettings".
func (c *Client) UpdateSettings(ctx context.Context, source string, settings map[string]any) error {
	_, err := c.control(ctx, map[string]any{"subtype": "update_settings", "source": source, "settings": settings})
	return err
}

// SetMCPServersResult reports what SetMCPServers changed.
type SetMCPServersResult struct {
	Added   []string
	Removed []string
	Errors  map[string]string
	Raw     map[string]any
}

// SetMCPServers replaces the session's dynamically added MCP servers (in
// process servers from NewMCPServer included). Servers from settings are
// not affected.
func (c *Client) SetMCPServers(ctx context.Context, servers map[string]MCPServerConfig) (*SetMCPServersResult, error) {
	s, err := c.session()
	if err != nil {
		return nil, err
	}
	wire := map[string]any{}
	sdk := map[string]MCPHandler{}
	for name, cfg := range servers {
		if cfg == nil {
			continue
		}
		wire[name] = cfg.mcpWire()
		if srv, ok := cfg.(*SDKMCPServer); ok && srv.Handler != nil {
			sdk[name] = srv.Handler
		}
	}
	// Register in-process servers before Claude Code connects to them.
	s.mu.Lock()
	for name, h := range sdk {
		s.cfg.sdkServers[name] = h
	}
	s.mu.Unlock()
	resp, err := s.sendControlRequest(ctx, map[string]any{"subtype": "mcp_set_servers", "servers": wire}, defaultInitializeTimeout)
	if err != nil {
		return nil, err
	}
	out := &SetMCPServersResult{Raw: resp, Errors: map[string]string{}}
	for _, v := range anyList(resp["added"]) {
		if n, ok := v.(string); ok {
			out.Added = append(out.Added, n)
		}
	}
	for _, v := range anyList(resp["removed"]) {
		if n, ok := v.(string); ok {
			out.Removed = append(out.Removed, n)
			s.mu.Lock()
			if _, keep := sdk[n]; !keep {
				delete(s.cfg.sdkServers, n)
			}
			s.mu.Unlock()
		}
	}
	if errs, ok := resp["errors"].(map[string]any); ok {
		for k, v := range errs {
			if m, ok := v.(string); ok {
				out.Errors[k] = m
			} else {
				out.Errors[k] = jsonRepr(v)
			}
		}
	}
	return out, nil
}

// ReadMCPResource reads a resource from a connected MCP server.
func (c *Client) ReadMCPResource(ctx context.Context, server, uri string) (map[string]any, error) {
	return c.control(ctx, map[string]any{"subtype": "mcp_read_resource", "serverName": server, "uri": uri})
}

// BackgroundTasks moves running work to the background (all of it, or the
// tool call toolUseID) and returns Claude Code's response.
func (c *Client) BackgroundTasks(ctx context.Context, toolUseID string) (map[string]any, error) {
	req := map[string]any{"subtype": "background_tasks"}
	if toolUseID != "" {
		req["tool_use_id"] = toolUseID
	}
	return c.control(ctx, req)
}

// ReloadPlugins reloads plugins; fields carries the optional
// hold_on_cache_impact, add_plugins and refuse_if_busy.
func (c *Client) ReloadPlugins(ctx context.Context, fields map[string]any) (map[string]any, error) {
	return c.Control(ctx, "reload_plugins", fields)
}

// ReloadSkills re-reads skills from disk.
func (c *Client) ReloadSkills(ctx context.Context) (map[string]any, error) {
	return c.Control(ctx, "reload_skills", nil)
}

// ReloadOutputStyles re-reads output styles from disk.
func (c *Client) ReloadOutputStyles(ctx context.Context) (map[string]any, error) {
	return c.Control(ctx, "reload_output_styles", nil)
}

// ReadFile reads a file through Claude Code (its permission rules apply).
// encoding is "utf-8" or "base64"; maxBytes 0 means Claude Code's default.
func (c *Client) ReadFile(ctx context.Context, path string, maxBytes int, encoding string) (map[string]any, error) {
	req := map[string]any{"path": path}
	if maxBytes > 0 {
		req["max_bytes"] = maxBytes
	}
	if encoding != "" {
		req["encoding"] = encoding
	}
	return c.Control(ctx, "read_file", req)
}

// SeedReadState tells Claude Code a file was read at mtime (ms), so it can
// be edited without reading it first.
func (c *Client) SeedReadState(ctx context.Context, path string, mtime int64) error {
	_, err := c.Control(ctx, "seed_read_state", map[string]any{"path": path, "mtime": mtime})
	return err
}

// Reinitialize sends the initialize request again (hooks, agents and the
// other initialize settings) and returns the new response.
func (c *Client) Reinitialize(ctx context.Context) (map[string]any, error) {
	s, err := c.session()
	if err != nil {
		return nil, err
	}
	return s.initialize(ctx)
}

// SlashCommand is one command Claude Code offers.
type SlashCommand struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	ArgumentHint string `json:"argumentHint"`
}

// ModelInfo is one model Claude Code offers.
type ModelInfo struct {
	Value       string `json:"value"`
	DisplayName string `json:"displayName"`
	Description string `json:"description"`
}

func decodeInto[T any](v any) []T {
	var out []T
	b, err := json.Marshal(v)
	if err == nil {
		_ = json.Unmarshal(b, &out)
	}
	return out
}

// SupportedCommands returns the slash commands from the initialize
// response.
func (c *Client) SupportedCommands() []SlashCommand {
	return decodeInto[SlashCommand](c.ServerInfo()["commands"])
}

// SupportedModels returns the models from the initialize response.
func (c *Client) SupportedModels() []ModelInfo {
	return decodeInto[ModelInfo](c.ServerInfo()["models"])
}

// SupportedAgents returns the agents from the initialize response.
func (c *Client) SupportedAgents() []map[string]any {
	return decodeInto[map[string]any](c.ServerInfo()["agents"])
}

// AccountInfo returns the signed-in account from the initialize response.
func (c *Client) AccountInfo() map[string]any {
	a, _ := c.ServerInfo()["account"].(map[string]any)
	return a
}
