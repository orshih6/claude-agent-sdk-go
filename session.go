package claude

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Task types whose completion runs a follow-up turn, and which may therefore
// still need the control channel after a turn's result.
var deferringTaskTypes = map[string]bool{"local_agent": true, "local_workflow": true}

const (
	runEndCeilingEnv         = "CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS"
	defaultRunEndCeilingMS   = 600_000
	maxRunEndCeilingMS       = 1<<31 - 1
	defaultInitializeTimeout = 60 * time.Second
)

// runEndCeilingMS reads CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS as the CLI will
// see it (Options.Env overrides the environment). 0 means no limit.
func runEndCeilingMS(env map[string]string) int64 {
	raw, ok := env[runEndCeilingEnv]
	if !ok {
		raw, ok = os.LookupEnv(runEndCeilingEnv)
	}
	if !ok {
		return defaultRunEndCeilingMS
	}
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || n < 0 {
		return defaultRunEndCeilingMS
	}
	return n
}

// initializeTimeout is max(CLAUDE_CODE_STREAM_CLOSE_TIMEOUT, 60 s).
func initializeTimeout() time.Duration {
	ms, err := strconv.Atoi(os.Getenv("CLAUDE_CODE_STREAM_CLOSE_TIMEOUT"))
	if err != nil {
		return defaultInitializeTimeout
	}
	d := time.Duration(ms) * time.Millisecond
	if d < defaultInitializeTimeout {
		return defaultInitializeTimeout
	}
	return d
}

// errorResultText picks the most informative text from a result frame with
// is_error set.
func errorResultText(m map[string]any) string {
	if errs := normalizeResultErrors(m["errors"]); len(errs) > 0 {
		return strings.Join(errs, "; ")
	}
	if r, ok := m["result"].(string); ok && strings.TrimSpace(r) != "" {
		return strings.TrimSpace(r)
	}
	if s, ok := m["subtype"].(string); ok && s != "" && s != "success" {
		return s
	}
	if st, ok := asInt(m["api_error_status"]); ok {
		return fmt.Sprintf("API error (HTTP %d)", st)
	}
	return "unknown error"
}

// stampUserMessage applies VerbatimPrompts to an outgoing user message.
func stampUserMessage(m map[string]any, verbatim bool) map[string]any {
	if !verbatim {
		return m
	}
	c := make(map[string]any, len(m)+1)
	for k, v := range m {
		c[k] = v
	}
	c["client_composed"] = true
	return c
}

type streamItem struct {
	msg map[string]any
	err error
}

type controlResult struct {
	resp map[string]any
	err  error
}

type sessionConfig struct {
	canUseTool             CanUseToolFunc
	hooks                  map[HookEvent][]HookMatcher
	sdkServers             map[string]MCPHandler
	agents                 map[string]AgentDefinition
	excludeDynamicSections *bool
	systemPromptSnapshot   *bool
	skills                 []string // nil = no filter
	forwardSubagentText    bool
	verbatimPrompts        bool
	onElicitation          ElicitationFunc
	onUserDialog           UserDialogFunc
	initExtra              map[string]any // TS-SDK initialize fields
	runEndCeilingMS        int64
	initializeTimeout      time.Duration
	logger                 *slog.Logger
}

