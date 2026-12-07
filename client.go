package claude

import (
	"context"
	"encoding/json"
	"iter"
	"sync"
)

// Client holds an interactive, multi-turn conversation with Claude Code:
// send prompts at any time, read replies as they stream, interrupt, change
// the model or permission mode mid-session.
//
//	c := claude.NewClient(opts)
//	if err := c.Connect(ctx); err != nil { ... }
//	defer c.Close()
//	c.Query(ctx, "Hello")
//	for msg, err := range c.ReceiveResponse(ctx) { ... }
//
// A Client is safe for concurrent use: one goroutine can read messages while
// another sends prompts or calls Interrupt.
type Client struct {
	opts *Options

	mu       sync.Mutex
	t        Transport
	s        *session
	mat      *materializedResume
	verbatim bool
}

// NewClient makes a client; nothing runs until Connect.
func NewClient(opts *Options) *Client {
	if opts == nil {
		opts = &Options{}
	}
	return &Client{opts: opts}
}

// Connect starts Claude Code and performs the initialize handshake.
func (c *Client) Connect(ctx context.Context) error {
	return c.connect(ctx, nil, nil)
}

// ConnectWithPrompt connects and sends a first prompt.
func (c *Client) ConnectWithPrompt(ctx context.Context, prompt string) error {
	return c.connect(ctx, &prompt, nil)
}

// ConnectWithStream connects and writes prompts from the channel as they
// arrive; stdin is closed after the channel closes and the last run ends.
func (c *Client) ConnectWithStream(ctx context.Context, prompts <-chan map[string]any) error {
	return c.connect(ctx, nil, prompts)
}

func (c *Client) connect(ctx context.Context, prompt *string, stream <-chan map[string]any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.s != nil {
		return &CLIConnectionError{Message: "Already connected."}
	}
	o, mat, err := prepareOptions(ctx, c.opts)
	if err != nil {
		return err
	}
	t := o.Transport
	if t == nil {
		t = NewSubprocessTransport(o)
	}
	if err := t.Connect(ctx); err != nil {
		mat.cleanup()
		return err
	}
	s := newSessionFor(t, o, mat)
	s.start()
	if _, err := s.initialize(ctx); err != nil {
		_ = s.close()
		mat.cleanup()
		return err
	}
	c.t, c.s, c.mat, c.verbatim = t, s, mat, o.VerbatimPrompts
	if prompt != nil {
		m := UserPrompt(*prompt)
		m["session_id"] = "default"
		if err := s.writeJSON(ctx, stampUserMessage(m, c.verbatim)); err != nil {
			return err
		}
	} else if stream != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.streamInput(s.ctx, stream)
		}()
	}
	return nil
}

func (c *Client) session() (*session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.s == nil {
		return nil, &CLIConnectionError{Message: "Not connected. Call Connect() first."}
	}
	return c.s, nil
}

// Query sends a prompt in session "default".
func (c *Client) Query(ctx context.Context, prompt string) error {
	return c.QueryInSession(ctx, prompt, "default")
}

// QueryInSession sends a prompt with the given session_id.
func (c *Client) QueryInSession(ctx context.Context, prompt, sessionID string) error {
	m := UserPrompt(prompt)
	m["session_id"] = sessionID
	return c.QueryMessage(ctx, m)
}

// QueryMessage sends a raw user message (see UserPrompt), e.g. one with a
// "uuid" to match its result, or with image content blocks. A missing
// session_id is set to "default".
func (c *Client) QueryMessage(ctx context.Context, msg map[string]any) error {
	s, err := c.session()
	if err != nil {
		return err
	}
	if _, ok := msg["session_id"]; !ok {
		cp := make(map[string]any, len(msg)+1)
		for k, v := range msg {
			cp[k] = v
		}
		cp["session_id"] = "default"
		msg = cp
	}
	return s.writeJSON(ctx, stampUserMessage(msg, c.verbatim))
}

// ReceiveMessages yields every message until the connection ends. It keeps
// going across turns; use ReceiveResponse to stop at a turn's result.
func (c *Client) ReceiveMessages(ctx context.Context) iter.Seq2[Message, error] {
	return func(yield func(Message, error) bool) {
		s, err := c.session()
		if err != nil {
			yield(nil, err)
			return
		}
		for {
			raw, err, ok := s.next(ctx)
			if !ok {
				return
			}
			if err != nil {
				yield(nil, err)
				return
			}
			msg, perr := ParseMessage(raw)
			if perr != nil {
				if !yield(nil, perr) {
					return
				}
				continue
			}
			if msg == nil {
				continue
			}
			if !yield(msg, nil) {
				return
			}
		}
	}
}

// ReceiveResponse yields messages up to and including the next
// ResultMessage.
func (c *Client) ReceiveResponse(ctx context.Context) iter.Seq2[Message, error] {
	return func(yield func(Message, error) bool) {
		for msg, err := range c.ReceiveMessages(ctx) {
			if !yield(msg, err) {
				return
			}
			if _, ok := msg.(*ResultMessage); ok {
				return
			}
		}
	}
}

