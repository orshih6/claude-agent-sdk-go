package claude

// Port of claude-agent-sdk-python tests/test_sessions.py.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// Fixtures
// ---------------------------------------------------------------------------

// sessPyDumps serialises v like Python's json.dumps: ", " / ": " separators
// by default, ",", ":" when compact. Objects put "type" first (every fixture
// builds its dicts that way), then the other keys sorted. HTML characters are
// not escaped, as in Python.
func sessPyDumps(v any, compact bool) string {
	comma, colon := ", ", ": "
	if compact {
		comma, colon = ",", ":"
	}
	var enc func(v any) string
	scalar := func(v any) string {
		var buf bytes.Buffer
		e := json.NewEncoder(&buf)
		e.SetEscapeHTML(false)
		_ = e.Encode(v)
		return strings.TrimRight(buf.String(), "\n")
	}
	enc = func(v any) string {
		switch x := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				if k != "type" {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			if _, ok := x["type"]; ok {
				keys = append([]string{"type"}, keys...)
			}
			parts := make([]string, 0, len(keys))
			for _, k := range keys {
				parts = append(parts, scalar(k)+colon+enc(x[k]))
			}
			return "{" + strings.Join(parts, comma) + "}"
		case []any:
			parts := make([]string, 0, len(x))
			for _, e := range x {
				parts = append(parts, enc(e))
			}
			return "[" + strings.Join(parts, comma) + "]"
		case []map[string]any:
			parts := make([]string, 0, len(x))
			for _, e := range x {
				parts = append(parts, enc(e))
			}
			return "[" + strings.Join(parts, comma) + "]"
		default:
			return scalar(v)
		}
	}
	return enc(v)
}

func sessDumps(v any) string        { return sessPyDumps(v, false) }
func sessDumpsCompact(v any) string { return sessPyDumps(v, true) }

// sessConfigDir creates <tmp>/.claude/projects and points CLAUDE_CONFIG_DIR
// at <tmp>/.claude. It returns (configDir, tmp).
func sessConfigDir(t *testing.T) (string, string) {
	t.Helper()
	tmp := t.TempDir()
	cfg := filepath.Join(tmp, ".claude")
	if err := os.MkdirAll(filepath.Join(cfg, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	return cfg, tmp
}

func sessRealpath(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func sessWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sessMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

type sessFileOpts struct {
	sessionID   string
	firstPrompt *string
	summary     *string
	customTitle *string
	gitBranch   *string
	cwd         *string
	isSidechain bool
	isMetaOnly  bool
	mtime       float64 // seconds; 0 = leave as is
}

func sessStr(s string) *string { return &s }

// sessMakeSessionFile is _make_session_file: it writes a .jsonl session and
// returns (sessionID, path).
func sessMakeSessionFile(t *testing.T, projectDir string, o sessFileOpts) (string, string) {
	t.Helper()
	sid := o.sessionID
	if sid == "" {
		sid = NewUUID()
	}
	path := filepath.Join(projectDir, sid+".jsonl")
	firstPrompt := "Hello Claude"
	if o.firstPrompt != nil {
		firstPrompt = *o.firstPrompt
	}
	first := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": firstPrompt}}
	if o.cwd != nil {
		first["cwd"] = *o.cwd
	}
	if o.gitBranch != nil {
		first["gitBranch"] = *o.gitBranch
	}
	if o.isSidechain {
		first["isSidechain"] = true
	}
	if o.isMetaOnly {
		first["isMeta"] = true
	}
	lines := []string{
		sessDumps(first),
		sessDumps(map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": "Hi there!"}}),
	}
	tail := map[string]any{"type": "summary"}
	if o.summary != nil {
		tail["summary"] = *o.summary
	}
	if o.customTitle != nil {
		tail["customTitle"] = *o.customTitle
	}
	if o.gitBranch != nil {
		tail["gitBranch"] = *o.gitBranch
	}
	lines = append(lines, sessDumps(tail))
	sessWrite(t, path, strings.Join(lines, "\n")+"\n")
	if o.mtime != 0 {
		mt := time.Unix(0, int64(o.mtime*1e9))
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	return sid, path
}

// sessMakeProjectDir is _make_project_dir.
func sessMakeProjectDir(t *testing.T, configDir, projectPath string) string {
	t.Helper()
	d := filepath.Join(configDir, "projects", sanitizePath(projectPath))
	sessMkdir(t, d)
	return d
}

// sessProject creates <tmp>/<name> and its project dir; returns
// (projectPath, projectDir).
func sessProject(t *testing.T, cfg, tmp, name string) (string, string) {
	t.Helper()
	p := filepath.Join(tmp, name)
	sessMkdir(t, p)
	return p, sessMakeProjectDir(t, cfg, sessRealpath(t, p))
}

func sessListDir(dir string) []SessionInfo {
	return ListSessions(ListSessionsOptions{Directory: dir, ExcludeWorktrees: true})
}

// ---------------------------------------------------------------------------
// Helper function tests
// ---------------------------------------------------------------------------

func TestSessions_Helpers_ValidateUUIDValid(t *testing.T) {
	if !validUUID("550e8400-e29b-41d4-a716-446655440000") || !validUUID("550E8400-E29B-41D4-A716-446655440000") {
		t.Fatal("valid UUIDs rejected")
	}
}

func TestSessions_Helpers_ValidateUUIDInvalid(t *testing.T) {
	for _, s := range []string{"not-a-uuid", "", "550e8400-e29b-41d4-a716"} {
		if validUUID(s) {
			t.Errorf("validUUID(%q) = true", s)
		}
	}
}

func TestSessions_Helpers_SanitizePathBasic(t *testing.T) {
	if got := sanitizePath("/Users/foo/my-project"); got != "-Users-foo-my-project" {
		t.Errorf("got %q", got)
	}
	if got := sanitizePath("plugin:name:server"); got != "plugin-name-server" {
		t.Errorf("got %q", got)
	}
}

func TestSessions_Helpers_SanitizePathLong(t *testing.T) {
	longPath := strings.Repeat("/x", 150)
	result := sanitizePath(longPath)
	if len(result) <= 200 {
		t.Fatalf("len %d", len(result))
	}
	if !strings.HasPrefix(result, "-x-x") {
		t.Errorf("prefix: %q", result[:10])
	}
	if !strings.Contains(result[200:], "-") {
		t.Errorf("no hash suffix: %q", result[200:])
	}
}

func TestSessions_Helpers_SimpleHashDeterministic(t *testing.T) {
	if simpleHash("hello") != simpleHash("hello") {
		t.Error("not deterministic")
	}
	if simpleHash("hello") == simpleHash("world") {
		t.Error("collision")
	}
}

func TestSessions_Helpers_SimpleHashZero(t *testing.T) {
	if got := simpleHash(""); got != "0" {
		t.Errorf("got %q", got)
	}
}

func TestSessions_Helpers_ExtractJSONStringFieldSimple(t *testing.T) {
	text := `{"foo":"bar","baz":"qux"}`
	if got := extractJSONStringField(text, "foo", false); got != "bar" {
		t.Errorf("foo: %q", got)
	}
	if got := extractJSONStringField(text, "baz", false); got != "qux" {
		t.Errorf("baz: %q", got)
	}
	if got := extractJSONStringField(text, "missing", false); got != "" {
		t.Errorf("missing: %q", got)
	}
}

func TestSessions_Helpers_ExtractJSONStringFieldWithSpace(t *testing.T) {
	if got := extractJSONStringField(`{"foo": "bar"}`, "foo", false); got != "bar" {
		t.Errorf("got %q", got)
	}
}

func TestSessions_Helpers_ExtractJSONStringFieldEscaped(t *testing.T) {
	if got := extractJSONStringField(`{"foo":"bar\"baz"}`, "foo", false); got != `bar"baz` {
		t.Errorf("got %q", got)
	}
}

func TestSessions_Helpers_ExtractLastJSONStringField(t *testing.T) {
	text := "{\"summary\":\"first\"}\n{\"summary\":\"second\"}\n{\"summary\":\"third\"}"
	if got := extractJSONStringField(text, "summary", true); got != "third" {
		t.Errorf("got %q", got)
	}
}

func TestSessions_Helpers_ExtractFirstPromptSimple(t *testing.T) {
	head := sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": "Hello!"}}) + "\n"
	if got := extractFirstPromptFromHead(head); got != "Hello!" {
		t.Errorf("got %q", got)
	}
}

func TestSessions_Helpers_ExtractFirstPromptSkipsMeta(t *testing.T) {
	head := sessDumps(map[string]any{"type": "user", "isMeta": true, "message": map[string]any{"content": "meta"}}) + "\n" +
		sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": "real prompt"}}) + "\n"
	if got := extractFirstPromptFromHead(head); got != "real prompt" {
		t.Errorf("got %q", got)
	}
}

func TestSessions_Helpers_ExtractFirstPromptSkipsToolResult(t *testing.T) {
	head := sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "content": "x"}}}}) + "\n" +
		sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": "actual prompt"}}) + "\n"
	if got := extractFirstPromptFromHead(head); got != "actual prompt" {
		t.Errorf("got %q", got)
	}
}