func configFromOptions(o *Options) sessionConfig {
	cfg := sessionConfig{
		canUseTool:          o.CanUseTool,
		hooks:               o.Hooks,
		sdkServers:          map[string]MCPHandler{},
		agents:              o.Agents,
		forwardSubagentText: o.ForwardSubagentText,
		verbatimPrompts:     o.VerbatimPrompts,
		runEndCeilingMS:     runEndCeilingMS(o.Env),
		initializeTimeout:   initializeTimeout(),
		logger:              o.logger(),
		onElicitation:       o.OnElicitation,
		onUserDialog:        o.OnUserDialog,
		initExtra:           map[string]any{},
	}
	x := cfg.initExtra
	if o.Title != "" {
		x["title"] = o.Title
	}
	if o.PlanModeInstructions != "" {
		x["planModeInstructions"] = o.PlanModeInstructions
	}
	if o.AppendSubagentSystemPrompt != "" {
		x["appendSubagentSystemPrompt"] = o.AppendSubagentSystemPrompt
	}
	if len(o.ToolAliases) > 0 {
		x["toolAliases"] = o.ToolAliases
	}
	if o.PromptSuggestions {
		x["promptSuggestions"] = true
	}
	if o.AgentProgressSummaries {
		x["agentProgressSummaries"] = true
	}
	if len(o.SupportedDialogKinds) > 0 {
		x["supportedDialogKinds"] = o.SupportedDialogKinds
	}
	if o.PerTaskStopAffordance {
		x["perTaskStopAffordance"] = true
	}
	for name, s := range o.MCPServers {
		if sdk, ok := s.(*SDKMCPServer); ok && sdk != nil && sdk.Handler != nil {
			if ts, ok := sdk.Handler.(*toolServer); ok && ts.logger == nil {
				ts.logger = cfg.logger
			}
			cfg.sdkServers[name] = sdk.Handler
		}
	}
	switch sp := o.SystemPrompt.(type) {
	case SystemPromptPreset:
		cfg.excludeDynamicSections, cfg.systemPromptSnapshot = sp.ExcludeDynamicSections, sp.Snapshot
	case *SystemPromptPreset:
		cfg.excludeDynamicSections, cfg.systemPromptSnapshot = sp.ExcludeDynamicSections, sp.Snapshot
	case SystemPromptCustom:
		cfg.systemPromptSnapshot = sp.Snapshot
	case *SystemPromptCustom:
		cfg.systemPromptSnapshot = sp.Snapshot
	}
	if !o.AllSkills && o.Skills != nil {
		cfg.skills = o.Skills
	}
	return cfg
}

// session runs the control protocol on top of a Transport: it routes control
// requests and responses, answers hooks, permission and SDK MCP requests,
// and decides when stdin may be closed.
type session struct {
	batcher *mirrorBatcher
	t       Transport
	cfg     sessionConfig
	log     *slog.Logger

	ctx    context.Context // cancelled by close
	cancel context.CancelFunc

	msgs       chan streamItem
	readerDone chan struct{}

	mu              sync.Mutex
	pending         map[string]chan controlResult
	inflightReqs    map[string]context.CancelFunc
	hookCallbacks   map[string]HookCallback
	nextCallbackID  int
	requestCounter  int
	initialized     bool
	initResult      map[string]any
	closed          bool
	lastErrorResult map[string]any

	// Run-end state; see the Python SDK's Query for the full story (#1088,
	// #1190): a result ends a turn, not necessarily the run.
	runEnded       chan struct{}
	runEndedSet    bool
	resultReceived bool
	sessionState   *string
	turnInProgress bool
	runFinal       bool
	inflightTasks  map[string]bool
	ceilingTimer   *time.Timer
	ceilingGen     int

	wg sync.WaitGroup
}

func newSession(t Transport, cfg sessionConfig) *session {
	ctx, cancel := context.WithCancel(context.Background())
	if cfg.logger == nil {
		cfg.logger = slog.Default()
	}
	if cfg.initializeTimeout == 0 {
		cfg.initializeTimeout = defaultInitializeTimeout
	}
	return &session{
		t:             t,
		cfg:           cfg,
		log:           cfg.logger,
		ctx:           ctx,
		cancel:        cancel,
		msgs:          make(chan streamItem, 100),
		pending:       map[string]chan controlResult{},
		inflightReqs:  map[string]context.CancelFunc{},
		hookCallbacks: map[string]HookCallback{},
		runEnded:      make(chan struct{}),
		inflightTasks: map[string]bool{},
	}
}

func (s *session) hasBidirectionalNeeds() bool {
	return len(s.cfg.sdkServers) > 0 || len(s.cfg.hooks) > 0 || s.cfg.canUseTool != nil ||
		s.cfg.onElicitation != nil || s.cfg.onUserDialog != nil
}

// start launches the reader goroutine.
func (s *session) start() {
	if s.readerDone != nil {
		return
	}
	s.readerDone = make(chan struct{})
	go s.readLoop()
}

func (s *session) send(item streamItem) bool {
	select {
	case s.msgs <- item:
		return true
	case <-s.ctx.Done():
		return false
	}
}

