package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func buildCmd(t *testing.T, o *Options) []string {
	t.Helper()
	if o.CLIPath == "" {
		o.CLIPath = "/usr/bin/claude"
	}
	cmd, err := NewSubprocessTransport(o).buildCommand("linux")
	if err != nil {
		t.Fatal(err)
	}
	return cmd
}

func hasArg(cmd []string, arg string) bool { return slices.Contains(cmd, arg) }

func argAfter(cmd []string, flag string) string {
	for i, a := range cmd {
		if a == flag && i+1 < len(cmd) {
			return cmd[i+1]
		}
	}
	return ""
}

func TestBuildCommandBasic(t *testing.T) {
	cmd := buildCmd(t, &Options{})
	want := []string{"/usr/bin/claude", "--output-format", "stream-json", "--verbose", "--system-prompt=", "--input-format", "stream-json"}
	if !slices.Equal(cmd, want) {
		t.Fatalf("got %q\nwant %q", cmd, want)
	}
}

func TestBuildCommandSystemPrompts(t *testing.T) {
	cases := []struct {
		sp   SystemPrompt
		want string // "" = no system prompt flag
	}{
		{SystemPromptText("Be helpful"), "--system-prompt=Be helpful"},
		{SystemPromptPreset{}, ""},
		{SystemPromptPreset{Append: "Be concise."}, "--append-system-prompt=Be concise."},
		{&SystemPromptPreset{Append: "x"}, "--append-system-prompt=x"},
		{SystemPromptFile{Path: "/p.md"}, "--system-prompt-file=/p.md"},
		{SystemPromptCustom{Prompt: "custom"}, "--system-prompt=custom"},
	}
	for _, c := range cases {
		cmd := buildCmd(t, &Options{SystemPrompt: c.sp})
		var got []string
		for _, a := range cmd {
			if strings.Contains(a, "system-prompt") {
				got = append(got, a)
			}
		}
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || got[0] != c.want) {
			t.Errorf("%#v -> %q, want %q", c.sp, got, c.want)
		}
	}
}

func TestBuildCommandWithOptions(t *testing.T) {
	cmd := buildCmd(t, &Options{
		AllowedTools: []string{"Read", "Write"}, DisallowedTools: []string{"Bash"},
		Model: "claude-sonnet-5", FallbackModel: "claude-haiku-5", PermissionMode: PermissionModeAcceptEdits,
		MaxTurns: 5, MaxBudgetUSD: Float(0.5), TaskBudget: Int(50000), Betas: []string{"context-1m-2025-08-07"},
		Effort: EffortXHigh, AddDirs: []string{"/a", "/b"}, IncludePartialMessages: true, IncludeHookEvents: true,
		StrictMCPConfig: true, ForkSession: true, Plugins: []PluginConfig{{Type: "local", Path: "/plug"}},
	})
	for _, want := range []string{
		"--allowedTools=Read,Write", "--disallowedTools=Bash", "--model=claude-sonnet-5", "--fallback-model=claude-haiku-5",
		"--permission-mode=acceptEdits", "--max-turns=5", "--max-budget-usd=0.5", "--task-budget=50000",
		"--betas=context-1m-2025-08-07", "--effort=xhigh", "--add-dir=/a", "--add-dir=/b", "--include-partial-messages",
		"--include-hook-events", "--strict-mcp-config", "--fork-session", "--plugin-dir=/plug",
	} {
		if !hasArg(cmd, want) {
			t.Errorf("missing %q in %q", want, cmd)
		}
	}
	if cmd[len(cmd)-2] != "--input-format" || cmd[len(cmd)-1] != "stream-json" {
		t.Fatal("--input-format stream-json must come last")
	}
	if _, err := NewSubprocessTransport(&Options{CLIPath: "c", Plugins: []PluginConfig{{Type: "remote"}}}).buildCommand("linux"); err == nil {
		t.Fatal("unsupported plugin type must fail")
	}
}

func TestBuildCommandTools(t *testing.T) {
	if hasArgPrefix(buildCmd(t, &Options{}), "--tools") {
		t.Fatal("nil Tools must send nothing")
	}
	if !hasArg(buildCmd(t, &Options{Tools: []string{}}), "--tools=") {
		t.Fatal("empty Tools must disable all tools")
	}
	if !hasArg(buildCmd(t, &Options{Tools: []string{"Read", "Edit"}}), "--tools=Read,Edit") {
		t.Fatal("tool list")
	}
	if !hasArg(buildCmd(t, &Options{Tools: ToolsPresetClaudeCode}), "--tools=default") {
		t.Fatal("preset")
	}
}