func (c *Client) control(ctx context.Context, req map[string]any) (map[string]any, error) {
	s, err := c.session()
	if err != nil {
		return nil, err
	}
	return s.sendControlRequest(ctx, req, defaultInitializeTimeout)
}

// Interrupt stops the current turn.
func (c *Client) Interrupt(ctx context.Context) error {
	_, err := c.control(ctx, map[string]any{"subtype": "interrupt"})
	return err
}

// SetPermissionMode changes the permission mode mid-session.
func (c *Client) SetPermissionMode(ctx context.Context, mode PermissionMode) error {
	_, err := c.control(ctx, map[string]any{"subtype": "set_permission_mode", "mode": string(mode)})
	return err
}

// SetModel changes the model mid-session; "" returns to the default.
func (c *Client) SetModel(ctx context.Context, model string) error {
	var m any
	if model != "" {
		m = model
	}
	_, err := c.control(ctx, map[string]any{"subtype": "set_model", "model": m})
	return err
}

// RewindFiles restores tracked files to their state at a user message.
// Needs Options.EnableFileCheckpointing, and ExtraArgs
// {"replay-user-messages": ""} to receive UserMessage UUIDs.
func (c *Client) RewindFiles(ctx context.Context, userMessageID string) error {
	_, err := c.control(ctx, map[string]any{"subtype": "rewind_files", "user_message_id": userMessageID})
	return err
}

// ReconnectMCPServer retries a failed or disconnected MCP server.
func (c *Client) ReconnectMCPServer(ctx context.Context, name string) error {
	_, err := c.control(ctx, map[string]any{"subtype": "mcp_reconnect", "serverName": name})
	return err
}

// ToggleMCPServer enables or disables an MCP server (and its tools).
func (c *Client) ToggleMCPServer(ctx context.Context, name string, enabled bool) error {
	_, err := c.control(ctx, map[string]any{"subtype": "mcp_toggle", "serverName": name, "enabled": enabled})
	return err
}

// StopTask stops a running task (its id is in TaskStartedMessage). A
// TaskUpdatedMessage with a terminal status follows.
func (c *Client) StopTask(ctx context.Context, taskID string) error {
	_, err := c.control(ctx, map[string]any{"subtype": "stop_task", "task_id": taskID})
	return err
}

// MCPServerStatus is one MCP server's live status.
type MCPServerStatus struct {
	Name       string         `json:"name"`
	Status     string         `json:"status"` // connected, failed, needs-auth, pending, disabled
	ServerInfo *MCPServerInfo `json:"serverInfo,omitempty"`
	Error      string         `json:"error,omitempty"`
	Config     map[string]any `json:"config,omitempty"`
	Scope      string         `json:"scope,omitempty"`
	Tools      []MCPToolInfo  `json:"tools,omitempty"`
	Raw        map[string]any `json:"-"`
}

// MCPServerInfo is an MCP server's name and version.
type MCPServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// MCPToolInfo describes a tool of a connected MCP server.
type MCPToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Annotations map[string]bool `json:"annotations,omitempty"`
}

// MCPStatus returns the live status of every configured MCP server.
func (c *Client) MCPStatus(ctx context.Context) ([]MCPServerStatus, error) {
	resp, err := c.control(ctx, map[string]any{"subtype": "mcp_status"})
	if err != nil {
		return nil, err
	}
	raw, _ := resp["mcpServers"].([]any)
	out := make([]MCPServerStatus, 0, len(raw))
	for _, r := range raw {
		m, _ := r.(map[string]any)
		st := MCPServerStatus{}
		if b, err := json.Marshal(m); err == nil {
			_ = json.Unmarshal(b, &st)
		}
		st.Raw = m
		out = append(out, st)
	}
	return out, nil
}

// ContextUsage returns the breakdown of context window usage that /context
// shows: categories, totalTokens, maxTokens, percentage, model, memoryFiles,
// mcpTools, agents, ...
func (c *Client) ContextUsage(ctx context.Context) (map[string]any, error) {
	return c.control(ctx, map[string]any{"subtype": "get_context_usage"})
}

// ServerInfo returns the initialize response (commands, output styles,
// models, account, ...), or nil before Connect finishes.
func (c *Client) ServerInfo() map[string]any {
	c.mu.Lock()
	s := c.s
	c.mu.Unlock()
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.initResult
}

// Close ends the session and the CLI. Safe to call more than once.
func (c *Client) Close() error {
	c.mu.Lock()
	s, mat := c.s, c.mat
	c.s, c.t, c.mat = nil, nil, nil
	c.mu.Unlock()
	if s == nil {
		return nil
	}
	err := s.close()
	mat.cleanup()
	return err
}