func (s *session) readLoop() {
	defer close(s.readerDone)
	defer func() {
		if s.batcher != nil {
			s.batcher.flush()
		}
		s.mu.Lock()
		s.runFinal = true
		s.endRunLocked()
		pending := s.pending
		s.pending = map[string]chan controlResult{}
		s.mu.Unlock()
		// The stream ended: nothing can answer a request still waiting.
		for _, ch := range pending {
			ch <- controlResult{err: &CLIConnectionError{Message: "Claude Code exited before answering the control request"}}
		}
		close(s.msgs)
	}()
	for msg, err := range s.t.ReadMessages(s.ctx) {
		if err != nil {
			s.fail(err)
			return
		}
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return
		}
		// The store is up to date for this turn before its result is seen.
		if s.batcher != nil && msg["type"] == "result" {
			s.batcher.flush()
		}
		if !s.route(msg) {
			continue
		}
		if !s.send(streamItem{msg: msg}) {
			return
		}
	}
}

// fail turns a fatal read error into the error the stream reports, and fails
// every pending control request with it.
func (s *session) fail(err error) {
	s.mu.Lock()
	var pe *ProcessError
	if errors.As(err, &pe) && s.lastErrorResult != nil {
		var re *ResultError
		if !errors.As(err, &re) {
			text := "Claude Code returned an error result: " + errorResultText(s.lastErrorResult)
			err = newResultError(text, s.lastErrorResult, pe.ExitCode, pe)
		}
	} else {
		s.log.Error("Fatal error in message reader", "error", err)
	}
	pending := s.pending
	s.pending = map[string]chan controlResult{}
	s.mu.Unlock()
	for _, ch := range pending {
		ch <- controlResult{err: err}
	}
	s.send(streamItem{err: err})
}