func hasArgPrefix(cmd []string, p string) bool {
	for _, a := range cmd {
		if strings.HasPrefix(a, p) {
			return true
		}
	}
	return false
}

func TestBuildCommandSessions(t *testing.T) {
	cmd := buildCmd(t, &Options{Resume: "sess-1", SessionID: "550e8400-e29b-41d4-a716-446655440000", ContinueConversation: true, ResumeSessionAt: "msg-9", ResumeDropsTurn: String("prompt-10")})
	for _, want := range []string{"--resume=sess-1", "--session-id=550e8400-e29b-41d4-a716-446655440000", "--continue", "--resume-session-at=msg-9", "--resume-drops-turn=prompt-10"} {
		if !hasArg(cmd, want) {
			t.Errorf("missing %q", want)
		}
	}
	if !hasArg(buildCmd(t, &Options{ResumeDropsTurn: String("")}), "--resume-drops-turn=") {
		t.Fatal("an empty ResumeDropsTurn must still be forwarded")
	}
	if hasArgPrefix(buildCmd(t, &Options{}), "--resume") {
		t.Fatal("no resume by default")
	}
	// A dash-leading value stays bound to its flag.
	cmd = buildCmd(t, &Options{Resume: "--version", SessionID: "-x"})
	if !hasArg(cmd, "--resume=--version") || !hasArg(cmd, "--session-id=-x") || hasArg(cmd, "--version") {
		t.Fatalf("flag injection: %q", cmd)
	}
}

func TestBuildCommandWindowsMetacharacters(t *testing.T) {
	for _, field := range []func(*Options){
		func(o *Options) { o.Resume = "a&calc" },
		func(o *Options) { o.SessionID = "x|y" },
		func(o *Options) { o.ResumeSessionAt = "%PATH%" },
		func(o *Options) { o.ResumeDropsTurn = String("a\nb") },
	} {
		o := &Options{CLIPath: "c"}
		field(o)
		if _, err := NewSubprocessTransport(o).buildCommand("windows"); err == nil || !strings.Contains(err.Error(), "unsafe to pass on a Windows command line") {
			t.Errorf("want rejection, got %v", err)
		}
		if _, err := NewSubprocessTransport(o).buildCommand("linux"); err != nil {
			t.Errorf("POSIX must be unchanged: %v", err)
		}
	}
}

func TestIsWindowsBatchCLI(t *testing.T) {
	for _, p := range []string{`C:\npm\claude.cmd`, `claude.BAT`, `C:\x\claude.cmd. .`, `claude.cmd:stream`, `C:claude.cmd`, `a.cmd\claude.exe`, `.cmd`} {
		if !isWindowsBatchCLI(p, "windows") {
			t.Errorf("%q must be refused", p)
		}
	}
	for _, p := range []string{`C:\x\claude.exe`, `claude`, `/usr/bin/claude.cmd.exe`} {
		if isWindowsBatchCLI(p, "windows") {
			t.Errorf("%q must be allowed", p)
		}
	}
	if isWindowsBatchCLI("claude.cmd", "linux") {
		t.Error("only on Windows")
	}
}

func TestBuildCommandThinking(t *testing.T) {
	cases := []struct {
		o    *Options
		want []string
		not  []string
	}{
		{&Options{MaxThinkingTokens: Int(5000)}, []string{"--max-thinking-tokens=5000"}, nil},
		{&Options{Thinking: &ThinkingConfig{Type: "adaptive"}}, []string{"--thinking=adaptive"}, []string{"--thinking-display"}},
		{&Options{Thinking: &ThinkingConfig{Type: "adaptive", Display: "summarized"}}, []string{"--thinking=adaptive", "--thinking-display=summarized"}, nil},
		{&Options{Thinking: &ThinkingConfig{Type: "enabled", BudgetTokens: 2048, Display: "omitted"}}, []string{"--max-thinking-tokens=2048", "--thinking-display=omitted"}, nil},
		{&Options{Thinking: &ThinkingConfig{Type: "disabled", Display: "summarized"}}, []string{"--thinking=disabled"}, []string{"--thinking-display=summarized"}},
		{&Options{Thinking: &ThinkingConfig{Type: "adaptive"}, MaxThinkingTokens: Int(9)}, []string{"--thinking=adaptive"}, []string{"--max-thinking-tokens=9"}},
	}
	for _, c := range cases {
		cmd := buildCmd(t, c.o)
		for _, w := range c.want {
			if !hasArg(cmd, w) {
				t.Errorf("missing %q in %q", w, cmd)
			}
		}
		for _, n := range c.not {
			if hasArgPrefix(cmd, n) {
				t.Errorf("unexpected %q in %q", n, cmd)
			}
		}
	}
}