func TestSessions_Helpers_ExtractFirstPromptContentBlocks(t *testing.T) {
	head := sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "block prompt"}}}}) + "\n"
	if got := extractFirstPromptFromHead(head); got != "block prompt" {
		t.Errorf("got %q", got)
	}
}

func TestSessions_Helpers_ExtractFirstPromptTruncates(t *testing.T) {
	head := sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": strings.Repeat("x", 300)}}) + "\n"
	got := extractFirstPromptFromHead(head)
	if n := utf8.RuneCountInString(got); n > 201 {
		t.Errorf("len %d", n)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("no ellipsis: %q", got)
	}
}

func TestSessions_Helpers_ExtractFirstPromptCommandFallback(t *testing.T) {
	head := sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": "<command-name>/help</command-name>stuff"}}) + "\n"
	if got := extractFirstPromptFromHead(head); got != "/help" {
		t.Errorf("got %q", got)
	}
}

func TestSessions_Helpers_ExtractFirstPromptEmpty(t *testing.T) {
	if got := extractFirstPromptFromHead(""); got != "" {
		t.Errorf("got %q", got)
	}
	if got := extractFirstPromptFromHead("{\"type\":\"assistant\"}\n"); got != "" {
		t.Errorf("got %q", got)
	}
}

// ---------------------------------------------------------------------------
// ListSessions
// ---------------------------------------------------------------------------

func TestSessions_ListSessions_EmptyProjectsDir(t *testing.T) {
	sessConfigDir(t)
	if got := ListSessions(ListSessionsOptions{}); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_ListSessions_NoConfigDir(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "nonexistent"))
	if got := ListSessions(ListSessionsOptions{}); got == nil || len(got) != 0 {
		t.Fatalf("got %#v", got)
	}
}

func TestSessions_ListSessions_SingleSession(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "my-project")
	sid, _ := sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("What is 2+2?"), gitBranch: sessStr("main"), cwd: sessStr(projectPath)})

	sessions := sessListDir(projectPath)
	if len(sessions) != 1 {
		t.Fatalf("got %d sessions", len(sessions))
	}
	s := sessions[0]
	if s.SessionID != sid || s.FirstPrompt != "What is 2+2?" || s.Summary != "What is 2+2?" ||
		s.GitBranch != "main" || s.Cwd != projectPath || s.FileSize <= 0 || s.LastModified <= 0 || s.CustomTitle != "" {
		t.Fatalf("unexpected %+v", s)
	}
}

func TestSessions_ListSessions_CustomTitleWinsSummary(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("original question"), summary: sessStr("auto summary"), customTitle: sessStr("My Custom Title")})

	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].Summary != "My Custom Title" || s[0].CustomTitle != "My Custom Title" || s[0].FirstPrompt != "original question" {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_ListSessions_SummaryWinsFirstPrompt(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("question"), summary: sessStr("better summary")})

	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].Summary != "better summary" || s[0].CustomTitle != "" {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_ListSessions_MultipleSortedByMtime(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	old, _ := sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("old"), mtime: 1000})
	nw, _ := sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("new"), mtime: 3000})
	mid, _ := sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("mid"), mtime: 2000})

	s := sessListDir(projectPath)
	if len(s) != 3 {
		t.Fatalf("got %d", len(s))
	}
	if ids := []string{s[0].SessionID, s[1].SessionID, s[2].SessionID}; !reflect.DeepEqual(ids, []string{nw, mid, old}) {
		t.Fatalf("order %v", ids)
	}
	if s[0].LastModified != 3_000_000 || s[1].LastModified != 2_000_000 || s[2].LastModified != 1_000_000 {
		t.Fatalf("mtimes %d %d %d", s[0].LastModified, s[1].LastModified, s[2].LastModified)
	}
}

func TestSessions_ListSessions_Limit(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	for i := 0; i < 5; i++ {
		sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr(fmt.Sprintf("prompt %d", i)), mtime: 1000 + float64(i)})
	}
	s := ListSessions(ListSessionsOptions{Directory: projectPath, Limit: 2, ExcludeWorktrees: true})
	if len(s) != 2 || s[0].LastModified < s[1].LastModified {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_ListSessions_OffsetPagination(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	for i := 0; i < 5; i++ {
		sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr(fmt.Sprintf("prompt %d", i)), mtime: 1000 + float64(i)})
	}
	page1 := ListSessions(ListSessionsOptions{Directory: projectPath, Limit: 2, Offset: 0, ExcludeWorktrees: true})
	page2 := ListSessions(ListSessionsOptions{Directory: projectPath, Limit: 2, Offset: 2, ExcludeWorktrees: true})
	if len(page1) != 2 || len(page2) != 2 {
		t.Fatalf("lens %d %d", len(page1), len(page2))
	}
	ids1 := map[string]bool{page1[0].SessionID: true, page1[1].SessionID: true}
	for _, s := range page2 {
		if ids1[s.SessionID] {
			t.Fatalf("pages overlap on %s", s.SessionID)
		}
	}
	if page1[0].LastModified <= page2[0].LastModified {
		t.Fatal("page1 not newer than page2")
	}
	if empty := ListSessions(ListSessionsOptions{Directory: projectPath, Offset: 100, ExcludeWorktrees: true}); len(empty) != 0 {
		t.Fatalf("offset 100: %d", len(empty))
	}
}

func TestSessions_ListSessions_FiltersSidechain(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("normal")})
	sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("sidechain"), isSidechain: true})
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].FirstPrompt != "normal" {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_ListSessions_FiltersEmptySessions(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("ignored meta"), isMetaOnly: true})
	sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("real content")})
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].FirstPrompt != "real content" {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_ListSessions_FiltersNonUUIDFilenames(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sessWrite(t, filepath.Join(projectDir, "not-a-uuid.jsonl"), sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": "x"}})+"\n")
	sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("valid session")})
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].FirstPrompt != "valid session" {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_ListSessions_IgnoresNonJSONLFiles(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sessWrite(t, filepath.Join(projectDir, "README.md"), "not a session")
	sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("session")})
	if s := sessListDir(projectPath); len(s) != 1 {
		t.Fatalf("got %d", len(s))
	}
}