// route handles control traffic and bookkeeping. It returns true when msg
// should go on to the consumer.
func (s *session) route(msg map[string]any) bool {
	typ, _ := msg["type"].(string)
	switch typ {
	case "control_response":
		resp, _ := msg["response"].(map[string]any)
		id, _ := resp["request_id"].(string)
		s.mu.Lock()
		ch, ok := s.pending[id]
		delete(s.pending, id)
		s.mu.Unlock()
		if ok {
			if resp["subtype"] == "error" {
				e, _ := resp["error"].(string)
				if e == "" {
					e = "Unknown error"
				}
				ch <- controlResult{err: &ControlError{Message: e}}
			} else {
				ch <- controlResult{resp: resp}
			}
		}
		return false
	case "control_request":
		s.mu.Lock()
		closed := s.closed
		s.mu.Unlock()
		if !closed {
			s.spawnControlHandler(msg)
		}
		return false
	case "control_cancel_request":
		id, _ := msg["request_id"].(string)
		s.mu.Lock()
		cancel := s.inflightReqs[id]
		delete(s.inflightReqs, id)
		s.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		return false
	case "transcript_mirror":
		if s.batcher != nil {
			fp, _ := msg["filePath"].(string)
			raw, _ := msg["entries"].([]any)
			entries := make([]map[string]any, 0, len(raw))
			for _, r := range raw {
				if m, ok := r.(map[string]any); ok {
					entries = append(entries, m)
				}
			}
			s.batcher.enqueue(fp, entries)
		}
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	subtype, _ := msg["subtype"].(string)
	if typ == "system" {
		had := len(s.inflightTasks) > 0
		s.trackTaskLifecycleLocked(msg)
		if had && len(s.inflightTasks) == 0 {
			s.rearmCeilingBetweenTurnsLocked()
		}
		if subtype == "session_state_changed" {
			st, _ := msg["state"].(string)
			s.onSessionStateLocked(st)
			if b, _ := msg["sdk_host_only"].(bool); b {
				return false
			}
		}
	}
	if typ == "result" {
		s.resultReceived = true
		s.turnInProgress = false
		if s.sessionState == nil || *s.sessionState == "idle" || !s.hasBidirectionalNeeds() {
			s.maybeEndRunLocked()
		} else if *s.sessionState != "requires_action" {
			s.armCeilingLocked()
		}
		if b, _ := msg["is_error"].(bool); b {
			s.lastErrorResult = msg
		} else {
			s.lastErrorResult = nil
		}
	} else if !(typ == "system" && subtype == "session_state_changed") {
		s.lastErrorResult = nil
		if typ == "assistant" || typ == "stream_event" {
			if p, ok := msg["parent_tool_use_id"]; !ok || p == nil {
				s.turnInProgress = true
				s.reopenRunLocked()
				s.clearCeilingLocked()
			}
		}
	}
	return true
}

func (s *session) trackTaskLifecycleLocked(msg map[string]any) {
	id, _ := msg["task_id"].(string)
	if id == "" {
		return
	}
	switch msg["subtype"] {
	case "task_started":
		if tt, _ := msg["task_type"].(string); deferringTaskTypes[tt] {
			s.inflightTasks[id] = true
		}
	case "task_notification":
		delete(s.inflightTasks, id)
	case "task_updated":
		if patch, ok := msg["patch"].(map[string]any); ok {
			if st, _ := patch["status"].(string); TerminalTaskStatuses[st] {
				delete(s.inflightTasks, id)
			}
		}
	}
}

func (s *session) onSessionStateLocked(state string) {
	st := state
	s.sessionState = &st
	if state == "idle" {
		if s.resultReceived {
			s.maybeEndRunLocked()
		}
		return
	}
	s.reopenRunLocked()
	if state == "requires_action" {
		s.clearCeilingLocked()
	} else {
		s.rearmCeilingBetweenTurnsLocked()
	}
}

func (s *session) maybeEndRunLocked() {
	if len(s.inflightTasks) > 0 {
		s.log.Debug("Turn ended with tasks in flight; keeping stdin open", "tasks", len(s.inflightTasks))
		return
	}
	s.endRunLocked()
}

func (s *session) endRunLocked() {
	s.clearCeilingLocked()
	if !s.runEndedSet {
		s.runEndedSet = true
		close(s.runEnded)
	}
}

func (s *session) reopenRunLocked() {
	if s.runEndedSet && !s.runFinal {
		s.runEnded = make(chan struct{})
		s.runEndedSet = false
	}
}

func (s *session) armCeilingLocked() {
	s.clearCeilingLocked()
	if s.cfg.runEndCeilingMS <= 0 || s.runEndedSet || s.runFinal || s.closed || s.turnInProgress || !s.hasBidirectionalNeeds() {
		return
	}
	ms := s.cfg.runEndCeilingMS
	if ms > maxRunEndCeilingMS {
		ms = maxRunEndCeilingMS
	}
	gen := s.ceilingGen
	s.ceilingTimer = time.AfterFunc(time.Duration(ms)*time.Millisecond, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if gen != s.ceilingGen {
			return
		}
		s.ceilingTimer = nil
		if len(s.inflightTasks) > 0 {
			s.log.Debug("No 'idle' after the ceiling, but tracked tasks are still in flight; keeping stdin open")
			return
		}
		s.log.Debug("No 'idle' after the ceiling; ending the run", "ms", s.cfg.runEndCeilingMS)
		s.endRunLocked()
	})
}

func (s *session) rearmCeilingBetweenTurnsLocked() {
	if s.resultReceived && s.sessionState != nil {
		switch *s.sessionState {
		case "idle", "requires_action":
		default:
			s.armCeilingLocked()
		}
	}
}

func (s *session) clearCeilingLocked() {
	s.ceilingGen++
	if s.ceilingTimer != nil {
		s.ceilingTimer.Stop()
		s.ceilingTimer = nil
	}
}