func TestBuildCommandMCPConfig(t *testing.T) {
	sdk := NewMCPServer("calc", "1", NewTool("add", "d", func(ctx Ctx, a struct{}) (*ToolResult, error) { return nil, nil }))
	cmd := buildCmd(t, &Options{MCPServers: map[string]MCPServerConfig{
		"calc":  sdk,
		"files": MCPStdioServer{Command: "npx", Args: []string{"server"}, Env: map[string]string{"K": "V"}},
		"web":   MCPHTTPServer{URL: "https://x", Headers: map[string]string{"A": "B"}},
		"sse":   MCPSSEServer{URL: "https://y"},
	}})
	raw := argAfter(cmd, "--mcp-config")
	var cfg map[string]map[string]map[string]any
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	s := cfg["mcpServers"]
	if jsonRepr(s["calc"]) != `{"name":"calc","type":"sdk"}` {
		t.Errorf("sdk server = %v (the handler must never be sent)", s["calc"])
	}
	if jsonRepr(s["files"]) != `{"args":["server"],"command":"npx","env":{"K":"V"},"type":"stdio"}` {
		t.Errorf("stdio = %v", s["files"])
	}
	if jsonRepr(s["web"]) != `{"headers":{"A":"B"},"type":"http","url":"https://x"}` || jsonRepr(s["sse"]) != `{"type":"sse","url":"https://y"}` {
		t.Errorf("remote = %v %v", s["web"], s["sse"])
	}
	cmd = buildCmd(t, &Options{MCPConfig: "/path/mcp.json"})
	if argAfter(cmd, "--mcp-config") != "/path/mcp.json" {
		t.Fatal("file path")
	}
	if !hasArg(buildCmd(t, &Options{MCPConfig: "-odd.json"}), "--mcp-config=-odd.json") {
		t.Fatal("dash-leading path must be attached")
	}
}

func TestBuildCommandSettingsAndSandbox(t *testing.T) {
	cmd := buildCmd(t, &Options{Settings: `{"permissions":{"allow":["Bash(ls:*)"]}}`})
	if argAfter(cmd, "--settings") != `{"permissions":{"allow":["Bash(ls:*)"]}}` {
		t.Fatal("settings passthrough")
	}
	if argAfter(buildCmd(t, &Options{Settings: "-s.json"}), "--settings") != "./-s.json" {
		t.Fatal("dash-leading settings path")
	}
	cmd = buildCmd(t, &Options{Settings: `{"model":"x"}`, Sandbox: map[string]any{"enabled": true, "excludedCommands": []string{"git"}}})
	var merged map[string]any
	json.Unmarshal([]byte(argAfter(cmd, "--settings")), &merged)
	if merged["model"] != "x" || merged["sandbox"].(map[string]any)["enabled"] != true {
		t.Fatalf("merged = %v", merged)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "s.json"), []byte("\xef\xbb\xbf{\"a\":1}"), 0o644)
	cmd = buildCmd(t, &Options{Cwd: dir, Settings: "s.json", Sandbox: map[string]any{"enabled": true}})
	json.Unmarshal([]byte(argAfter(cmd, "--settings")), &merged)
	if merged["a"] != 1.0 {
		t.Fatalf("settings file relative to cwd with BOM: %v", merged)
	}
	_, err := NewSubprocessTransport(&Options{CLIPath: "c", Settings: "missing.json", Sandbox: map[string]any{}}).buildCommand("linux")
	var ce *CLIConnectionError
	if err == nil || !strings.Contains(err.Error(), "Failed to load settings") || !asErr(err, &ce) {
		t.Fatalf("err = %v", err)
	}
	if argAfter(buildCmd(t, &Options{Sandbox: map[string]any{"enabled": true}}), "--settings") != `{"sandbox":{"enabled":true}}` {
		t.Fatal("sandbox alone")
	}
}