func TestSessions_ListSessions_ListAllSessions(t *testing.T) {
	cfg, _ := sessConfigDir(t)
	p1 := sessMakeProjectDir(t, cfg, "/some/path/one")
	p2 := sessMakeProjectDir(t, cfg, "/some/path/two")
	sessMakeSessionFile(t, p1, sessFileOpts{firstPrompt: sessStr("from proj1"), mtime: 1000})
	sessMakeSessionFile(t, p2, sessFileOpts{firstPrompt: sessStr("from proj2"), mtime: 2000})
	s := ListSessions(ListSessionsOptions{})
	if len(s) != 2 || s[0].FirstPrompt != "from proj2" || s[1].FirstPrompt != "from proj1" {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_ListSessions_ListAllSessionsDedupes(t *testing.T) {
	cfg, _ := sessConfigDir(t)
	p1 := sessMakeProjectDir(t, cfg, "/path/one")
	p2 := sessMakeProjectDir(t, cfg, "/path/two")
	shared := NewUUID()
	sessMakeSessionFile(t, p1, sessFileOpts{sessionID: shared, firstPrompt: sessStr("older"), mtime: 1000})
	sessMakeSessionFile(t, p2, sessFileOpts{sessionID: shared, firstPrompt: sessStr("newer"), mtime: 2000})
	s := ListSessions(ListSessionsOptions{})
	if len(s) != 1 || s[0].FirstPrompt != "newer" || s[0].LastModified != 2_000_000 {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_ListSessions_NonexistentProjectDir(t *testing.T) {
	_, tmp := sessConfigDir(t)
	p := filepath.Join(tmp, "never-used")
	sessMkdir(t, p)
	if s := sessListDir(p); s == nil || len(s) != 0 {
		t.Fatalf("got %#v", s)
	}
}

func TestSessions_ListSessions_EmptyFileFiltered(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sessWrite(t, filepath.Join(projectDir, NewUUID()+".jsonl"), "")
	if s := sessListDir(projectPath); len(s) != 0 {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_ListSessions_IncludeWorktreesDisabled(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath := filepath.Join(tmp, "main-proj")
	sessMkdir(t, projectPath)
	canonical := sessRealpath(t, projectPath)
	mainDir := sessMakeProjectDir(t, cfg, canonical)
	sessMakeSessionFile(t, mainDir, sessFileOpts{firstPrompt: sessStr("main session")})
	other := sessMakeProjectDir(t, cfg, canonical+"-worktree")
	sessMakeSessionFile(t, other, sessFileOpts{firstPrompt: sessStr("worktree session")})

	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].FirstPrompt != "main session" {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_ListSessions_LimitZeroReturnsAll(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	for i := 0; i < 3; i++ {
		sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr(fmt.Sprintf("p%d", i))})
	}
	if s := ListSessions(ListSessionsOptions{Directory: projectPath, Limit: 0, ExcludeWorktrees: true}); len(s) != 3 {
		t.Fatalf("got %d", len(s))
	}
}

func TestSessions_ListSessions_CwdFallbackToProjectPath(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath := filepath.Join(tmp, "proj")
	sessMkdir(t, projectPath)
	canonical := sessRealpath(t, projectPath)
	projectDir := sessMakeProjectDir(t, cfg, canonical)
	sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("no cwd field")})
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].Cwd != canonical {
		t.Fatalf("got %+v, want cwd %q", s, canonical)
	}
}

func TestSessions_ListSessions_GitBranchFromTailPreferred(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	lines := []string{
		sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": "hello"}, "gitBranch": "old-branch"}),
		sessDumps(map[string]any{"type": "summary", "gitBranch": "new-branch"}),
	}
	sessWrite(t, filepath.Join(projectDir, sid+".jsonl"), strings.Join(lines, "\n")+"\n")
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].GitBranch != "new-branch" {
		t.Fatalf("got %+v", s)
	}
}

// ---------------------------------------------------------------------------
// SessionInfo type (dataclass defaults map to Go zero values)
// ---------------------------------------------------------------------------

func TestSessions_SessionInfoType_CreationRequiredFields(t *testing.T) {
	info := SessionInfo{SessionID: "abc", Summary: "test", LastModified: 1000, FileSize: 42}
	if info.SessionID != "abc" || info.Summary != "test" || info.LastModified != 1000 || info.FileSize != 42 {
		t.Fatalf("%+v", info)
	}
	if info.CustomTitle != "" || info.FirstPrompt != "" || info.GitBranch != "" || info.Cwd != "" {
		t.Fatalf("defaults not zero: %+v", info)
	}
}

func TestSessions_SessionInfoType_CreationAllFields(t *testing.T) {
	info := SessionInfo{SessionID: "abc", Summary: "test", LastModified: 1000, FileSize: 42, CustomTitle: "title", FirstPrompt: "prompt", GitBranch: "main", Cwd: "/foo"}
	if info.CustomTitle != "title" || info.FirstPrompt != "prompt" || info.GitBranch != "main" || info.Cwd != "/foo" {
		t.Fatalf("%+v", info)
	}
}

// ---------------------------------------------------------------------------
// GetSessionMessages helpers
// ---------------------------------------------------------------------------

// sessEntry is _make_transcript_entry. parent "" is None (null).
func sessEntry(typ, id, parent, sid string, content any, extras ...any) map[string]any {
	e := map[string]any{"type": typ, "uuid": id, "parentUuid": nil, "sessionId": sid}
	if parent != "" {
		e["parentUuid"] = parent
	}
	if content != nil {
		role := "user"
		if typ == "user" || typ == "assistant" {
			role = typ
		}
		e["message"] = map[string]any{"role": role, "content": content}
	}
	for i := 0; i+1 < len(extras); i += 2 {
		e[extras[i].(string)] = extras[i+1]
	}
	return e
}

func sessWriteTranscript(t *testing.T, projectDir, sid string, entries []map[string]any) {
	t.Helper()
	lines := make([]string, len(entries))
	for i, e := range entries {
		lines[i] = sessDumps(e)
	}
	sessWrite(t, filepath.Join(projectDir, sid+".jsonl"), strings.Join(lines, "\n")+"\n")
}

// sessParallelToolTurn is _parallel_tool_turn.
func sessParallelToolTurn(sid, parentUUID string, tools int, resultOrder []int) ([]map[string]any, []map[string]any) {
	var calls []map[string]any
	for i := 0; i < tools; i++ {
		parent := parentUUID
		if len(calls) > 0 {
			parent = calls[len(calls)-1]["uuid"].(string)
		}
		call := sessEntry("assistant", fmt.Sprintf("call-%d", i), parent, sid,
			[]any{map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_%d", i), "name": "Read", "input": map[string]any{}}},
			"timestamp", fmt.Sprintf("2026-01-01T00:00:01.%03dZ", i))
		call["message"].(map[string]any)["id"] = "msg_parallel"
		calls = append(calls, call)
	}
	var results []map[string]any
	for position, i := range resultOrder {
		results = append(results, sessEntry("user", fmt.Sprintf("result-%d", i), fmt.Sprintf("call-%d", i), sid,
			[]any{map[string]any{"type": "tool_result", "tool_use_id": fmt.Sprintf("toolu_%d", i), "content": "ok"}},
			"sourceToolAssistantUUID", fmt.Sprintf("call-%d", i),
			"timestamp", fmt.Sprintf("2026-01-01T00:00:02.%03dZ", position)))
	}
	return calls, results
}

// sessBlockIDs is _block_ids.
func sessBlockIDs(msgs []SessionMessage, blockType, field string) []any {
	out := []any{}
	for _, m := range msgs {
		content, ok := m.Message.(map[string]any)["content"].([]any)
		if !ok {
			continue
		}
		for _, b := range content {
			bm := b.(map[string]any)
			if bm["type"] == blockType {
				out = append(out, bm[field])
			}
		}
	}
	return out
}

func sessUUIDs(msgs []SessionMessage) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.UUID
	}
	return out
}

func sessEntryUUIDs(entries []tentry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i], _ = e["uuid"].(string)
	}
	return out
}