// initialize sends the initialize control request.
func (s *session) initialize(ctx context.Context) (map[string]any, error) {
	hooksConfig := map[string]any{}
	blocksOnFailure := false
	s.mu.Lock()
	for event, matchers := range s.cfg.hooks {
		if len(matchers) == 0 {
			continue
		}
		list := []any{}
		for _, m := range matchers {
			ids := []any{}
			for _, cb := range m.Hooks {
				id := fmt.Sprintf("hook_%d", s.nextCallbackID)
				s.nextCallbackID++
				s.hookCallbacks[id] = cb
				ids = append(ids, id)
			}
			mc := map[string]any{"matcher": nil, "hookCallbackIds": ids}
			if m.Matcher != "" {
				mc["matcher"] = m.Matcher
			}
			if m.Timeout > 0 {
				mc["timeout"] = m.Timeout
			}
			if m.OnFailure != "" {
				mc["onFailure"] = m.OnFailure
				blocksOnFailure = blocksOnFailure || m.OnFailure != "continue"
			}
			list = append(list, mc)
		}
		hooksConfig[string(event)] = list
	}
	s.mu.Unlock()

	req := map[string]any{"subtype": "initialize", "hooks": nil}
	if len(hooksConfig) > 0 {
		req["hooks"] = hooksConfig
	}
	if len(s.cfg.agents) > 0 {
		req["agents"] = s.cfg.agents
	}
	if s.cfg.excludeDynamicSections != nil {
		req["excludeDynamicSections"] = *s.cfg.excludeDynamicSections
	}
	if s.cfg.systemPromptSnapshot != nil {
		req["systemPromptSnapshot"] = *s.cfg.systemPromptSnapshot
	}
	if s.cfg.skills != nil {
		req["skills"] = s.cfg.skills
	}
	if s.cfg.forwardSubagentText {
		req["forwardSubagentText"] = true
	}
	for k, v := range s.cfg.initExtra {
		req[k] = v
	}
	resp, err := s.sendControlRequest(ctx, req, s.cfg.initializeTimeout)
	if err != nil {
		return nil, err
	}
	if blocksOnFailure {
		if b, _ := resp["hook_on_failure_supported"].(bool); !b {
			return nil, &CLIConnectionError{Message: "The process answering initialize does not honor OnFailure on hook matchers, so a hook that fails would not block. Update Claude Code if it is old, or remove OnFailure \"block\" from your hooks."}
		}
		if applied, ok := resp["hooks_applied"].(bool); ok && !applied {
			return nil, &CLIConnectionError{Message: "This session was already running and did not register your hooks, so a hook set to OnFailure \"block\" would never run. Start a new session, or remove OnFailure \"block\" from your hooks."}
		}
	}
	s.mu.Lock()
	s.initialized = true
	s.initResult = resp
	s.mu.Unlock()
	return resp, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *session) writeJSON(ctx context.Context, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.t.Write(ctx, string(b)+"\n")
}

// sendControlRequest sends a control request and waits for its response.
func (s *session) sendControlRequest(ctx context.Context, req map[string]any, timeout time.Duration) (map[string]any, error) {
	s.mu.Lock()
	s.requestCounter++
	id := fmt.Sprintf("req_%d_%s", s.requestCounter, randomHex(4))
	ch := make(chan controlResult, 1)
	s.pending[id] = ch
	s.mu.Unlock()
	drop := func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}
	if err := s.writeJSON(ctx, map[string]any{"type": "control_request", "request_id": id, "request": req}); err != nil {
		drop()
		return nil, err
	}
	if timeout <= 0 {
		timeout = defaultInitializeTimeout
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		data, _ := r.resp["response"].(map[string]any)
		if data == nil {
			data = map[string]any{}
		}
		return data, nil
	case <-timer.C:
		drop()
		return nil, &ControlError{Message: fmt.Sprintf("Control request timeout: %v", req["subtype"])}
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	case <-s.ctx.Done():
		drop()
		return nil, &CLIConnectionError{Message: "session closed"}
	}
}

func (s *session) spawnControlHandler(msg map[string]any) {
	id, _ := msg["request_id"].(string)
	ctx, cancel := context.WithCancel(s.ctx)
	s.mu.Lock()
	s.inflightReqs[id] = cancel
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			delete(s.inflightReqs, id)
			s.mu.Unlock()
			cancel()
		}()
		s.handleControlRequest(ctx, id, msg)
	}()
}