func TestBuildCommandSkills(t *testing.T) {
	cmd := buildCmd(t, &Options{AllSkills: true, AllowedTools: []string{"Read"}})
	if !hasArg(cmd, "--allowedTools=Read,Skill") || !hasArg(cmd, "--setting-sources=user,project") {
		t.Fatalf("%q", cmd)
	}
	cmd = buildCmd(t, &Options{Skills: []string{"pdf", "my-plugin:review"}, SettingSources: []SettingSource{SettingSourceProject}})
	if !hasArg(cmd, "--allowedTools=Skill(pdf),Skill(my-plugin:review)") || !hasArg(cmd, "--setting-sources=project") {
		t.Fatalf("%q", cmd)
	}
	if !hasArg(buildCmd(t, &Options{SettingSources: []SettingSource{}}), "--setting-sources=") {
		t.Fatal("empty setting sources must be sent (isolation mode)")
	}
	if hasArgPrefix(buildCmd(t, &Options{}), "--setting-sources") {
		t.Fatal("nil setting sources: CLI default")
	}
	for _, bad := range []string{"", " pdf", "a,b", "a(b)", "*", "x:*", "/pdf", `a\\b`, `a\`, "a\u0000"} {
		if _, err := NewSubprocessTransport(&Options{CLIPath: "c", Skills: []string{bad}}).buildCommand("linux"); err == nil {
			t.Errorf("skill %q must be rejected", bad)
		}
	}
}

func TestBuildCommandExtraArgsAndOutputFormat(t *testing.T) {
	cmd := buildCmd(t, &Options{
		ExtraArgs:    map[string]string{"replay-user-messages": "", "debug-to-stderr": "", "foo": "bar", "neg": "-1"},
		OutputFormat: map[string]any{"type": "json_schema", "schema": map[string]any{"type": "object"}},
	})
	if !hasArg(cmd, "--replay-user-messages") || argAfter(cmd, "--foo") != "bar" || !hasArg(cmd, "--neg=-1") {
		t.Fatalf("%q", cmd)
	}
	if !hasArg(cmd, `--json-schema={"type":"object"}`) {
		t.Fatalf("%q", cmd)
	}
	if hasArgPrefix(buildCmd(t, &Options{OutputFormat: map[string]any{"type": "text"}}), "--json-schema") {
		t.Fatal("only json_schema")
	}
}

func TestBuildCommandCanUseToolUsesStdio(t *testing.T) {
	o, _ := configureCanUseTool(&Options{CLIPath: "c", CanUseTool: func(ctx Ctx, n string, i map[string]any, p ToolPermissionContext) (PermissionResult, error) {
		return nil, nil
	}})
	cmd, _ := NewSubprocessTransport(o).buildCommand("linux")
	if !hasArg(cmd, "--permission-prompt-tool=stdio") {
		t.Fatalf("%q", cmd)
	}
}

func TestBuildEnv(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")
	t.Setenv(derivedClientAppEnv, "outer")
	o := &Options{Cwd: "/work", Env: map[string]string{"FOO": "bar", "CLAUDE_CODE_ENTRYPOINT": "custom", "CLAUDE_AGENT_SDK_VERSION": "fake"}, EnableFileCheckpointing: true, ClientApp: String("my-app/1.0")}
	env := map[string]string{}
	for _, kv := range NewSubprocessTransport(o).buildEnv() {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	checks := map[string]string{
		"FOO": "bar", "CLAUDE_CODE_ENTRYPOINT": "custom", "CLAUDE_AGENT_SDK_VERSION": Version, "PWD": "/work",
		"CLAUDE_CODE_ENABLE_SDK_FILE_CHECKPOINTING": "true", sdkReadsSessionStateEnv: "1", explicitClientAppEnv: "my-app/1.0",
	}
	for k, v := range checks {
		if env[k] != v {
			t.Errorf("%s = %q, want %q", k, env[k], v)
		}
	}
	if _, ok := env["CLAUDECODE"]; ok {
		t.Error("CLAUDECODE must be removed")
	}
	if _, ok := env[derivedClientAppEnv]; ok {
		t.Error("derived client app must be removed")
	}
	env = map[string]string{}
	for _, kv := range NewSubprocessTransport(&Options{Env: map[string]string{"claude_code_sdk_reads_session_state": "0"}}).buildEnv() {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	if _, ok := env[sdkReadsSessionStateEnv]; ok || env["CLAUDE_CODE_ENTRYPOINT"] != "sdk-go" {
		t.Errorf("a caller's own value (any case) must win; entrypoint default sdk-go: %v", env["CLAUDE_CODE_ENTRYPOINT"])
	}
}

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{{"2.1.248", "2.1.248", 0}, {"2.1.300", "2.1.248", 1}, {"2.0.9", "2.1.0", -1}, {"10.0.0", "9.9.9", 1}, {"garbage", "1.0.0", -1}} {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("%s vs %s = %d", c.a, c.b, got)
		}
	}
}
