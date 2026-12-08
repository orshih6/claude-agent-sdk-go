package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

const (
	// defaultMaxBufferSize bounds one message. The buffer grows on demand;
	// the official SDKs stop at 1 MiB, which a Read of an image or PDF can
	// exceed, so this SDK allows 32 MiB.
	defaultMaxBufferSize = 32 * 1024 * 1024
	// MinimumClaudeCodeVersion is the oldest Claude Code this SDK supports.
	MinimumClaudeCodeVersion = "2.0.0"
	// verbatimPromptsMinimumVersion is the first Claude Code that honours
	// client_composed on user messages.
	verbatimPromptsMinimumVersion = "2.1.248"
	sdkReadsSessionStateEnv       = "CLAUDE_CODE_SDK_READS_SESSION_STATE"
	explicitClientAppEnv          = "CLAUDE_AGENT_SDK_CLIENT_APP"
	derivedClientAppEnv           = "CLAUDE_AGENT_SDK_DERIVED_CLIENT_APP"
	// cmd.exe metacharacters, rejected in resume-like values on Windows.
	cmdExeMetacharacters = "&|<>^%!\""
)

var (
	skillNameInvalid = regexp.MustCompile(`[(),\x00-\x1f\x7f-\x{9f}\x{feff}]`)
	versionRe        = regexp.MustCompile(`^(\d{1,9})\.(\d{1,9})\.(\d{1,9})`)
)

// SubprocessTransport runs the Claude Code CLI and talks to it over its
// stdin and stdout. NewSubprocessTransport is what Query and Client use when
// Options.Transport is nil.
type SubprocessTransport struct {
	opts    *Options
	cliPath string
	cwd     string
	maxBuf  int

	cmd      *exec.Cmd
	stdin    *os.File
	stdout   *os.File
	stderr   *os.File
	waitDone chan struct{}
	waitErr  error
	exited   atomic.Bool

	writeMu        sync.Mutex
	ready          bool
	exitErr        error
	versionChecked bool
	stderrDone     chan struct{}
}

// NewSubprocessTransport makes a transport that runs the CLI with opts.
func NewSubprocessTransport(opts *Options) *SubprocessTransport {
	if opts == nil {
		opts = &Options{}
	}
	t := &SubprocessTransport{opts: opts, cliPath: opts.CLIPath, cwd: opts.Cwd, maxBuf: opts.MaxBufferSize}
	if t.maxBuf <= 0 {
		t.maxBuf = defaultMaxBufferSize
	}
	t.versionChecked = os.Getenv("CLAUDE_AGENT_SDK_SKIP_VERSION_CHECK") != ""
	return t
}

// FindCLI looks for the claude executable the way the official SDKs do: on
// PATH, then in the usual install locations.
func FindCLI() (string, error) {
	home, _ := os.UserHomeDir()
	var locations []string
	if runtime.GOOS == "windows" {
		// Only a native claude.exe, and only in absolute PATH entries.
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			exe := filepath.Join(dir, "claude.exe")
			if filepath.IsAbs(dir) && isFile(exe) {
				return exe, nil
			}
		}
		locations = []string{filepath.Join(home, ".local", "bin", "claude.exe")}
	} else {
		if p, err := exec.LookPath("claude"); err == nil {
			return p, nil
		}
		locations = []string{
			filepath.Join(home, ".npm-global/bin/claude"),
			"/usr/local/bin/claude",
			filepath.Join(home, ".local/bin/claude"),
			filepath.Join(home, "node_modules/.bin/claude"),
			filepath.Join(home, ".yarn/bin/claude"),
			filepath.Join(home, ".claude/local/claude"),
		}
	}
	for _, p := range locations {
		if isFile(p) {
			return p, nil
		}
	}
	if runtime.GOOS == "windows" {
		return "", &CLINotFoundError{Message: "Claude Code not found. Install the native claude.exe with (PowerShell):\n  irm https://claude.ai/install.ps1 | iex\n\nOr set Options.CLIPath to a claude.exe.\n(npm's claude.cmd shim is refused on Windows.)"}
	}
	return "", &CLINotFoundError{Message: "Claude Code not found. Install with:\n  curl -fsSL https://claude.ai/install.sh | bash\n  (or: npm install -g @anthropic-ai/claude-code)\n\nIf already installed locally, try:\n  export PATH=\"$HOME/node_modules/.bin:$PATH\"\n\nOr set Options.CLIPath to the claude executable."}
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// isWindowsBatchCLI reports whether path names a .bat/.cmd script on
// Windows, in any path component (see the Python SDK for why every one).
func isWindowsBatchCLI(path string, goos string) bool {
	if goos != "windows" {
		return false
	}
	for _, comp := range strings.Split(strings.ReplaceAll(path, "\\", "/"), "/") {
		for _, seg := range strings.Split(comp, ":") {
			s := strings.ToLower(strings.TrimRight(seg, ". "))
			if strings.HasSuffix(s, ".bat") || strings.HasSuffix(s, ".cmd") {
				return true
			}
		}
	}
	return false
}