func (s *session) handleControlRequest(ctx context.Context, id string, msg map[string]any) {
	req, _ := msg["request"].(map[string]any)
	data, err := s.dispatchControlRequest(ctx, req)
	if errors.Is(err, ErrNoReply) {
		return
	}
	if ctx.Err() != nil {
		// Cancelled by control_cancel_request (or close): the CLI has already
		// abandoned this request, so no response is written.
		return
	}
	var resp map[string]any
	if err != nil {
		resp = map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": id, "error": err.Error()}}
	} else {
		resp = map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id, "response": data}}
	}
	if werr := s.writeJSON(context.Background(), resp); werr != nil {
		s.log.Debug("could not write control response", "error", werr)
	}
}

func (s *session) dispatchControlRequest(ctx context.Context, req map[string]any) (out map[string]any, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("%v", r)
		}
	}()
	subtype, _ := req["subtype"].(string)
	switch subtype {
	case "can_use_tool":
		if s.cfg.canUseTool == nil {
			return nil, errors.New("canUseTool callback is not provided")
		}
		input, _ := req["input"].(map[string]any)
		if input == nil {
			input = map[string]any{}
		}
		pctx := ToolPermissionContext{Suggestions: []PermissionUpdate{}}
		if sugg, ok := req["permission_suggestions"].([]any); ok {
			for _, sg := range sugg {
				if m, ok := sg.(map[string]any); ok {
					pctx.Suggestions = append(pctx.Suggestions, permissionUpdateFromWire(m))
				}
			}
		}
		f := fields(req)
		pctx.ToolUseID, pctx.AgentID, pctx.BlockedPath = f.str("tool_use_id"), f.str("agent_id"), f.str("blocked_path")
		pctx.DecisionReason, pctx.Title = f.str("decision_reason"), f.str("title")
		pctx.DisplayName, pctx.Description = f.str("display_name"), f.str("description")
		pctx.Raw = req
		toolName, _ := req["tool_name"].(string)
		res, err := s.cfg.canUseTool(ctx, toolName, input, pctx)
		if err != nil {
			return nil, err
		}
		switch r := res.(type) {
		case *PermissionAllow:
			out := map[string]any{"behavior": "allow", "updatedInput": input}
			if r.UpdatedInput != nil {
				out["updatedInput"] = r.UpdatedInput
			}
			if r.UpdatedPermissions != nil {
				wire := []any{}
				ok := true
				for i, u := range r.UpdatedPermissions {
					w, err := u.ToWire()
					if err != nil {
						s.log.Warn(fmt.Sprintf("The CanUseTool callback allowed the tool call, but none of its permission updates were applied, because UpdatedPermissions[%d] cannot be sent: %v", i, err))
						ok = false
						break
					}
					wire = append(wire, w)
				}
				if ok {
					out["updatedPermissions"] = wire
				}
			}
			return out, nil
		case *PermissionDeny:
			out := map[string]any{"behavior": "deny", "message": r.Message}
			if r.Interrupt {
				out["interrupt"] = true
			}
			return out, nil
		default:
			return nil, fmt.Errorf("tool permission callback must return *PermissionAllow or *PermissionDeny, got %T", res)
		}

	case "hook_callback":
		cbID, _ := req["callback_id"].(string)
		s.mu.Lock()
		cb := s.hookCallbacks[cbID]
		s.mu.Unlock()
		if cb == nil {
			return nil, fmt.Errorf("No hook callback found for ID: %s", cbID)
		}
		toolUseID, _ := req["tool_use_id"].(string)
		out, err := cb(ctx, parseHookInput(req["input"]), toolUseID, HookContext{})
		if err != nil {
			return nil, err
		}
		return hookOutputToWire(out)

	case "elicitation":
		return handleElicitation(ctx, s.cfg.onElicitation, req)
	case "request_user_dialog":
		return handleUserDialog(ctx, s.cfg.onUserDialog, req)
	case "mcp_message":
		name, _ := req["server_name"].(string)
		m, _ := req["message"].(map[string]any)
		if name == "" || m == nil {
			return nil, errors.New("Missing server_name or message for MCP request")
		}
		resp := s.handleSDKMCP(ctx, name, m)
		if resp == nil {
			// Notifications get no reply, but the control request needs an ack.
			resp = map[string]any{"jsonrpc": "2.0", "result": map[string]any{}}
		}
		return map[string]any{"mcp_response": resp}, nil
	}
	return nil, fmt.Errorf("Unsupported control request subtype: %s", subtype)
}