func sessConcat(parts ...[]map[string]any) []map[string]any {
	var out []map[string]any
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func sessCopy(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// ---------------------------------------------------------------------------
// GetSessionMessages
// ---------------------------------------------------------------------------

func TestSessions_GetSessionMessages_InvalidSessionID(t *testing.T) {
	sessConfigDir(t)
	for _, id := range []string{"not-a-uuid", ""} {
		if got := GetSessionMessages(id, "", 0, 0); got == nil || len(got) != 0 {
			t.Errorf("%q: %#v", id, got)
		}
	}
}

func TestSessions_GetSessionMessages_NonexistentSession(t *testing.T) {
	sessConfigDir(t)
	if got := GetSessionMessages(NewUUID(), "", 0, 0); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_GetSessionMessages_NoConfigDir(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "nonexistent"))
	if got := GetSessionMessages(NewUUID(), "", 0, 0); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_GetSessionMessages_SimpleChain(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	u1, a1, u2, a2 := NewUUID(), NewUUID(), NewUUID(), NewUUID()
	sessWriteTranscript(t, projectDir, sid, []map[string]any{
		sessEntry("user", u1, "", sid, "hello"),
		sessEntry("assistant", a1, u1, sid, "hi!"),
		sessEntry("user", u2, a1, sid, "thanks"),
		sessEntry("assistant", a2, u2, sid, "welcome"),
	})
	m := GetSessionMessages(sid, projectPath, 0, 0)
	if len(m) != 4 {
		t.Fatalf("got %d", len(m))
	}
	if m[0].Type != "user" || m[0].UUID != u1 || m[0].SessionID != sid || m[0].ParentToolUseID != "" ||
		!reflect.DeepEqual(m[0].Message, map[string]any{"role": "user", "content": "hello"}) {
		t.Errorf("m0 %+v", m[0])
	}
	if m[1].Type != "assistant" || m[1].UUID != a1 || !reflect.DeepEqual(m[1].Message, map[string]any{"role": "assistant", "content": "hi!"}) {
		t.Errorf("m1 %+v", m[1])
	}
	if m[2].Type != "user" || m[2].UUID != u2 || m[3].Type != "assistant" || m[3].UUID != a2 {
		t.Errorf("m2/m3 %+v %+v", m[2], m[3])
	}
}

func TestSessions_GetSessionMessages_FiltersMeta(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	u1, meta, a1 := NewUUID(), NewUUID(), NewUUID()
	sessWriteTranscript(t, projectDir, sid, []map[string]any{
		sessEntry("user", u1, "", sid, "hello"),
		sessEntry("user", meta, u1, sid, "meta", "isMeta", true),
		sessEntry("assistant", a1, meta, sid, "hi"),
	})
	if got := sessUUIDs(GetSessionMessages(sid, projectPath, 0, 0)); !reflect.DeepEqual(got, []string{u1, a1}) {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_GetSessionMessages_FiltersNonUserAssistant(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	u1, prog, a1 := NewUUID(), NewUUID(), NewUUID()
	sessWriteTranscript(t, projectDir, sid, []map[string]any{
		sessEntry("user", u1, "", sid, "hello"),
		sessEntry("progress", prog, u1, sid, nil),
		sessEntry("assistant", a1, prog, sid, "hi"),
	})
	if got := sessUUIDs(GetSessionMessages(sid, projectPath, 0, 0)); !reflect.DeepEqual(got, []string{u1, a1}) {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_GetSessionMessages_KeepsCompactSummary(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	u1, a1 := NewUUID(), NewUUID()
	sessWriteTranscript(t, projectDir, sid, []map[string]any{
		sessEntry("user", u1, "", sid, "compact summary", "isCompactSummary", true),
		sessEntry("assistant", a1, u1, sid, "hi"),
	})
	m := GetSessionMessages(sid, projectPath, 0, 0)
	if len(m) != 2 || m[0].UUID != u1 {
		t.Fatalf("got %v", sessUUIDs(m))
	}
}

func TestSessions_GetSessionMessages_LimitAndOffset(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	uuids := make([]string, 6)
	var entries []map[string]any
	for i := range uuids {
		uuids[i] = NewUUID()
		parent := ""
		if i > 0 {
			parent = uuids[i-1]
		}
		typ := "user"
		if i%2 == 1 {
			typ = "assistant"
		}
		entries = append(entries, sessEntry(typ, uuids[i], parent, sid, fmt.Sprintf("m%d", i)))
	}
	sessWriteTranscript(t, projectDir, sid, entries)

	if n := len(GetSessionMessages(sid, projectPath, 0, 0)); n != 6 {
		t.Fatalf("all: %d", n)
	}
	if got := sessUUIDs(GetSessionMessages(sid, projectPath, 2, 0)); !reflect.DeepEqual(got, uuids[:2]) {
		t.Errorf("limit 2: %v", got)
	}
	if got := sessUUIDs(GetSessionMessages(sid, projectPath, 2, 2)); !reflect.DeepEqual(got, uuids[2:4]) {
		t.Errorf("limit 2 offset 2: %v", got)
	}
	if got := sessUUIDs(GetSessionMessages(sid, projectPath, 0, 4)); !reflect.DeepEqual(got, uuids[4:]) {
		t.Errorf("offset 4: %v", got)
	}
	if n := len(GetSessionMessages(sid, projectPath, 0, 0)); n != 6 {
		t.Errorf("limit 0: %d", n)
	}
	if got := GetSessionMessages(sid, projectPath, 0, 100); got == nil || len(got) != 0 {
		t.Errorf("offset 100: %#v", got)
	}
}

func TestSessions_GetSessionMessages_PicksMainChainOverSidechain(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	root, mainLeaf, sideLeaf := NewUUID(), NewUUID(), NewUUID()
	sessWriteTranscript(t, projectDir, sid, []map[string]any{
		sessEntry("user", root, "", sid, "root"),
		sessEntry("assistant", mainLeaf, root, sid, "main"),
		sessEntry("assistant", sideLeaf, root, sid, "side", "isSidechain", true),
	})
	if got := sessUUIDs(GetSessionMessages(sid, projectPath, 0, 0)); !reflect.DeepEqual(got, []string{root, mainLeaf}) {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_GetSessionMessages_PicksLatestLeafByFilePosition(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	root, oldLeaf, newLeaf := NewUUID(), NewUUID(), NewUUID()
	sessWriteTranscript(t, projectDir, sid, []map[string]any{
		sessEntry("user", root, "", sid, "root"),
		sessEntry("assistant", oldLeaf, root, sid, "old"),
		sessEntry("assistant", newLeaf, root, sid, "new"),
	})
	if got := sessUUIDs(GetSessionMessages(sid, projectPath, 0, 0)); !reflect.DeepEqual(got, []string{root, newLeaf}) {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_GetSessionMessages_TerminalNonMessageWalkedBack(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	u1, a1, prog := NewUUID(), NewUUID(), NewUUID()
	sessWriteTranscript(t, projectDir, sid, []map[string]any{
		sessEntry("user", u1, "", sid, "hi"),
		sessEntry("assistant", a1, u1, sid, "hello"),
		sessEntry("progress", prog, a1, sid, nil),
	})
	if got := sessUUIDs(GetSessionMessages(sid, projectPath, 0, 0)); !reflect.DeepEqual(got, []string{u1, a1}) {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_GetSessionMessages_CorruptLinesSkipped(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	u1, a1 := NewUUID(), NewUUID()
	lines := []string{
		sessDumps(sessEntry("user", u1, "", sid, "hi")),
		"not valid json {{{",
		"",
		sessDumps(sessEntry("assistant", a1, u1, sid, "hello")),
	}
	sessWrite(t, filepath.Join(projectDir, sid+".jsonl"), strings.Join(lines, "\n")+"\n")
	if n := len(GetSessionMessages(sid, projectPath, 0, 0)); n != 2 {
		t.Fatalf("got %d", n)
	}
}

func TestSessions_GetSessionMessages_SearchAllProjectsWhenNoDir(t *testing.T) {
	cfg, _ := sessConfigDir(t)
	sessMakeProjectDir(t, cfg, "/path/one")
	proj2 := sessMakeProjectDir(t, cfg, "/path/two")
	sid := NewUUID()
	u1, a1 := NewUUID(), NewUUID()
	sessWriteTranscript(t, proj2, sid, []map[string]any{
		sessEntry("user", u1, "", sid, "hi"),
		sessEntry("assistant", a1, u1, sid, "hello"),
	})
	m := GetSessionMessages(sid, "", 0, 0)
	if len(m) != 2 || m[0].UUID != u1 {
		t.Fatalf("got %v", sessUUIDs(m))
	}
}

func TestSessions_GetSessionMessages_CycleDetection(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	u1, a1 := NewUUID(), NewUUID()
	sessWriteTranscript(t, projectDir, sid, []map[string]any{
		sessEntry("user", u1, a1, sid, "hi"),
		sessEntry("assistant", a1, u1, sid, "hello"),
	})
	if got := GetSessionMessages(sid, projectPath, 0, 0); got == nil || len(got) != 0 {
		t.Fatalf("got %#v", got)
	}
}

func TestSessions_GetSessionMessages_EmptyTranscriptFile(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	sessWrite(t, filepath.Join(projectDir, sid+".jsonl"), "")
	if got := GetSessionMessages(sid, projectPath, 0, 0); got == nil || len(got) != 0 {
		t.Fatalf("got %#v", got)
	}
}

func TestSessions_GetSessionMessages_IgnoresNonTranscriptTypes(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	u1, a1 := NewUUID(), NewUUID()
	lines := []string{
		sessDumps(sessEntry("user", u1, "", sid, "hi")),
		sessDumps(map[string]any{"type": "summary", "summary": "A nice chat"}),
		sessDumps(sessEntry("assistant", a1, u1, sid, "hello")),
	}
	sessWrite(t, filepath.Join(projectDir, sid+".jsonl"), strings.Join(lines, "\n")+"\n")
	if n := len(GetSessionMessages(sid, projectPath, 0, 0)); n != 2 {
		t.Fatalf("got %d", n)
	}
}

func TestSessions_GetSessionMessages_ParallelToolCallsKeepEveryCallAndResult(t *testing.T) {
	for _, order := range [][]int{{0, 1, 2}, {2, 1, 0}, {1, 2, 0}, {0, 2, 1}} {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			cfg, tmp := sessConfigDir(t)
			projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
			sid := NewUUID()
			calls, results := sessParallelToolTurn(sid, "prompt", 3, order)
			entries := sessConcat(
				[]map[string]any{sessEntry("user", "prompt", "", sid, "read them")},
				calls, results,
				[]map[string]any{sessEntry("assistant", "answer", results[len(results)-1]["uuid"].(string), sid, "done")},
			)
			sessWriteTranscript(t, projectDir, sid, entries)

			m := GetSessionMessages(sid, projectPath, 0, 0)
			if got := sessBlockIDs(m, "tool_use", "id"); !reflect.DeepEqual(got, []any{"toolu_0", "toolu_1", "toolu_2"}) {
				t.Errorf("call ids %v", got)
			}
			resultIDs := sessBlockIDs(m, "tool_result", "tool_use_id")
			rs := make([]string, len(resultIDs))
			for i, r := range resultIDs {
				rs[i] = r.(string)
			}
			sort.Strings(rs)
			if !reflect.DeepEqual(rs, []string{"toolu_0", "toolu_1", "toolu_2"}) {
				t.Errorf("result ids %v", rs)
			}
			uniq := map[string]bool{}
			for _, x := range m {
				uniq[x.UUID] = true
			}
			if len(uniq) != len(m) || len(m) != 8 {
				t.Fatalf("uuids %v", sessUUIDs(m))
			}
			if m[0].UUID != "prompt" || m[len(m)-1].UUID != "answer" {
				t.Errorf("ends %v", sessUUIDs(m))
			}
			var types []string
			for _, x := range m[1:7] {
				types = append(types, x.Type)
			}
			if !reflect.DeepEqual(types, []string{"assistant", "assistant", "assistant", "user", "user", "user"}) {
				t.Errorf("types %v", types)
			}
		})
	}
}

func TestSessions_GetSessionMessages_ParallelToolCallsAsLastTurn(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	calls, results := sessParallelToolTurn(sid, "prompt", 2, []int{1, 0})
	sessWriteTranscript(t, projectDir, sid, sessConcat([]map[string]any{sessEntry("user", "prompt", "", sid, "read them")}, calls, results))
	got := sessUUIDs(GetSessionMessages(sid, projectPath, 0, 0))
	if want := []string{"prompt", "call-0", "call-1", "result-1", "result-0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestSessions_GetSessionMessages_ParallelToolCallsLimitOffset(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	calls, results := sessParallelToolTurn(sid, "prompt", 3, []int{0, 1, 2})
	sessWriteTranscript(t, projectDir, sid, sessConcat(
		[]map[string]any{sessEntry("user", "prompt", "", sid, "read them")}, calls, results,
		[]map[string]any{sessEntry("assistant", "answer", "result-2", sid, "k")}))
	got := sessUUIDs(GetSessionMessages(sid, projectPath, 3, 4))
	if want := []string{"result-0", "result-1", "result-2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// ---------------------------------------------------------------------------
// buildConversationChain
// ---------------------------------------------------------------------------

func sessRoot(id string) map[string]any {
	return map[string]any{"type": "user", "uuid": id, "parentUuid": nil}
}

func TestSessions_BuildChain_EmptyInput(t *testing.T) {
	if got := buildConversationChain(nil); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
	if got := buildConversationChain([]tentry{}); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_BuildChain_SingleEntry(t *testing.T) {
	e := sessRoot("a")
	if got := buildConversationChain([]tentry{e}); !reflect.DeepEqual(got, []tentry{e}) {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_BuildChain_LinearChain(t *testing.T) {
	entries := []tentry{
		sessRoot("a"),
		{"type": "assistant", "uuid": "b", "parentUuid": "a"},
		{"type": "user", "uuid": "c", "parentUuid": "b"},
	}
	if got := sessEntryUUIDs(buildConversationChain(entries)); !reflect.DeepEqual(got, []string{"a", "b", "c"}) {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_BuildChain_OnlyProgressEntriesReturnsEmpty(t *testing.T) {
	entries := []tentry{
		{"type": "progress", "uuid": "a", "parentUuid": nil},
		{"type": "progress", "uuid": "b", "parentUuid": "a"},
	}
	if got := buildConversationChain(entries); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_BuildChain_RecoversSiblingCallsDroppedByTheWalk(t *testing.T) {
	calls, results := sessParallelToolTurn("s", "prompt", 3, []int{1, 2, 0})
	entries := sessConcat([]map[string]any{sessRoot("prompt")}, calls, results,
		[]map[string]any{{"type": "assistant", "uuid": "answer", "parentUuid": "result-0"}})
	got := sessEntryUUIDs(buildConversationChain(entries))
	want := []string{"prompt", "call-0", "call-1", "call-2", "result-1", "result-2", "result-0", "answer"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestSessions_BuildChain_RecoveredResultsInCompletionOrder(t *testing.T) {
	calls, results := sessParallelToolTurn("s", "prompt", 3, []int{1, 0, 2})
	entries := sessConcat([]map[string]any{sessRoot("prompt")}, calls, results,
		[]map[string]any{{"type": "assistant", "uuid": "answer", "parentUuid": "result-2"}})
	got := sessEntryUUIDs(buildConversationChain(entries))
	want := []string{"prompt", "call-0", "call-1", "call-2", "result-1", "result-0", "result-2", "answer"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestSessions_BuildChain_RecoveredCallsInTimestampOrder(t *testing.T) {
	calls, results := sessParallelToolTurn("s", "prompt", 3, []int{1, 2, 0})
	entries := sessConcat([]map[string]any{sessRoot("prompt"), calls[0], calls[2], calls[1]}, results,
		[]map[string]any{{"type": "assistant", "uuid": "answer", "parentUuid": "result-0"}})
	got := sessEntryUUIDs(buildConversationChain(entries))
	if len(got) < 4 || !reflect.DeepEqual(got[1:4], []string{"call-0", "call-1", "call-2"}) {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_BuildChain_SequentialToolCallsUnchanged(t *testing.T) {
	entries := []tentry{
		sessRoot("prompt"),
		{"type": "assistant", "uuid": "call-0", "parentUuid": "prompt", "message": map[string]any{"id": "msg_1", "content": []any{map[string]any{"type": "tool_use", "id": "toolu_0"}}}},
		{"type": "user", "uuid": "result-0", "parentUuid": "call-0", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_0"}}}},
		{"type": "assistant", "uuid": "call-1", "parentUuid": "result-0", "message": map[string]any{"id": "msg_1", "content": []any{map[string]any{"type": "tool_use", "id": "toolu_1"}}}},
		{"type": "user", "uuid": "result-1", "parentUuid": "call-1", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1"}}}},
	}
	if got := buildConversationChain(entries); !reflect.DeepEqual(got, entries) {
		t.Fatalf("got %v", sessEntryUUIDs(got))
	}
}

func TestSessions_BuildChain_AbandonedBranchNotRecovered(t *testing.T) {
	calls, results := sessParallelToolTurn("s", "prompt", 2, []int{0, 1})
	old := tentry{"type": "assistant", "uuid": "old-call", "parentUuid": "prompt", "message": map[string]any{"id": "msg_abandoned", "content": []any{map[string]any{"type": "tool_use", "id": "toolu_old"}}}}
	oldResult := tentry{"type": "user", "uuid": "old-result", "parentUuid": "old-call", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_old"}}}}
	entries := sessConcat([]map[string]any{sessRoot("prompt"), old, oldResult}, calls, results)
	got := sessEntryUUIDs(buildConversationChain(entries))
	if want := []string{"prompt", "call-0", "call-1", "result-0", "result-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestSessions_BuildChain_RecoversResultWhoseParentIsOutsideTheTurn(t *testing.T) {
	calls, results := sessParallelToolTurn("s", "prompt", 2, []int{0, 1})
	results[0]["parentUuid"] = "missing"
	delete(results[0], "sourceToolAssistantUUID")
	entries := sessConcat([]map[string]any{sessRoot("prompt")}, calls, results,
		[]map[string]any{{"type": "assistant", "uuid": "answer", "parentUuid": "result-1"}})
	got := sessEntryUUIDs(buildConversationChain(entries))
	if want := []string{"prompt", "call-0", "call-1", "result-0", "result-1", "answer"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestSessions_BuildChain_DoesNotDuplicateAnAnsweredCall(t *testing.T) {
	calls, results := sessParallelToolTurn("s", "prompt", 2, []int{0, 1})
	dup := sessCopy(results[1])
	dup["uuid"] = "result-1-copy"
	dup["parentUuid"] = "elsewhere"
	delete(dup, "sourceToolAssistantUUID")
	entries := sessConcat([]map[string]any{sessRoot("prompt")}, calls, results,
		[]map[string]any{dup, {"type": "assistant", "uuid": "answer", "parentUuid": "result-1"}})
	got := sessEntryUUIDs(buildConversationChain(entries))
	if want := []string{"prompt", "call-0", "call-1", "result-0", "result-1", "answer"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestSessions_BuildChain_DoesNotPullInAnotherAgentsResult(t *testing.T) {
	calls, results := sessParallelToolTurn("s", "prompt", 2, []int{0, 1})
	results[0]["parentUuid"] = "sidechain-call"
	results[0]["isSidechain"] = true
	results[0]["agentId"] = "agent-1"
	delete(results[0], "sourceToolAssistantUUID")
	entries := sessConcat([]map[string]any{sessRoot("prompt")}, calls, results,
		[]map[string]any{{"type": "assistant", "uuid": "answer", "parentUuid": "result-1"}})
	got := sessEntryUUIDs(buildConversationChain(entries))
	if want := []string{"prompt", "call-0", "call-1", "result-1", "answer"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestSessions_BuildChain_RecoveryToleratesMalformedEntries(t *testing.T) {
	calls, results := sessParallelToolTurn("s", "prompt", 2, []int{0, 1})
	results[0]["timestamp"] = 12345
	entries := sessConcat([]map[string]any{sessRoot("prompt")}, calls, results, []map[string]any{
		{"type": "assistant", "uuid": "no-message", "parentUuid": "result-1"},
		{"type": "assistant", "uuid": "odd", "parentUuid": "no-message", "message": map[string]any{"id": 7, "content": []any{"text", nil, map[string]any{"type": "tool_use"}}}},
		{"type": "user", "uuid": "odd-result", "parentUuid": "odd", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "tool_use_id": 3}}}},
	})
	got := sessEntryUUIDs(buildConversationChain(entries))
	want := []string{"prompt", "call-0", "call-1", "result-0", "result-1", "no-message", "odd", "odd-result"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// ---------------------------------------------------------------------------
// SessionMessage type
// ---------------------------------------------------------------------------

func TestSessions_SessionMessageType_Creation(t *testing.T) {
	m := SessionMessage{Type: "user", UUID: "abc", SessionID: "sess", Message: map[string]any{"role": "user", "content": "hi"}}
	if m.Type != "user" || m.UUID != "abc" || m.SessionID != "sess" || !reflect.DeepEqual(m.Message, map[string]any{"role": "user", "content": "hi"}) {
		t.Fatalf("%+v", m)
	}
	if m.ParentToolUseID != "" || m.ParentAgentID != "" {
		t.Fatalf("parent ids not zero: %+v", m)
	}
}

func TestSessions_SessionMessageType_ParentIDs(t *testing.T) {
	m := SessionMessage{Type: "assistant", UUID: "abc", SessionID: "sess", ParentToolUseID: "toolu_1", ParentAgentID: "agent-1"}
	if m.ParentToolUseID != "toolu_1" || m.ParentAgentID != "agent-1" {
		t.Fatalf("%+v", m)
	}
}

// ---------------------------------------------------------------------------
// Tag extraction
// ---------------------------------------------------------------------------

func sessWriteLines(t *testing.T, projectDir, sid string, lines ...string) {
	t.Helper()
	sessWrite(t, filepath.Join(projectDir, sid+".jsonl"), strings.Join(lines, "\n")+"\n")
}

// sessTagLine is json.dumps({"type": "tag", "tag": tag, "sessionId": sid}, separators=(",", ":")).
func sessTagLine(tag, sid string) string {
	return sessDumpsCompact(map[string]any{"type": "tag", "tag": tag, "sessionId": sid})
}

func sessUserLine(content string) string {
	return sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": content}})
}

func TestSessions_Tag_ExtractedFromTail(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	sessWriteLines(t, projectDir, sid, sessUserLine("hello"), sessTagLine("my-tag", sid))
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].Tag != "my-tag" {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_Tag_LastWins(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	sessWriteLines(t, projectDir, sid, sessUserLine("hello"), sessTagLine("first-tag", sid), sessTagLine("second-tag", sid))
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].Tag != "second-tag" {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_Tag_EmptyStringIsNone(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	sessWriteLines(t, projectDir, sid, sessUserLine("hello"), sessTagLine("old-tag", sid), sessTagLine("", sid))
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].Tag != "" {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_Tag_Absent(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("hello")})
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].Tag != "" {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_Tag_IgnoresToolUseInputs(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	toolUse := sessDumps(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{
		"type": "tool_use", "name": "mcp__docker__build", "input": map[string]any{"tag": "myapp:v2", "context": "."},
	}}}})
	sessWriteLines(t, projectDir, sid, sessUserLine("tag this v1.0"), sessTagLine("real-tag", sid), toolUse)
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].Tag != "real-tag" {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_Tag_NoneWhenOnlyToolUseTag(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	toolUse := sessDumps(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{
		"type": "tool_use", "input": map[string]any{"tag": "prod"},
	}}}})
	sessWriteLines(t, projectDir, sid, sessUserLine("build docker"), toolUse)
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].Tag != "" {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_Tag_ParseSessionInfoFromLiteHelper(t *testing.T) {
	tmp := t.TempDir()
	sid := NewUUID()
	sessWriteLines(t, tmp, sid,
		sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": "test prompt"}, "cwd": "/workspace"}),
		sessTagLine("experiment", sid))
	lite := readSessionLite(filepath.Join(tmp, sid+".jsonl"))
	if lite == nil {
		t.Fatal("lite is nil")
	}
	info := parseSessionInfoFromLite(sid, lite, "/fallback")
	if info == nil || info.SessionID != sid || info.Summary != "test prompt" || info.Tag != "experiment" || info.Cwd != "/workspace" {
		t.Fatalf("got %+v", info)
	}
}

// ---------------------------------------------------------------------------
// CreatedAt extraction
// ---------------------------------------------------------------------------

func TestSessions_CreatedAt_FromISOTimestamp(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	sessWriteLines(t, projectDir, sid,
		sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": "hello"}, "timestamp": "2026-01-15T10:30:00.000Z"}),
		sessDumps(map[string]any{"type": "assistant", "message": map[string]any{"content": "hi"}, "timestamp": "2026-01-15T10:35:00.000Z"}))
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].CreatedAt != 1768473000000 {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_CreatedAt_LeqLastModified(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	sessWriteLines(t, projectDir, sid,
		sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": "hello"}, "timestamp": "2026-01-01T00:00:00.000Z"}))
	mt := time.Unix(1769904000, 0)
	if err := os.Chtimes(filepath.Join(projectDir, sid+".jsonl"), mt, mt); err != nil {
		t.Fatal(err)
	}
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].CreatedAt == 0 || s[0].CreatedAt > s[0].LastModified {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_CreatedAt_WhenFirstLineLacksTimestamp(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	sessWriteLines(t, projectDir, sid,
		sessDumps(map[string]any{"type": "permission-mode", "permissionMode": "acceptEdits"}),
		sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": "hello"}, "timestamp": "2026-01-15T10:30:00.000Z"}))
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].CreatedAt != 1768473000000 {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_CreatedAt_NoneWhenMissing(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("no timestamp")})
	s := sessListDir(projectPath)
	if len(s) != 1 || s[0].CreatedAt != 0 {
		t.Fatalf("got %+v", s)
	}
}

func TestSessions_CreatedAt_NoneOnInvalidFormat(t *testing.T) {
	tmp := t.TempDir()
	sid := NewUUID()
	sessWriteLines(t, tmp, sid,
		sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": "hello"}, "timestamp": "not-a-valid-iso-date"}))
	lite := readSessionLite(filepath.Join(tmp, sid+".jsonl"))
	if lite == nil {
		t.Fatal("lite is nil")
	}
	info := parseSessionInfoFromLite(sid, lite, "")
	if info == nil || info.CreatedAt != 0 {
		t.Fatalf("got %+v", info)
	}
}

func TestSessions_CreatedAt_WithoutZSuffix(t *testing.T) {
	tmp := t.TempDir()
	sid := NewUUID()
	sessWriteLines(t, tmp, sid,
		sessDumps(map[string]any{"type": "user", "message": map[string]any{"content": "hello"}, "timestamp": "2026-01-15T10:30:00+00:00"}))
	lite := readSessionLite(filepath.Join(tmp, sid+".jsonl"))
	if lite == nil {
		t.Fatal("lite is nil")
	}
	info := parseSessionInfoFromLite(sid, lite, "")
	if info == nil || info.CreatedAt != 1768473000000 {
		t.Fatalf("got %+v", info)
	}
}

func TestSessions_CreatedAt_SessionInfoDefault(t *testing.T) {
	info := SessionInfo{SessionID: "abc", Summary: "test", LastModified: 1000, FileSize: 42}
	if info.CreatedAt != 0 {
		t.Fatalf("%+v", info)
	}
}

// ---------------------------------------------------------------------------
// GetSessionInfo
// ---------------------------------------------------------------------------

func TestSessions_GetSessionInfo_InvalidSessionID(t *testing.T) {
	sessConfigDir(t)
	if GetSessionInfo("not-a-uuid", "") != nil || GetSessionInfo("", "") != nil {
		t.Fatal("expected nil")
	}
}

func TestSessions_GetSessionInfo_NonexistentSession(t *testing.T) {
	sessConfigDir(t)
	if GetSessionInfo(NewUUID(), "") != nil {
		t.Fatal("expected nil")
	}
}

func TestSessions_GetSessionInfo_NoConfigDir(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "nonexistent"))
	if GetSessionInfo(NewUUID(), "") != nil {
		t.Fatal("expected nil")
	}
}

func TestSessions_GetSessionInfo_FoundWithDirectory(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid, _ := sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("hello"), gitBranch: sessStr("main")})
	info := GetSessionInfo(sid, projectPath)
	if info == nil || info.SessionID != sid || info.Summary != "hello" || info.GitBranch != "main" {
		t.Fatalf("got %+v", info)
	}
}

func TestSessions_GetSessionInfo_FoundWithoutDirectory(t *testing.T) {
	cfg, _ := sessConfigDir(t)
	projectDir := sessMakeProjectDir(t, cfg, "/some/project")
	sid, _ := sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("search all")})
	info := GetSessionInfo(sid, "")
	if info == nil || info.SessionID != sid || info.Summary != "search all" {
		t.Fatalf("got %+v", info)
	}
}

func TestSessions_GetSessionInfo_ReturnsNoneForSidechain(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid, _ := sessMakeSessionFile(t, projectDir, sessFileOpts{firstPrompt: sessStr("sidechain"), isSidechain: true})
	if info := GetSessionInfo(sid, projectPath); info != nil {
		t.Fatalf("got %+v", info)
	}
}

func TestSessions_GetSessionInfo_DirectoryNotContainingSession(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	_, dirA := sessProject(t, cfg, tmp, "proj-a")
	projectB, _ := sessProject(t, cfg, tmp, "proj-b")
	sid, _ := sessMakeSessionFile(t, dirA, sessFileOpts{firstPrompt: sessStr("in A only")})
	if info := GetSessionInfo(sid, projectB); info != nil {
		t.Fatalf("found in B: %+v", info)
	}
	if GetSessionInfo(sid, "") == nil {
		t.Fatal("not found across all projects")
	}
}

func TestSessions_GetSessionInfo_IncludesTag(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid := NewUUID()
	sessWriteLines(t, projectDir, sid, sessUserLine("hello"), sessTagLine("urgent", sid))
	info := GetSessionInfo(sid, projectPath)
	if info == nil || info.Tag != "urgent" {
		t.Fatalf("got %+v", info)
	}
}

func TestSessions_GetSessionInfo_SessionInfoNewFieldsDefaults(t *testing.T) {
	info := SessionInfo{SessionID: "abc", Summary: "test", LastModified: 1000, FileSize: 42}
	if info.Tag != "" {
		t.Fatalf("%+v", info)
	}
}

// ---------------------------------------------------------------------------
// ListSubagents / GetSubagentMessages helpers
// ---------------------------------------------------------------------------

// sessMakeSessionWithSubagents is _make_session_with_subagents: it returns
// (sessionID, subagentsDir).
func sessMakeSessionWithSubagents(t *testing.T, cfg, projectPath string, agentIDs ...string) (string, string) {
	t.Helper()
	projectDir := sessMakeProjectDir(t, cfg, sessRealpath(t, projectPath))
	sid, _ := sessMakeSessionFile(t, projectDir, sessFileOpts{})
	sub := filepath.Join(projectDir, sid, "subagents")
	sessMkdir(t, sub)
	for _, id := range agentIDs {
		sessWrite(t, filepath.Join(sub, "agent-"+id+".jsonl"), sessDumps(map[string]any{"type": "user", "uuid": "u", "parentUuid": nil})+"\n")
	}
	return sid, sub
}

func sessSubagentProject(t *testing.T, agentIDs ...string) (projectPath, sid, sub string) {
	t.Helper()
	cfg, tmp := sessConfigDir(t)
	projectPath = filepath.Join(tmp, "proj")
	sessMkdir(t, projectPath)
	sid, sub = sessMakeSessionWithSubagents(t, cfg, projectPath, agentIDs...)
	return
}

// ---------------------------------------------------------------------------
// ListSubagents
// ---------------------------------------------------------------------------

func TestSessions_ListSubagents_InvalidSessionID(t *testing.T) {
	sessConfigDir(t)
	for _, id := range []string{"not-a-uuid", ""} {
		if got := ListSubagents(id, ""); got == nil || len(got) != 0 {
			t.Errorf("%q: %#v", id, got)
		}
	}
}

func TestSessions_ListSubagents_NonexistentSession(t *testing.T) {
	sessConfigDir(t)
	if got := ListSubagents(NewUUID(), ""); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_ListSubagents_SessionExistsNoSubagentsDir(t *testing.T) {
	cfg, tmp := sessConfigDir(t)
	projectPath, projectDir := sessProject(t, cfg, tmp, "proj")
	sid, _ := sessMakeSessionFile(t, projectDir, sessFileOpts{})
	if got := ListSubagents(sid, projectPath); got == nil || len(got) != 0 {
		t.Fatalf("got %#v", got)
	}
}

func TestSessions_ListSubagents_EmptySubagentsDir(t *testing.T) {
	projectPath, sid, _ := sessSubagentProject(t)
	if got := ListSubagents(sid, projectPath); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_ListSubagents_HappyPath(t *testing.T) {
	projectPath, sid, _ := sessSubagentProject(t, "abc123", "def456")
	got := ListSubagents(sid, projectPath)
	sort.Strings(got)
	if !reflect.DeepEqual(got, []string{"abc123", "def456"}) {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_ListSubagents_IgnoresNonAgentFiles(t *testing.T) {
	projectPath, sid, sub := sessSubagentProject(t, "keep")
	sessWrite(t, filepath.Join(sub, "agent-keep.meta.json"), "{}")
	sessWrite(t, filepath.Join(sub, "other.jsonl"), "{}\n")
	sessWrite(t, filepath.Join(sub, "agent-noext"), "{}")
	if got := ListSubagents(sid, projectPath); !reflect.DeepEqual(got, []string{"keep"}) {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_ListSubagents_RecursesIntoSubdirectories(t *testing.T) {
	projectPath, sid, sub := sessSubagentProject(t, "top")
	nested := filepath.Join(sub, "workflows", "run-1")
	sessMkdir(t, nested)
	sessWrite(t, filepath.Join(nested, "agent-nested.jsonl"), "{}\n")
	got := ListSubagents(sid, projectPath)
	sort.Strings(got)
	if !reflect.DeepEqual(got, []string{"nested", "top"}) {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_ListSubagents_SearchesAllProjectsWithoutDirectory(t *testing.T) {
	cfg, _ := sessConfigDir(t)
	projectDir := sessMakeProjectDir(t, cfg, "/some/project")
	sid, _ := sessMakeSessionFile(t, projectDir, sessFileOpts{})
	sub := filepath.Join(projectDir, sid, "subagents")
	sessMkdir(t, sub)
	sessWrite(t, filepath.Join(sub, "agent-x.jsonl"), "{}\n")
	if got := ListSubagents(sid, ""); !reflect.DeepEqual(got, []string{"x"}) {
		t.Fatalf("got %v", got)
	}
}

// ---------------------------------------------------------------------------
// GetSubagentMessages
// ---------------------------------------------------------------------------

func TestSessions_GetSubagentMessages_InvalidSessionID(t *testing.T) {
	sessConfigDir(t)
	for _, id := range []string{"not-a-uuid", ""} {
		if got := GetSubagentMessages(id, "abc", "", 0, 0); got == nil || len(got) != 0 {
			t.Errorf("%q: %#v", id, got)
		}
	}
}

func TestSessions_GetSubagentMessages_EmptyAgentID(t *testing.T) {
	sessConfigDir(t)
	if got := GetSubagentMessages(NewUUID(), "", "", 0, 0); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_GetSubagentMessages_NonexistentSession(t *testing.T) {
	sessConfigDir(t)
	if got := GetSubagentMessages(NewUUID(), "abc", "", 0, 0); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_GetSubagentMessages_NonexistentAgent(t *testing.T) {
	projectPath, sid, _ := sessSubagentProject(t, "other")
	if got := GetSubagentMessages(sid, "missing", projectPath, 0, 0); got == nil || len(got) != 0 {
		t.Fatalf("got %#v", got)
	}
}

func sessJoinEntries(entries ...map[string]any) string {
	lines := make([]string, len(entries))
	for i, e := range entries {
		lines[i] = sessDumps(e)
	}
	return strings.Join(lines, "\n") + "\n"
}

func TestSessions_GetSubagentMessages_SimpleChain(t *testing.T) {
	projectPath, sid, sub := sessSubagentProject(t)
	u1, a1, u2, a2 := NewUUID(), NewUUID(), NewUUID(), NewUUID()
	sessWrite(t, filepath.Join(sub, "agent-abc.jsonl"), sessJoinEntries(
		sessEntry("user", u1, "", sid, "task"),
		sessEntry("assistant", a1, u1, sid, "working"),
		sessEntry("user", u2, a1, sid, "continue"),
		sessEntry("assistant", a2, u2, sid, "done"),
	))
	m := GetSubagentMessages(sid, "abc", projectPath, 0, 0)
	if got := sessUUIDs(m); !reflect.DeepEqual(got, []string{u1, a1, u2, a2}) {
		t.Fatalf("got %v", got)
	}
	if m[0].Type != "user" || m[0].SessionID != sid || m[0].ParentToolUseID != "" ||
		!reflect.DeepEqual(m[0].Message, map[string]any{"role": "user", "content": "task"}) || m[3].Type != "assistant" {
		t.Fatalf("got %+v", m)
	}
}

func TestSessions_GetSubagentMessages_FindsAgentInNestedSubdirectory(t *testing.T) {
	projectPath, sid, sub := sessSubagentProject(t)
	nested := filepath.Join(sub, "workflows", "run-1")
	sessMkdir(t, nested)
	u1, a1 := NewUUID(), NewUUID()
	sessWrite(t, filepath.Join(nested, "agent-deep.jsonl"), sessJoinEntries(
		sessEntry("user", u1, "", sid, "hi"),
		sessEntry("assistant", a1, u1, sid, "hello"),
	))
	if got := sessUUIDs(GetSubagentMessages(sid, "deep", projectPath, 0, 0)); !reflect.DeepEqual(got, []string{u1, a1}) {
		t.Fatalf("got %v", got)
	}
}

// sessWriteAgent is TestGetSubagentMessages._write_agent. meta is nil (no
// sidecar), a string (written verbatim) or a value (JSON-encoded).
func sessWriteAgent(t *testing.T, dir, agentID, sid string, meta any) {
	t.Helper()
	u1, a1 := NewUUID(), NewUUID()
	sessWrite(t, filepath.Join(dir, "agent-"+agentID+".jsonl"), sessJoinEntries(
		sessEntry("user", u1, "", sid, "hi"),
		sessEntry("assistant", a1, u1, sid, "hello"),
	))
	if meta != nil {
		s, ok := meta.(string)
		if !ok {
			s = sessDumps(meta)
		}
		sessWrite(t, filepath.Join(dir, "agent-"+agentID+".meta.json"), s)
	}
}

func TestSessions_GetSubagentMessages_ParentIDsFromMetaSidecar(t *testing.T) {
	projectPath, sid, sub := sessSubagentProject(t)
	sessWriteAgent(t, sub, "abc", sid, map[string]any{"agentType": "general-purpose", "toolUseId": "toolu_01ABC", "parentAgentId": "a-parent", "spawnDepth": 2})
	m := GetSubagentMessages(sid, "abc", projectPath, 0, 0)
	if len(m) != 2 {
		t.Fatalf("got %d", len(m))
	}
	for _, x := range m {
		if x.ParentToolUseID != "toolu_01ABC" || x.ParentAgentID != "a-parent" {
			t.Fatalf("got %+v", x)
		}
	}
}

func TestSessions_GetSubagentMessages_ParentIDsFromNestedMetaSidecar(t *testing.T) {
	projectPath, sid, sub := sessSubagentProject(t)
	nested := filepath.Join(sub, "workflows", "run-1")
	sessMkdir(t, nested)
	sessWriteAgent(t, nested, "deep", sid, map[string]any{"toolUseId": "toolu_nested"})
	m := GetSubagentMessages(sid, "deep", projectPath, 0, 0)
	if len(m) != 2 {
		t.Fatalf("got %d", len(m))
	}
	for _, x := range m {
		if x.ParentToolUseID != "toolu_nested" || x.ParentAgentID != "" {
			t.Fatalf("got %+v", x)
		}
	}
}

func TestSessions_GetSubagentMessages_ParentIDsNoneWhenSidecarMissingOrUnusable(t *testing.T) {
	cases := []struct {
		name string
		meta any
	}{
		{"no sidecar", nil},
		{"unreadable sidecar", "not json {"},
		{"sidecar without ids", map[string]any{"agentType": "general-purpose"}},
		{"wrong types", map[string]any{"toolUseId": 42, "parentAgentId": []any{"x"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			projectPath, sid, sub := sessSubagentProject(t)
			sessWriteAgent(t, sub, "x", sid, c.meta)
			m := GetSubagentMessages(sid, "x", projectPath, 0, 0)
			if len(m) != 2 {
				t.Fatalf("got %d", len(m))
			}
			for _, x := range m {
				if x.ParentToolUseID != "" || x.ParentAgentID != "" {
					t.Fatalf("got %+v", x)
				}
			}
		})
	}
}

func TestSessions_GetSubagentMessages_UnreadableSidecarDegradesToNone(t *testing.T) {
	projectPath, sid, sub := sessSubagentProject(t)
	sessWriteAgent(t, sub, "x", sid, nil)
	sessMkdir(t, filepath.Join(sub, "agent-x.meta.json"))
	m := GetSubagentMessages(sid, "x", projectPath, 0, 0)
	if len(m) != 2 {
		t.Fatalf("got %d", len(m))
	}
	for _, x := range m {
		if x.ParentToolUseID != "" || x.ParentAgentID != "" {
			t.Fatalf("got %+v", x)
		}
	}
}

func TestSessions_GetSubagentMessages_SkipsCorruptLines(t *testing.T) {
	projectPath, sid, sub := sessSubagentProject(t)
	u1, a1 := NewUUID(), NewUUID()
	lines := []string{
		sessDumps(sessEntry("user", u1, "", sid, "hi")),
		"not valid json {",
		"",
		sessDumps(sessEntry("assistant", a1, u1, sid, "ok")),
	}
	sessWrite(t, filepath.Join(sub, "agent-x.jsonl"), strings.Join(lines, "\n")+"\n")
	if got := sessUUIDs(GetSubagentMessages(sid, "x", projectPath, 0, 0)); !reflect.DeepEqual(got, []string{u1, a1}) {
		t.Fatalf("got %v", got)
	}
}

func TestSessions_GetSubagentMessages_LimitAndOffset(t *testing.T) {
	projectPath, sid, sub := sessSubagentProject(t)
	uuids := make([]string, 6)
	var entries []map[string]any
	for i := range uuids {
		uuids[i] = NewUUID()
		parent := ""
		if i > 0 {
			parent = uuids[i-1]
		}
		typ := "user"
		if i%2 == 1 {
			typ = "assistant"
		}
		entries = append(entries, sessEntry(typ, uuids[i], parent, sid, fmt.Sprintf("m%d", i)))
	}
	sessWrite(t, filepath.Join(sub, "agent-p.jsonl"), sessJoinEntries(entries...))

	if n := len(GetSubagentMessages(sid, "p", projectPath, 0, 0)); n != 6 {
		t.Fatalf("all: %d", n)
	}
	if got := sessUUIDs(GetSubagentMessages(sid, "p", projectPath, 2, 0)); !reflect.DeepEqual(got, uuids[:2]) {
		t.Errorf("limit 2: %v", got)
	}
	if got := sessUUIDs(GetSubagentMessages(sid, "p", projectPath, 2, 2)); !reflect.DeepEqual(got, uuids[2:4]) {
		t.Errorf("limit 2 offset 2: %v", got)
	}
	if got := sessUUIDs(GetSubagentMessages(sid, "p", projectPath, 0, 4)); !reflect.DeepEqual(got, uuids[4:]) {
		t.Errorf("offset 4: %v", got)
	}
	if n := len(GetSubagentMessages(sid, "p", projectPath, 0, 0)); n != 6 {
		t.Errorf("limit 0: %d", n)
	}
}

func TestSessions_GetSubagentMessages_EmptyAgentFile(t *testing.T) {
	projectPath, sid, sub := sessSubagentProject(t)
	sessWrite(t, filepath.Join(sub, "agent-empty.jsonl"), "")
	if got := GetSubagentMessages(sid, "empty", projectPath, 0, 0); got == nil || len(got) != 0 {
		t.Fatalf("got %#v", got)
	}
}