func rejectWindowsCmdMetacharacters(name, value, goos string) error {
	if goos != "windows" {
		return nil
	}
	seen := map[rune]bool{}
	var bad []string
	for _, c := range value {
		if strings.ContainsRune(cmdExeMetacharacters, c) || c == '\r' || c == '\n' {
			if !seen[c] {
				seen[c] = true
				bad = append(bad, string(c))
			}
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return fmt.Errorf("%s value %q contains characters that are unsafe to pass on a Windows command line: %q", name, value, bad)
	}
	return nil
}

// validateSkillName rejects names that cannot ride safely in a Skill(name)
// rule of --allowedTools, or can never match a skill.
func validateSkillName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("skill names must be non-empty strings")
	}
	trimmed := strings.TrimFunc(name, func(r rune) bool { return unicode.IsSpace(r) })
	if trimmed != name {
		return fmt.Errorf("invalid skill name %q: leading or trailing whitespace can never match — the Skill tool trims the invoked name", name)
	}
	if skillNameInvalid.MatchString(name) {
		return fmt.Errorf("invalid skill name %q: parentheses, commas, control characters, and byte-order marks are not allowed. Names match the skill's directory name, or 'plugin:skill' for plugin-qualified skills", name)
	}
	if name == "*" {
		return errors.New("invalid skill name '*': set Options.AllSkills to enable every skill")
	}
	if strings.HasSuffix(name, ":*") || strings.HasSuffix(name, " *") {
		return fmt.Errorf("invalid skill name %q: wildcard-suffix names are not allowed; list each skill by its exact name", name)
	}
	if strings.HasPrefix(name, "/") {
		return fmt.Errorf("invalid skill name %q: skill names may not start with '/'. The skills option takes the canonical name, not the slash-command form", name)
	}
	if strings.Contains(name, `\\`) {
		return fmt.Errorf("invalid skill name %q: consecutive backslashes are not allowed — the per-rule parser collapses them, so the rule would name a different skill", name)
	}
	if strings.HasSuffix(name, `\`) {
		return fmt.Errorf("invalid skill name %q: names may not end with an unpaired backslash", name)
	}
	return nil
}

func flagWithValue(flag, value string) string { return flag + "=" + value }

// flagAndValue gives two arguments, or one "--flag=value" when the value
// begins with "-" so the CLI cannot read it as an option.
func flagAndValue(flag, value string) []string {
	if strings.HasPrefix(value, "-") {
		return []string{flagWithValue(flag, value)}
	}
	return []string{flag, value}
}

func (t *SubprocessTransport) buildSettingsValue() (string, error) {
	settings := t.opts.Settings
	if t.opts.Sandbox == nil {
		return settings, nil
	}
	obj := map[string]any{}
	if settings != "" {
		s := strings.TrimSpace(settings)
		if !(strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}")) {
			b, err := os.ReadFile(filepath.Join(t.cwd, s))
			if err != nil {
				return "", &CLIConnectionError{Message: "Failed to load settings: " + err.Error(), Err: err}
			}
			s = string(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")))
		}
		if err := json.Unmarshal([]byte(s), &obj); err != nil {
			return "", &CLIConnectionError{Message: "Failed to load settings: " + err.Error(), Err: err}
		}
		if obj == nil {
			return "", &CLIConnectionError{Message: "Failed to load settings: not a JSON object"}
		}
	}
	obj["sandbox"] = t.opts.Sandbox
	b, err := json.Marshal(obj)
	if err != nil {
		return "", &CLIConnectionError{Message: "Failed to load settings: " + err.Error(), Err: err}
	}
	return string(b), nil
}

// skillsDefaults computes the effective allowed tools and setting sources
// for the skills options.
func (t *SubprocessTransport) skillsDefaults() ([]string, []SettingSource, bool, error) {
	allowed := append([]string{}, t.opts.AllowedTools...)
	sources := t.opts.SettingSources
	sourcesSet := sources != nil
	if !t.opts.AllSkills && t.opts.Skills == nil {
		return allowed, sources, sourcesSet, nil
	}
	if t.opts.AllSkills {
		if !contains(allowed, "Skill") {
			allowed = append(allowed, "Skill")
		}
	} else {
		for _, name := range t.opts.Skills {
			if err := validateSkillName(name); err != nil {
				return nil, nil, false, err
			}
			p := "Skill(" + name + ")"
			if !contains(allowed, p) {
				allowed = append(allowed, p)
			}
		}
	}
	if !sourcesSet {
		sources = []SettingSource{SettingSourceUser, SettingSourceProject}
		sourcesSet = true
	}
	return allowed, sources, sourcesSet, nil
}

// BuildCommand returns the CLI command line for these options. Exposed for
// testing and debugging.
func (t *SubprocessTransport) BuildCommand() ([]string, error) {
	return t.buildCommand(runtime.GOOS)
}

func (t *SubprocessTransport) buildCommand(goos string) ([]string, error) {
	if t.cliPath == "" {
		return nil, &CLINotFoundError{Message: "CLI path not resolved. Call Connect() first."}
	}
	o := t.opts
	cmd := []string{t.cliPath, "--output-format", "stream-json", "--verbose"}

	switch sp := o.SystemPrompt.(type) {
	case nil:
		cmd = append(cmd, flagWithValue("--system-prompt", ""))
	case SystemPromptText:
		cmd = append(cmd, flagWithValue("--system-prompt", string(sp)))
	case *SystemPromptText:
		cmd = append(cmd, flagWithValue("--system-prompt", string(*sp)))
	case SystemPromptFile:
		cmd = append(cmd, flagWithValue("--system-prompt-file", sp.Path))
	case *SystemPromptFile:
		cmd = append(cmd, flagWithValue("--system-prompt-file", sp.Path))
	case SystemPromptCustom:
		cmd = append(cmd, flagWithValue("--system-prompt", sp.Prompt))
	case *SystemPromptCustom:
		cmd = append(cmd, flagWithValue("--system-prompt", sp.Prompt))
	case SystemPromptPreset:
		if sp.Append != "" {
			cmd = append(cmd, flagWithValue("--append-system-prompt", sp.Append))
		}
	case *SystemPromptPreset:
		if sp.Append != "" {
			cmd = append(cmd, flagWithValue("--append-system-prompt", sp.Append))
		}
	}

	if o.Tools != nil {
		// An empty list gives "--tools=", which disables every tool.
		cmd = append(cmd, flagWithValue("--tools", strings.Join(o.Tools, ",")))
	}

	allowed, sources, sourcesSet, err := t.skillsDefaults()
	if err != nil {
		return nil, err
	}
	if len(allowed) > 0 {
		cmd = append(cmd, flagWithValue("--allowedTools", strings.Join(allowed, ",")))
	}
	if o.MaxTurns > 0 {
		cmd = append(cmd, flagWithValue("--max-turns", strconv.Itoa(o.MaxTurns)))
	}
	if o.MaxBudgetUSD != nil {
		cmd = append(cmd, flagWithValue("--max-budget-usd", strconv.FormatFloat(*o.MaxBudgetUSD, 'f', -1, 64)))
	}
	if len(o.DisallowedTools) > 0 {
		cmd = append(cmd, flagWithValue("--disallowedTools", strings.Join(o.DisallowedTools, ",")))
	}
	if o.TaskBudget != nil {
		cmd = append(cmd, flagWithValue("--task-budget", strconv.Itoa(*o.TaskBudget)))
	}
	if o.Model != "" {
		cmd = append(cmd, flagWithValue("--model", o.Model))
	}
	if o.FallbackModel != "" {
		cmd = append(cmd, flagWithValue("--fallback-model", o.FallbackModel))
	}
	if len(o.Betas) > 0 {
		cmd = append(cmd, flagWithValue("--betas", strings.Join(o.Betas, ",")))
	}
	if o.PermissionPromptToolName != "" {
		cmd = append(cmd, flagWithValue("--permission-prompt-tool", o.PermissionPromptToolName))
	}
	if o.PermissionMode != "" {
		cmd = append(cmd, flagWithValue("--permission-mode", string(o.PermissionMode)))
	}
	// With a session store, the store decides what to continue (a session
	// it has was already turned into --resume before the CLI started).
	if o.ContinueConversation && o.SessionStore == nil {
		cmd = append(cmd, "--continue")
	}
	if o.Resume != "" {
		if err := rejectWindowsCmdMetacharacters("resume", o.Resume, goos); err != nil {
			return nil, err
		}
		cmd = append(cmd, flagWithValue("--resume", o.Resume))
	}
	if o.SessionID != "" {
		if err := rejectWindowsCmdMetacharacters("session_id", o.SessionID, goos); err != nil {
			return nil, err
		}
		cmd = append(cmd, flagWithValue("--session-id", o.SessionID))
	}

	settings, err := t.buildSettingsValue()
	if err != nil {
		return nil, err
	}
	if settings != "" {
		// Two arguments: Claude Code 2.0.69 and earlier ignore --settings=v.
		if strings.HasPrefix(settings, "-") {
			settings = "./" + settings
		}
		cmd = append(cmd, "--settings", settings)
	}
	for _, d := range o.AddDirs {
		cmd = append(cmd, flagWithValue("--add-dir", d))
	}

	if len(o.MCPServers) > 0 {
		servers := map[string]any{}
		for name, cfg := range o.MCPServers {
			if cfg == nil {
				continue
			}
			servers[name] = cfg.mcpWire()
		}
		if len(servers) > 0 {
			b, err := json.Marshal(map[string]any{"mcpServers": servers})
			if err != nil {
				return nil, &CLIConnectionError{Message: "cannot encode MCP servers: " + err.Error(), Err: err}
			}
			cmd = append(cmd, "--mcp-config", string(b))
		}
	} else if o.MCPConfig != "" {
		cmd = append(cmd, flagAndValue("--mcp-config", o.MCPConfig)...)
	}

	if o.IncludePartialMessages {
		cmd = append(cmd, "--include-partial-messages")
	}
	if o.IncludeHookEvents {
		cmd = append(cmd, "--include-hook-events")
	}
	if o.StrictMCPConfig {
		cmd = append(cmd, "--strict-mcp-config")
	}
	if o.ForkSession {
		cmd = append(cmd, "--fork-session")
	}
	if o.ResumeSessionAt != "" {
		if err := rejectWindowsCmdMetacharacters("resume_session_at", o.ResumeSessionAt, goos); err != nil {
			return nil, err
		}
		cmd = append(cmd, flagWithValue("--resume-session-at", o.ResumeSessionAt))
	}
	if o.ResumeDropsTurn != nil {
		if err := rejectWindowsCmdMetacharacters("resume_drops_turn", *o.ResumeDropsTurn, goos); err != nil {
			return nil, err
		}
		cmd = append(cmd, flagWithValue("--resume-drops-turn", *o.ResumeDropsTurn))
	}
	if o.SessionStore != nil {
		cmd = append(cmd, "--session-mirror")
	}
	if o.Agent != "" {
		cmd = append(cmd, flagWithValue("--agent", o.Agent))
	}
	if o.PersistSession != nil && !*o.PersistSession {
		cmd = append(cmd, "--no-session-persistence")
	}
	if o.DebugFile != "" {
		cmd = append(cmd, flagWithValue("--debug-file", o.DebugFile))
	} else if o.Debug {
		cmd = append(cmd, "--debug")
	}
	if o.AllowDangerouslySkipPermissions {
		cmd = append(cmd, "--allow-dangerously-skip-permissions")
	}
	if o.PermissionPrompts != "" {
		cmd = append(cmd, flagWithValue("--permission-prompts", o.PermissionPrompts))
	}
	if o.ProjectConfigRoot != "" {
		cmd = append(cmd, flagWithValue("--project-config-root", o.ProjectConfigRoot))
	}
	if o.ManagedSettings != nil {
		b, err := json.Marshal(o.ManagedSettings)
		if err != nil {
			return nil, &CLIConnectionError{Message: "cannot encode managed settings: " + err.Error(), Err: err}
		}
		cmd = append(cmd, flagWithValue("--managed-settings", string(b)))
	}
	if sourcesSet {
		ss := make([]string, len(sources))
		for i, s := range sources {
			ss[i] = string(s)
		}
		cmd = append(cmd, flagWithValue("--setting-sources", strings.Join(ss, ",")))
	}
	for _, p := range o.Plugins {
		if p.Type != "local" {
			return nil, fmt.Errorf("unsupported plugin type: %s", p.Type)
		}
		if p.SkipMCPDiscovery {
			cmd = append(cmd, flagWithValue("--plugin-dir-no-mcp", p.Path))
		} else {
			cmd = append(cmd, flagWithValue("--plugin-dir", p.Path))
		}
	}

	keys := make([]string, 0, len(o.ExtraArgs))
	for k := range o.ExtraArgs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v := o.ExtraArgs[k]; v == "" {
			cmd = append(cmd, "--"+k)
		} else {
			cmd = append(cmd, flagAndValue("--"+k, v)...)
		}
	}

	if th := o.Thinking; th != nil {
		switch th.Type {
		case "adaptive":
			cmd = append(cmd, flagWithValue("--thinking", "adaptive"))
		case "enabled":
			cmd = append(cmd, flagWithValue("--max-thinking-tokens", strconv.Itoa(th.BudgetTokens)))
		case "disabled":
			cmd = append(cmd, flagWithValue("--thinking", "disabled"))
		}
		if th.Type != "disabled" && th.Display != "" {
			cmd = append(cmd, flagWithValue("--thinking-display", th.Display))
		}
	} else if o.MaxThinkingTokens != nil {
		cmd = append(cmd, flagWithValue("--max-thinking-tokens", strconv.Itoa(*o.MaxThinkingTokens)))
	}
	if o.Effort != "" {
		cmd = append(cmd, flagWithValue("--effort", o.Effort))
	}
	if of := o.OutputFormat; of != nil && of["type"] == "json_schema" {
		if schema, ok := of["schema"]; ok && schema != nil {
			b, err := json.Marshal(schema)
			if err != nil {
				return nil, &CLIConnectionError{Message: "cannot encode output schema: " + err.Error(), Err: err}
			}
			cmd = append(cmd, flagWithValue("--json-schema", string(b)))
		}
	}
	cmd = append(cmd, "--input-format", "stream-json")
	return cmd, nil
}

// buildEnv returns the CLI's environment.
func (t *SubprocessTransport) buildEnv() []string {
	env := map[string]string{}
	base := os.Environ()
	if t.opts.BaseEnv != nil {
		base = t.opts.BaseEnv
	}
	for _, kv := range base {
		k, v, _ := strings.Cut(kv, "=")
		if k == "CLAUDECODE" {
			continue // don't make the CLI think it runs inside Claude Code
		}
		env[k] = v
	}
	for _, k := range t.opts.UnsetEnv {
		delete(env, k)
	}
	env["CLAUDE_CODE_ENTRYPOINT"] = "sdk-go"
	for k, v := range t.opts.Env {
		env[k] = v
	}
	applyOAuthTokenFile(env, t.opts)
	env["CLAUDE_AGENT_SDK_VERSION"] = Version
	delete(env, derivedClientAppEnv)
	if t.opts.ClientApp != nil {
		env[explicitClientAppEnv] = *t.opts.ClientApp
	}
	hasState := false
	for k := range env {
		if strings.ToUpper(k) == sdkReadsSessionStateEnv {
			hasState = true
		}
	}
	if !hasState {
		env[sdkReadsSessionStateEnv] = "1"
	}
	if t.opts.QuestionPreviewFormat != "" {
		if _, set := env["CLAUDE_CODE_QUESTION_PREVIEW_FORMAT"]; !set || t.opts.Env["CLAUDE_CODE_QUESTION_PREVIEW_FORMAT"] == "" {
			env["CLAUDE_CODE_QUESTION_PREVIEW_FORMAT"] = t.opts.QuestionPreviewFormat
		}
	}
	if t.opts.EnableFileCheckpointing {
		env["CLAUDE_CODE_ENABLE_SDK_FILE_CHECKPOINTING"] = "true"
	}
	if t.cwd != "" {
		env["PWD"] = t.cwd
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// Connect starts the CLI.
func (t *SubprocessTransport) Connect(ctx context.Context) error {
	if t.cmd != nil {
		return nil
	}
	if t.cliPath == "" {
		p, err := FindCLI()
		if err != nil {
			t.exitErr = err
			return err
		}
		t.cliPath = p
	}
	if isWindowsBatchCLI(t.cliPath, runtime.GOOS) {
		return &CLIConnectionError{Message: fmt.Sprintf("Refusing to execute batch script %q: Windows runs .bat/.cmd files via cmd.exe, which can execute commands injected through CLI arguments. Use a native claude.exe instead (irm https://claude.ai/install.ps1 | iex) and point Options.CLIPath at it.", t.cliPath)}
	}
	args, err := t.buildCommand(runtime.GOOS)
	if err != nil {
		return err
	}
	if t.cwd != "" {
		if st, err := os.Stat(t.cwd); err != nil || !st.IsDir() {
			e := &CLIConnectionError{Message: "Working directory does not exist: " + t.cwd}
			t.exitErr = e
			return e
		}
	}

	// Own the pipes (rather than cmd.StdoutPipe) so a goroutine can Wait for
	// the process without closing stdout before every line has been read.
	inR, inW, err := os.Pipe()
	if err != nil {
		return &CLIConnectionError{Message: "Failed to start Claude Code: " + err.Error(), Err: err}
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return &CLIConnectionError{Message: "Failed to start Claude Code: " + err.Error(), Err: err}
	}
	var errR, errW *os.File
	if t.opts.Stderr != nil {
		if errR, errW, err = os.Pipe(); err != nil {
			inR.Close()
			inW.Close()
			outR.Close()
			outW.Close()
			return &CLIConnectionError{Message: "Failed to start Claude Code: " + err.Error(), Err: err}
		}
	}

	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = t.buildEnv()
	cmd.Dir = t.cwd
	cmd.Stdin = inR
	cmd.Stdout = outW
	if errW != nil {
		cmd.Stderr = errW
	}
	setProcAttrs(cmd)
	if t.opts.User != "" {
		if err := runAsUser(cmd, t.opts.User); err != nil {
			inR.Close()
			inW.Close()
			outR.Close()
			outW.Close()
			if errR != nil {
				errR.Close()
				errW.Close()
			}
			return &CLIConnectionError{Message: "Failed to start Claude Code as user " + t.opts.User + ": " + err.Error(), Err: err}
		}
	}
	if t.opts.ConfigureCommand != nil {
		t.opts.ConfigureCommand(cmd)
	}
	startErr := cmd.Start()
	inR.Close()
	outW.Close()
	if errW != nil {
		errW.Close()
	}
	if startErr != nil {
		inW.Close()
		outR.Close()
		if errR != nil {
			errR.Close()
		}
		var e error
		if errors.Is(startErr, os.ErrNotExist) || errors.Is(startErr, exec.ErrNotFound) {
			e = &CLINotFoundError{Message: "Claude Code not found at", CLIPath: t.cliPath}
		} else {
			e = &CLIConnectionError{Message: "Failed to start Claude Code: " + startErr.Error(), Err: startErr}
		}
		t.exitErr = e
		return e
	}
	if t.opts.OnProcessStart != nil {
		t.opts.OnProcessStart(cmd.Process)
	}
	t.cmd = cmd
	t.stdin = inW
	t.stdout = outR
	t.stderr = errR
	t.waitDone = make(chan struct{})
	go func() {
		t.waitErr = cmd.Wait()
		t.exited.Store(true)
		// A process the CLI started (an MCP server, a background shell) can
		// keep stdout open after the CLI exits. Unblock a read that is still
		// waiting then; exitReader drains whatever is buffered first.
		_ = outR.SetReadDeadline(time.Now().Add(stdoutDrainGrace))
		close(t.waitDone)
	}()
	if errR != nil {
		t.stderrDone = make(chan struct{})
		go t.readStderr(errR)
	}
	t.writeMu.Lock()
	t.ready = true
	t.writeMu.Unlock()
	return nil
}

func (t *SubprocessTransport) readStderr(r io.Reader) {
	defer close(t.stderrDone)
	br := bufio.NewReaderSize(r, 64*1024)
	var pending []byte
	emit := func(line []byte) {
		s := strings.TrimRightFunc(string(line), unicode.IsSpace)
		if s == "" {
			return
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.opts.logger().Debug("stderr callback panicked; continuing", "panic", r)
				}
			}()
			t.opts.Stderr(s)
		}()
	}
	for {
		chunk, err := br.ReadSlice('\n')
		pending = append(pending, chunk...)
		if err == nil {
			emit(pending)
			pending = pending[:0]
			continue
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(pending) > t.maxBuf {
				emit(pending)
				pending = pending[:0]
			}
			continue
		}
		emit(pending)
		return
	}
}

// Write sends data to the CLI's stdin.
func (t *SubprocessTransport) Write(ctx context.Context, data string) error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if !t.ready || t.stdin == nil {
		return &CLIConnectionError{Message: "ProcessTransport is not ready for writing"}
	}
	if t.waitDone != nil {
		select {
		case <-t.waitDone:
			return &CLIConnectionError{Message: fmt.Sprintf("Cannot write to terminated process (exit code: %d)", exitCode(t.waitErr))}
		default:
		}
	}
	if t.exitErr != nil {
		return &CLIConnectionError{Message: "Cannot write to process that exited with error: " + t.exitErr.Error(), Err: t.exitErr}
	}
	if _, err := io.WriteString(t.stdin, data); err != nil {
		t.ready = false
		t.exitErr = &CLIConnectionError{Message: "Failed to write to process stdin: " + err.Error(), Err: err}
		return t.exitErr
	}
	return nil
}

// EndInput closes the CLI's stdin.
func (t *SubprocessTransport) EndInput() error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if t.stdin != nil {
		_ = t.stdin.Close()
		t.stdin = nil
	}
	return nil
}

// IsReady reports whether the transport can be written to.
func (t *SubprocessTransport) IsReady() bool {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	return t.ready
}

// parseStdoutLine parses one complete line of NDJSON. Lines that carry no
// message (blank, or non-JSON debug output some CLI builds print) give nil.
func parseStdoutLine(line []byte) (map[string]any, error) {
	s := bytes.TrimSpace(line)
	if len(s) == 0 || s[0] != '{' {
		return nil, nil
	}
	var m map[string]any
	if err := json.Unmarshal(s, &m); err != nil {
		return nil, &JSONDecodeError{Line: string(s), Err: err}
	}
	return m, nil
}

// ReadMessages yields every JSON message the CLI prints, then the process's
// failure, if it exited non-zero.
func (t *SubprocessTransport) ReadMessages(ctx context.Context) iter.Seq2[map[string]any, error] {
	return func(yield func(map[string]any, error) bool) {
		t.writeMu.Lock()
		connected, stdout := t.cmd != nil, t.stdout
		t.writeMu.Unlock()
		if !connected || stdout == nil {
			yield(nil, &CLIConnectionError{Message: "Not connected"})
			return
		}
		br := bufio.NewReaderSize(&exitReader{f: stdout, exited: &t.exited}, 64*1024)
		var pending []byte
		tooBig := func(n int) error {
			return &JSONDecodeError{
				Line: fmt.Sprintf("JSON message exceeded maximum buffer size of %d bytes", t.maxBuf),
				Err:  fmt.Errorf("buffer size %d exceeds limit %d", n, t.maxBuf),
			}
		}
		for {
			chunk, err := br.ReadSlice('\n')
			pending = append(pending, chunk...)
			if err == nil {
				line := pending
				if len(line) > t.maxBuf+1 {
					yield(nil, tooBig(len(line)-1))
					return
				}
				msg, perr := parseStdoutLine(line)
				pending = pending[:0]
				if perr != nil {
					yield(nil, perr)
					return
				}
				if msg != nil {
					t.checkVersion(msg)
					if !yield(msg, nil) {
						return
					}
				}
				continue
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				if len(pending) > t.maxBuf {
					yield(nil, tooBig(len(pending)))
					return
				}
				continue
			}
			break // EOF or read error
		}
		// A residual tail without "\n": yield it if it is a whole message,
		// drop it if it was cut off mid-write.
		if msg, perr := parseStdoutLine(pending); perr == nil && msg != nil {
			if !yield(msg, nil) {
				return
			}
		}
		select {
		case <-t.waitDone:
		case <-ctx.Done():
			return
		}
		if code := exitCode(t.waitErr); code != 0 {
			c := code
			perr := &ProcessError{Message: "Command failed", ExitCode: &c, Stderr: "Check stderr output for details"}
			// exitErr is shared with Write and Close: always under writeMu.
			t.writeMu.Lock()
			t.exitErr = perr
			t.writeMu.Unlock()
			yield(nil, perr)
		}
	}
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func (t *SubprocessTransport) checkVersion(m map[string]any) {
	if t.versionChecked || m["type"] != "system" || m["subtype"] != "init" {
		return
	}
	t.versionChecked = true
	v, _ := m["claude_code_version"].(string)
	match := versionRe.FindStringSubmatch(v)
	log := t.opts.logger()
	if match == nil {
		log.Warn(fmt.Sprintf("Claude Code at %s is too old to report its version, and may be unsupported in the Agent SDK. Minimum required version is %s. Some features may not work correctly.", t.cliPath, MinimumClaudeCodeVersion))
	}
	if t.opts.VerbatimPrompts && (match == nil || compareVersions(v, verbatimPromptsMinimumVersion) < 0) {
		if v == "" {
			v = "unknown"
		}
		log.Warn(fmt.Sprintf("VerbatimPrompts is enabled, but Claude Code version %s at %s ignores it: prompts will still have @path mentions expanded and slash commands dispatched. Claude Code %s or later is required.", v, t.cliPath, verbatimPromptsMinimumVersion))
	}
}

// compareVersions compares the leading MAJOR.MINOR.PATCH of two versions.
func compareVersions(a, b string) int {
	pa, pb := versionRe.FindStringSubmatch(a), versionRe.FindStringSubmatch(b)
	if pa == nil || pb == nil {
		switch {
		case pa == nil && pb == nil:
			return 0
		case pa == nil:
			return -1
		}
		return 1
	}
	for i := 1; i <= 3; i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

// Close ends the CLI: it closes stdin, gives the CLI 5 s to flush its
// session file and exit, then sends SIGTERM, and after 5 s more SIGKILL.
func (t *SubprocessTransport) Close() error {
	t.writeMu.Lock()
	t.ready = false
	if t.stdin != nil {
		_ = t.stdin.Close()
		t.stdin = nil
	}
	t.writeMu.Unlock()
	if t.cmd == nil {
		return nil
	}
	wait := func(d time.Duration) bool {
		select {
		case <-t.waitDone:
			return true
		case <-time.After(d):
			return false
		}
	}
	if !wait(5 * time.Second) {
		terminate(t.cmd.Process)
		if !wait(5 * time.Second) {
			_ = t.cmd.Process.Kill()
			wait(5 * time.Second)
		}
	}
	if t.stderrDone != nil {
		select {
		case <-t.stderrDone:
		case <-time.After(time.Second):
		}
	}
	if t.stdout != nil {
		_ = t.stdout.Close()
	}
	if t.stderr != nil {
		_ = t.stderr.Close()
	}
	t.writeMu.Lock()
	t.cmd = nil
	t.exitErr = nil
	t.writeMu.Unlock()
	return nil
}

// stdoutDrainGrace is how long the reader waits for more output after the
// CLI has exited before treating stdout as closed.
const stdoutDrainGrace = 2 * time.Second

// exitReader reads the CLI's stdout. Once the CLI has exited, a read that
// times out with nothing available counts as end of stream, so a grandchild
// holding the pipe open cannot block the reader forever.
type exitReader struct {
	f      *os.File
	exited *atomic.Bool
}

func (r *exitReader) Read(p []byte) (int, error) {
	n, err := r.f.Read(p)
	if err != nil && errors.Is(err, os.ErrDeadlineExceeded) {
		if n > 0 {
			return n, nil
		}
		if r.exited.Load() {
			// Try once more with a short deadline: buffered data still comes.
			_ = r.f.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			n, err = r.f.Read(p)
			if n > 0 {
				return n, nil
			}
			if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
				return 0, io.EOF
			}
			return 0, err
		}
		return 0, io.EOF
	}
	return n, err
}