func (s *session) handleSDKMCP(ctx context.Context, name string, m map[string]any) (resp map[string]any) {
	s.mu.Lock()
	h := s.cfg.sdkServers[name]
	s.mu.Unlock()
	if h == nil {
		return rpcError(m["id"], -32601, fmt.Sprintf("Server '%s' not found", name))
	}
	defer func() {
		if r := recover(); r != nil {
			resp = rpcError(m["id"], -32603, fmt.Sprint(r))
		}
	}()
	out, err := h.HandleMCP(ctx, m)
	if err != nil {
		msg := err.Error()
		if msg == "" {
			msg = fmt.Sprintf("%T", err)
		}
		return rpcError(m["id"], -32603, msg)
	}
	return out
}

// waitForResultAndEndInput closes stdin once the run is over (right away
// when nothing can still send control requests).
func (s *session) waitForResultAndEndInput(ctx context.Context) error {
	if s.hasBidirectionalNeeds() {
		s.mu.Lock()
		ch := s.runEnded
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
		case <-s.ctx.Done():
		}
	}
	s.mu.Lock()
	s.runFinal = true
	s.clearCeilingLocked()
	s.mu.Unlock()
	return s.t.EndInput()
}

// streamInput writes each prompt from in, then closes stdin when the last
// prompt's run is over.
func (s *session) streamInput(ctx context.Context, in <-chan map[string]any) {
	written := 0
loop:
	for {
		select {
		case m, ok := <-in:
			if !ok {
				break loop
			}
			s.mu.Lock()
			closed := s.closed
			if !closed {
				s.reopenRunLocked()
				s.resultReceived = false
				s.clearCeilingLocked()
			}
			s.mu.Unlock()
			if closed {
				break loop
			}
			if err := s.writeJSON(ctx, stampUserMessage(m, s.cfg.verbatimPrompts)); err != nil {
				s.log.Error("Prompt stream failed; closing stdin", "error", err)
				break loop
			}
			written++
		case <-ctx.Done():
			break loop
		case <-s.ctx.Done():
			return
		}
	}
	if written > 0 {
		_ = s.waitForResultAndEndInput(ctx)
	} else {
		s.mu.Lock()
		s.runFinal = true
		s.mu.Unlock()
		_ = s.t.EndInput()
	}
}

// next returns the next consumer message, or ok=false at the end.
func (s *session) next(ctx context.Context) (map[string]any, error, bool) {
	select {
	case it, ok := <-s.msgs:
		if !ok {
			return nil, nil, false
		}
		return it.msg, it.err, true
	case <-ctx.Done():
		return nil, ctx.Err(), true
	}
}

// close stops everything: in-flight handlers, the reader and the transport.
func (s *session) close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.clearCeilingLocked()
	s.mu.Unlock()
	s.cancel()
	if s.batcher != nil {
		s.batcher.close()
	}
	err := s.t.Close()
	if s.readerDone != nil {
		select {
		case <-s.readerDone:
		case <-time.After(5 * time.Second):
		}
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		s.log.Debug("control handlers still running after close; giving up on them")
	}
	return err
}

// setMirror attaches a SessionStore mirror to the session.
func (s *session) setMirror(store SessionStore, projectsDir string, eager bool) {
	s.batcher = newMirrorBatcher(store, projectsDir, eager, s.log, s.reportMirrorError)
}

// reportMirrorError surfaces a failed store append as a mirror_error
// system message. It never blocks the reader: when the buffer is full the
// report is logged and dropped.
func (s *session) reportMirrorError(key *SessionKey, msg string) {
	m := map[string]any{"type": "system", "subtype": "mirror_error", "error": msg, "uuid": NewUUID(), "session_id": ""}
	if key != nil {
		k := map[string]any{"project_key": key.ProjectKey, "session_id": key.SessionID}
		if key.Subpath != "" {
			k["subpath"] = key.Subpath
		}
		m["key"] = k
		m["session_id"] = key.SessionID
	}
	defer func() { recover() }() // the stream may already be closed
	select {
	case s.msgs <- streamItem{msg: m}:
	default:
		s.log.Warn("Dropping mirror_error message (buffer full)", "error", msg)
	}
}
