package claude

// Port of the Python SDK's tests/test_session_resume.py: SessionStore-backed
// resume materialisation (materializeResume), its cleanup, and how Query and
// Client wire it in.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	rsSessionID  = "550e8400-e29b-41d4-a716-446655440000"
	rsSessionID2 = "660e8400-e29b-41d4-a716-446655440000"
)

// rsFixture is the Python cwd / project_key / isolated_home fixtures, plus a
// private TMPDIR so claude-resume-* directories can be tracked (the Python
// track_resume_dirs fixture).
type rsFixture struct {
	cwd        string
	projectKey string
	home       string
	tmp        string
}

// rsSetup isolates the test from the real config: HOME and TMPDIR point at
// temp dirs, CLAUDE_CONFIG_DIR and the auth env vars are cleared, and the
// macOS Keychain read is stubbed out.
func rsSetup(t *testing.T) *rsFixture {
	t.Helper()
	home := t.TempDir()
	tmp := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp) // os.TempDir on Windows
	t.Setenv("TEMP", tmp)
	rsStubKeychain(t, nil)
	cwd := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	return &rsFixture{cwd: cwd, projectKey: ProjectKeyForDirectory(cwd), home: home, tmp: tmp}
}

func rsStubKeychain(t *testing.T, creds []byte) {
	t.Helper()
	old := readKeychainCredentials
	readKeychainCredentials = func() []byte { return creds }
	t.Cleanup(func() { readKeychainCredentials = old })
}

// resumeDirs lists the claude-resume-* directories created under TMPDIR.
func (f *rsFixture) resumeDirs(t *testing.T) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(f.tmp, "claude-resume-*"))
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

func (f *rsFixture) key(sid string) SessionKey {
	return SessionKey{ProjectKey: f.projectKey, SessionID: sid}
}

func rsAppend(t *testing.T, store SessionStore, key SessionKey, entries ...map[string]any) {
	t.Helper()
	if entries == nil {
		entries = []map[string]any{}
	}
	if err := store.Append(context.Background(), key, entries); err != nil {
		t.Fatal(err)
	}
}

// rsNorm round-trips v through JSON so it compares like parsed JSON.
func rsNorm(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func rsReadJSON(t *testing.T, path string) any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return v
}

func rsReadJSONL(t *testing.T, path string) []any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []any
	for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
		var v any
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("%s: %q: %v", path, line, err)
		}
		out = append(out, v)
	}
	return out
}

func rsExists(p string) bool { _, err := os.Lstat(p); return err == nil }

func rsIsDir(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }

func rsIsFile(p string) bool { st, err := os.Stat(p); return err == nil && st.Mode().IsRegular() }

func rsMaterialize(t *testing.T, o *Options) *materializedResume {
	t.Helper()
	m, err := materializeResume(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// rsMaterializeOne is HappyPath._materialize: one main transcript, then
// materialise it with the extra options applied by mod.
func (f *rsFixture) materializeOne(t *testing.T, mod func(*Options)) *materializedResume {
	t.Helper()
	store := NewInMemorySessionStore()
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "u1"})
	o := &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID}
	if mod != nil {
		mod(o)
	}
	m := rsMaterialize(t, o)
	if m == nil {
		t.Fatal("materializeResume returned nil")
	}
	return m
}

// rsBlocker returns a channel closed when the test ends: stores block on it
// to model a call that never returns on its own.
func rsBlocker(t *testing.T) chan struct{} {
	ch := make(chan struct{})
	t.Cleanup(func() { close(ch) })
	return ch
}

func rsWantErr(t *testing.T, err error, pattern string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want error matching %q, got nil", pattern)
	}
	if !regexp.MustCompile(pattern).MatchString(err.Error()) {
		t.Fatalf("error %q does not match %q", err.Error(), pattern)
	}
}

// ---------- materializeResume: nil cases ----------

func TestResumeNoMaterializationNoStore(t *testing.T) {
	f := rsSetup(t)
	if m := rsMaterialize(t, &Options{Cwd: f.cwd, Resume: rsSessionID}); m != nil {
		t.Fatalf("got %+v", m)
	}
}

func TestResumeNoMaterializationNoResumeOrContinue(t *testing.T) {
	f := rsSetup(t)
	if m := rsMaterialize(t, &Options{Cwd: f.cwd, SessionStore: NewInMemorySessionStore()}); m != nil {
		t.Fatalf("got %+v", m)
	}
}

func TestResumeNoMaterializationNonUUIDSessionID(t *testing.T) {
	f := rsSetup(t)
	o := &Options{Cwd: f.cwd, SessionStore: NewInMemorySessionStore(), Resume: "../../etc/passwd"}
	if m := rsMaterialize(t, o); m != nil {
		t.Fatalf("got %+v", m)
	}
}

func TestResumeNoMaterializationLoadReturnsNone(t *testing.T) {
	f := rsSetup(t)
	o := &Options{Cwd: f.cwd, SessionStore: NewInMemorySessionStore(), Resume: rsSessionID}
	if m := rsMaterialize(t, o); m != nil {
		t.Fatalf("got %+v", m)
	}
}

func TestResumeNoMaterializationLoadReturnsEmpty(t *testing.T) {
	f := rsSetup(t)
	store := NewInMemorySessionStore()
	rsAppend(t, store, f.key(rsSessionID))
	if m := rsMaterialize(t, &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID}); m != nil {
		t.Fatalf("got %+v", m)
	}
}

func TestResumeNoMaterializationContinueWithEmptyListSessions(t *testing.T) {
	f := rsSetup(t)
	o := &Options{Cwd: f.cwd, SessionStore: NewInMemorySessionStore(), ContinueConversation: true}
	if m := rsMaterialize(t, o); m != nil {
		t.Fatalf("got %+v", m)
	}
}

// ---------- materializeResume: happy paths ----------

func TestResumeWritesJSONLAndCleanupRemovesDir(t *testing.T) {
	f := rsSetup(t)
	store := NewInMemorySessionStore()
	entries := []map[string]any{
		{"type": "user", "uuid": "u1", "message": map[string]any{"role": "user", "content": "hi"}},
		{"type": "assistant", "uuid": "a1"},
	}
	rsAppend(t, store, f.key(rsSessionID), entries...)

	m := rsMaterialize(t, &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID})
	if m == nil {
		t.Fatal("nil")
	}
	if m.sessionID != rsSessionID {
		t.Fatalf("sessionID = %q", m.sessionID)
	}
	if !rsIsDir(m.configDir) {
		t.Fatal("config dir missing")
	}
	jsonl := filepath.Join(m.configDir, "projects", f.projectKey, rsSessionID+".jsonl")
	if !rsIsFile(jsonl) {
		t.Fatal("jsonl missing")
	}
	lines := rsReadJSONL(t, jsonl)
	if len(lines) != 2 {
		t.Fatalf("lines = %v", lines)
	}
	if !reflect.DeepEqual(lines[0], rsNorm(t, entries[0])) || !reflect.DeepEqual(lines[1], rsNorm(t, entries[1])) {
		t.Fatalf("lines = %v", lines)
	}
	m.cleanup()
	if rsExists(m.configDir) {
		t.Fatal("config dir still exists after cleanup")
	}
}

func TestResumeCredentialsRedacted(t *testing.T) {
	f := rsSetup(t)
	config := filepath.Join(f.home, ".claude")
	os.Mkdir(config, 0o700)
	os.WriteFile(filepath.Join(config, ".credentials.json"), []byte(`{"claudeAiOauth": {"accessToken": "at", "refreshToken": "SECRET"}}`), 0o600)
	os.WriteFile(filepath.Join(f.home, ".claude.json"), []byte(`{"theme":"dark"}`), 0o600)

	m := f.materializeOne(t, nil)
	defer m.cleanup()
	creds := rsReadJSON(t, filepath.Join(m.configDir, ".credentials.json")).(map[string]any)
	oauth := creds["claudeAiOauth"].(map[string]any)
	if oauth["accessToken"] != "at" {
		t.Fatalf("creds = %v", creds)
	}
	if _, ok := oauth["refreshToken"]; ok {
		t.Fatal("refreshToken not redacted")
	}
	// .claude.json copied verbatim from ~ (not ~/.claude/).
	if b, _ := os.ReadFile(filepath.Join(m.configDir, ".claude.json")); string(b) != `{"theme":"dark"}` {
		t.Fatalf(".claude.json = %q", b)
	}
}

func TestResumeCredentialsFromCallerConfigDirEnv(t *testing.T) {
	f := rsSetup(t)
	custom := filepath.Join(t.TempDir(), "custom-config")
	os.Mkdir(custom, 0o700)
	os.WriteFile(filepath.Join(custom, ".credentials.json"), []byte(`{"claudeAiOauth": {"accessToken": "fromenv"}}`), 0o600)

	m := f.materializeOne(t, func(o *Options) { o.Env = map[string]string{"CLAUDE_CONFIG_DIR": custom} })
	defer m.cleanup()
	creds := rsReadJSON(t, filepath.Join(m.configDir, ".credentials.json")).(map[string]any)
	if creds["claudeAiOauth"].(map[string]any)["accessToken"] != "fromenv" {
		t.Fatalf("creds = %v", creds)
	}
}

func TestResumeCredentialsFromKeychainFallback(t *testing.T) {
	f := rsSetup(t)
	rsStubKeychain(t, []byte(`{"claudeAiOauth": {"accessToken": "kc", "refreshToken": "SECRET"}}`))

	m := f.materializeOne(t, nil)
	defer m.cleanup()
	creds := rsReadJSON(t, filepath.Join(m.configDir, ".credentials.json")).(map[string]any)
	oauth := creds["claudeAiOauth"].(map[string]any)
	if oauth["accessToken"] != "kc" {
		t.Fatalf("creds = %v", creds)
	}
	if _, ok := oauth["refreshToken"]; ok {
		t.Fatal("refreshToken not redacted")
	}
}

func TestResumeUserSettingsMaterialized(t *testing.T) {
	f := rsSetup(t)
	config := filepath.Join(f.home, ".claude")
	os.Mkdir(config, 0o700)
	settings := []byte(`{"apiKeyHelper": "/bin/print-key", "env": {"FOO": "bar"}}`)
	os.WriteFile(filepath.Join(config, "settings.json"), settings, 0o644)
	os.WriteFile(filepath.Join(config, "cowork_settings.json"), settings, 0o644)
	os.WriteFile(filepath.Join(f.home, ".claude.json"), []byte(`{"theme":"dark"}`), 0o644)

	m := f.materializeOne(t, nil)
	defer m.cleanup()
	// Nothing to strip: bytes copied through untouched.
	for _, name := range []string{"settings.json", "cowork_settings.json"} {
		if b, _ := os.ReadFile(filepath.Join(m.configDir, name)); string(b) != string(settings) {
			t.Fatalf("%s = %q", name, b)
		}
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(m.configDir)
		if st.Mode().Perm() != 0o700 {
			t.Fatalf("config dir mode = %o", st.Mode().Perm())
		}
		for _, name := range []string{"settings.json", "cowork_settings.json", ".claude.json"} {
			st, err := os.Stat(filepath.Join(m.configDir, name))
			if err != nil || st.Mode().Perm() != 0o600 {
				t.Fatalf("%s mode = %v (%v)", name, st, err)
			}
		}
	}
}

func TestResumeFIFOSeedFileIsSkippedNotRead(t *testing.T) {
	f := rsSetup(t)
	mkfifo, err := exec.LookPath("mkfifo")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("requires mkfifo")
	}
	config := filepath.Join(f.home, ".claude")
	os.Mkdir(config, 0o700)
	if out, err := exec.Command(mkfifo, filepath.Join(config, "settings.json")).CombinedOutput(); err != nil {
		t.Skipf("mkfifo failed: %v %s", err, out)
	}
	done := make(chan *materializedResume, 1)
	go func() {
		m, _ := materializeResume(context.Background(), &Options{Cwd: f.cwd, SessionStore: func() SessionStore {
			s := NewInMemorySessionStore()
			s.Append(context.Background(), f.key(rsSessionID), []map[string]any{{"type": "user", "uuid": "u1"}})
			return s
		}(), Resume: rsSessionID})
		done <- m
	}()
	select {
	case m := <-done:
		if m == nil {
			t.Fatal("nil")
		}
		defer m.cleanup()
		if rsExists(filepath.Join(m.configDir, "settings.json")) {
			t.Fatal("FIFO settings.json was copied")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("materializeResume blocked on a FIFO")
	}
}

func TestResumeUserSettingsFromCallerConfigDirEnv(t *testing.T) {
	for _, via := range []string{"options_env", "os_environ"} {
		t.Run(via, func(t *testing.T) {
			f := rsSetup(t)
			custom := filepath.Join(t.TempDir(), "custom-config")
			os.Mkdir(custom, 0o700)
			os.WriteFile(filepath.Join(custom, "settings.json"), []byte(`{"apiKeyHelper":"/from/env"}`), 0o644)
			// A ~/.claude/settings.json must NOT win over CLAUDE_CONFIG_DIR.
			os.Mkdir(filepath.Join(f.home, ".claude"), 0o700)
			os.WriteFile(filepath.Join(f.home, ".claude", "settings.json"), []byte(`{"x":1}`), 0o644)

			var m *materializedResume
			if via == "options_env" {
				m = f.materializeOne(t, func(o *Options) { o.Env = map[string]string{"CLAUDE_CONFIG_DIR": custom} })
			} else {
				t.Setenv("CLAUDE_CONFIG_DIR", custom)
				m = f.materializeOne(t, nil)
			}
			defer m.cleanup()
			got := rsReadJSON(t, filepath.Join(m.configDir, "settings.json"))
			if !reflect.DeepEqual(got, map[string]any{"apiKeyHelper": "/from/env"}) {
				t.Fatalf("settings = %v", got)
			}
		})
	}
}

func TestResumeAbsentUserSettingsWritesNothing(t *testing.T) {
	f := rsSetup(t)
	m := f.materializeOne(t, nil)
	defer m.cleanup()
	for _, name := range []string{"settings.json", "cowork_settings.json", ".claude.json"} {
		if rsExists(filepath.Join(m.configDir, name)) {
			t.Fatalf("%s written", name)
		}
	}
}

func TestResumeUserSettingsStripsPluginsAndConfigDirEnv(t *testing.T) {
	f := rsSetup(t)
	config := filepath.Join(f.home, ".claude")
	os.Mkdir(config, 0o700)
	original := map[string]any{
		"apiKeyHelper":           "/bin/print-key",
		"enabledPlugins":         map[string]any{"p@m": true},
		"extraKnownMarketplaces": map[string]any{"m": map[string]any{"source": "github", "repo": "o/r"}},
		"env":                    map[string]any{"CLAUDE_CONFIG_DIR": "/elsewhere", "KEEP": "1"},
		"permissions":            map[string]any{"allow": []any{"Bash(ls)"}},
	}
	raw, _ := json.Marshal(original)
	for _, name := range []string{"settings.json", "cowork_settings.json"} {
		os.WriteFile(filepath.Join(config, name), append([]byte("\xef\xbb\xbf"), raw...), 0o644)
	}

	m := f.materializeOne(t, nil)
	defer m.cleanup()
	want := map[string]any{
		"apiKeyHelper": "/bin/print-key",
		"env":          map[string]any{"KEEP": "1"},
		"permissions":  map[string]any{"allow": []any{"Bash(ls)"}},
	}
	for _, name := range []string{"settings.json", "cowork_settings.json"} {
		if got := rsReadJSON(t, filepath.Join(m.configDir, name)); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s = %v", name, got)
		}
	}
}

func TestResumeMalformedUserSettingsCopiedThrough(t *testing.T) {
	f := rsSetup(t)
	config := filepath.Join(f.home, ".claude")
	os.Mkdir(config, 0o700)
	os.WriteFile(filepath.Join(config, "settings.json"), []byte("{not json"), 0o644)
	// Valid JSON but not an object, and an object whose env is not an
	// object: both are left byte-for-byte as the CLI would have read them.
	os.WriteFile(filepath.Join(config, "cowork_settings.json"), []byte(`{"env": "nope", "a": 1}`), 0o644)
	os.WriteFile(filepath.Join(f.home, ".claude.json"), []byte("[1, 2]"), 0o644)

	m := f.materializeOne(t, nil)
	defer m.cleanup()
	for name, want := range map[string]string{"settings.json": "{not json", "cowork_settings.json": `{"env": "nope", "a": 1}`, ".claude.json": "[1, 2]"} {
		if b, _ := os.ReadFile(filepath.Join(m.configDir, name)); string(b) != want {
			t.Fatalf("%s = %q, want %q", name, b, want)
		}
	}
}

func TestResumeOverflowFloatInSettingsFallsBackToOriginalBytes(t *testing.T) {
	f := rsSetup(t)
	config := filepath.Join(f.home, ".claude")
	os.Mkdir(config, 0o700)
	raw := `{"enabledPlugins": {"p@m": true}, "threshold": 1e999}`
	os.WriteFile(filepath.Join(config, "settings.json"), []byte(raw), 0o644)

	m := f.materializeOne(t, nil)
	defer m.cleanup()
	if b, _ := os.ReadFile(filepath.Join(m.configDir, "settings.json")); string(b) != raw {
		t.Fatalf("settings.json = %q", b)
	}
}

func TestResumeUnreadableSeedFilesDoNotAbortResume(t *testing.T) {
	f := rsSetup(t)
	config := filepath.Join(f.home, ".claude")
	os.Mkdir(config, 0o700)
	// A directory where a file is expected.
	os.Mkdir(filepath.Join(config, "settings.json"), 0o700)
	os.Mkdir(filepath.Join(config, ".credentials.json"), 0o700)
	os.Mkdir(filepath.Join(f.home, ".claude.json"), 0o700)

	m := f.materializeOne(t, nil)
	defer m.cleanup()
	for _, name := range []string{"settings.json", ".credentials.json", ".claude.json"} {
		if rsExists(filepath.Join(m.configDir, name)) {
			t.Fatalf("%s written", name)
		}
	}
	// The transcript itself was still materialised.
	if !rsExists(filepath.Join(m.configDir, "projects", f.projectKey, rsSessionID+".jsonl")) {
		t.Fatal("transcript missing")
	}
}

func TestResumeContinuePicksMostRecent(t *testing.T) {
	f := rsSetup(t)
	store := NewInMemorySessionStore()
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "old"})
	store.mtimes[f.projectKey+"/"+rsSessionID] = 1000
	rsAppend(t, store, f.key(rsSessionID2), map[string]any{"type": "user", "uuid": "new"})
	store.mtimes[f.projectKey+"/"+rsSessionID2] = 2000

	m := rsMaterialize(t, &Options{Cwd: f.cwd, SessionStore: store, ContinueConversation: true})
	if m == nil {
		t.Fatal("nil")
	}
	defer m.cleanup()
	if m.sessionID != rsSessionID2 {
		t.Fatalf("sessionID = %q", m.sessionID)
	}
}

func TestResumeContinueSkipsSidechainSessions(t *testing.T) {
	f := rsSetup(t)
	store := NewInMemorySessionStore()
	sidechain := NewUUID()
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "main"})
	store.mtimes[f.projectKey+"/"+rsSessionID] = 1000
	rsAppend(t, store, f.key(sidechain), map[string]any{"type": "user", "uuid": "sc", "isSidechain": true})
	store.mtimes[f.projectKey+"/"+sidechain] = 2000 // newer

	m := rsMaterialize(t, &Options{Cwd: f.cwd, SessionStore: store, ContinueConversation: true})
	if m == nil {
		t.Fatal("nil")
	}
	defer m.cleanup()
	if m.sessionID != rsSessionID {
		t.Fatalf("sessionID = %q", m.sessionID)
	}
}

func TestResumeContinueReturnsNoneWhenOnlySidechains(t *testing.T) {
	f := rsSetup(t)
	store := NewInMemorySessionStore()
	rsAppend(t, store, f.key(NewUUID()), map[string]any{"type": "user", "isSidechain": true})
	if m := rsMaterialize(t, &Options{Cwd: f.cwd, SessionStore: store, ContinueConversation: true}); m != nil {
		t.Fatalf("got %+v", m)
	}
}

func TestResumeContinueTieBreakIsDeterministic(t *testing.T) {
	f := rsSetup(t)
	store := NewInMemorySessionStore()
	for _, sid := range []string{rsSessionID, rsSessionID2} {
		rsAppend(t, store, f.key(sid), map[string]any{"type": "user", "uuid": "u-" + sid})
		store.mtimes[f.projectKey+"/"+sid] = 5000 // identical mtimes
	}
	o := &Options{Cwd: f.cwd, SessionStore: store, ContinueConversation: true}
	first := rsMaterialize(t, o)
	if first == nil {
		t.Fatal("nil")
	}
	first.cleanup()
	second := rsMaterialize(t, o)
	if second == nil {
		t.Fatal("nil")
	}
	second.cleanup()
	if second.sessionID != first.sessionID {
		t.Fatalf("first %q, second %q", first.sessionID, second.sessionID)
	}
}

func TestResumeWriteJSONLRoundTrip(t *testing.T) {
	// Go maps have no insertion order, so "map+join" is each entry through
	// the standard encoder (sorted keys, compact), the same bytes the
	// Python test builds with json.dumps(separators=(",", ":")).
	var entries []map[string]any
	for i := 0; i < 100; i++ {
		typ := "assistant"
		if i%2 == 0 {
			typ = "user"
		}
		entries = append(entries, map[string]any{
			"type":    typ,
			"uuid":    fmt.Sprintf("uuid-%d", i),
			"message": map[string]any{"role": "user", "content": fmt.Sprintf("line %d \"q\" \n nl", i)},
			"nested":  map[string]any{"a": []any{i, i + 1}, "b": nil},
		})
	}
	out := filepath.Join(t.TempDir(), "stream.jsonl")
	if err := writeJSONLFile(out, entries); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	written := string(b)
	var ref strings.Builder
	for i, e := range entries {
		eb, _ := json.Marshal(e)
		if i > 0 {
			ref.WriteByte('\n')
		}
		ref.Write(eb)
	}
	ref.WriteByte('\n')
	if written != ref.String() {
		t.Fatalf("written differs from map+join:\n%s\nvs\n%s", written[:200], ref.String()[:200])
	}
	lines := strings.Split(written, "\n")
	if lines[len(lines)-1] != "" {
		t.Fatal("no trailing newline")
	}
	var parsed []any
	for _, ln := range lines[:len(lines)-1] {
		var v any
		json.Unmarshal([]byte(ln), &v)
		parsed = append(parsed, v)
	}
	if !reflect.DeepEqual(parsed, rsNorm(t, entries)) {
		t.Fatal("round trip differs")
	}
}

// ---------- subkey materialisation ----------

func TestResumeSubagentJSONLAndMetaJSON(t *testing.T) {
	f := rsSetup(t)
	store := NewInMemorySessionStore()
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "u1"})
	sub := SessionKey{ProjectKey: f.projectKey, SessionID: rsSessionID, Subpath: "subagents/agent-abc"}
	rsAppend(t, store, sub,
		map[string]any{"type": "user", "uuid": "su1"},
		map[string]any{"type": "assistant", "uuid": "sa1"},
		map[string]any{"type": "agent_metadata", "agentType": "general", "ver": 1},
	)

	m := rsMaterialize(t, &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID})
	if m == nil {
		t.Fatal("nil")
	}
	defer m.cleanup()
	sessionDir := filepath.Join(m.configDir, "projects", f.projectKey, rsSessionID)
	jsonl := filepath.Join(sessionDir, "subagents", "agent-abc.jsonl")
	meta := filepath.Join(sessionDir, "subagents", "agent-abc.meta.json")
	if !rsIsFile(jsonl) {
		t.Fatal("subagent jsonl missing")
	}
	want := rsNorm(t, []any{map[string]any{"type": "user", "uuid": "su1"}, map[string]any{"type": "assistant", "uuid": "sa1"}})
	if got := rsReadJSONL(t, jsonl); !reflect.DeepEqual(any(got), want) {
		t.Fatalf("lines = %v", got)
	}
	if !rsIsFile(meta) {
		t.Fatal("meta.json missing")
	}
	// 'type' field stripped from metadata.
	if got := rsReadJSON(t, meta); !reflect.DeepEqual(got, map[string]any{"agentType": "general", "ver": 1.0}) {
		t.Fatalf("meta = %v", got)
	}
}

type rsEvilStore struct {
	*InMemorySessionStore
	t *testing.T
}

func (s rsEvilStore) ListSubkeys(ctx context.Context, key SessionKey) ([]string, error) {
	return []string{
		"", ".", "./", "a/.", "subagents/.", "/etc/passwd", "../escape", "a/../b",
		"C:escape", `C:\abs`, "subagents/agent\x00x", "subagents/agent-ok",
	}, nil
}

func (s rsEvilStore) Load(ctx context.Context, key SessionKey) ([]map[string]any, error) {
	switch key.Subpath {
	case "subagents/agent-ok":
		return []map[string]any{{"type": "user", "uuid": "ok"}}, nil
	case "":
		return []map[string]any{{"type": "user", "uuid": "main"}}, nil
	}
	// Unsafe subpaths must never be loaded.
	s.t.Errorf("loaded unsafe subpath %q", key.Subpath)
	return nil, fmt.Errorf("loaded unsafe subpath %q", key.Subpath)
}

func TestResumeTraversalGuards(t *testing.T) {
	f := rsSetup(t)
	m := rsMaterialize(t, &Options{Cwd: f.cwd, SessionStore: rsEvilStore{NewInMemorySessionStore(), t}, Resume: rsSessionID})
	if m == nil {
		t.Fatal("nil")
	}
	defer m.cleanup()
	sessionDir := filepath.Join(m.configDir, "projects", f.projectKey, rsSessionID)
	// Only the safe subpath was written.
	if !rsIsFile(filepath.Join(sessionDir, "subagents", "agent-ok.jsonl")) {
		t.Fatal("safe subpath not written")
	}
	// The main transcript was not overwritten by a subkey load.
	mainJSONL := filepath.Join(m.configDir, "projects", f.projectKey, rsSessionID+".jsonl")
	if got := rsReadJSONL(t, mainJSONL); !reflect.DeepEqual(any(got), rsNorm(t, []any{map[string]any{"type": "user", "uuid": "main"}})) {
		t.Fatalf("main = %v", got)
	}
	// Nothing escaped the temp dir.
	filepath.Walk(m.configDir, func(p string, info os.FileInfo, err error) error {
		if !strings.HasPrefix(p, m.configDir) {
			t.Errorf("%s escaped %s", p, m.configDir)
		}
		return nil
	})
}

// rsMinimalStore implements only the required SessionStore methods.
type rsMinimalStore struct {
	load func(ctx context.Context, key SessionKey) ([]map[string]any, error)
}

func (s rsMinimalStore) Append(ctx context.Context, key SessionKey, entries []map[string]any) error {
	return nil
}

func (s rsMinimalStore) Load(ctx context.Context, key SessionKey) ([]map[string]any, error) {
	return s.load(ctx, key)
}

func TestResumeStoreWithoutListSubkeysSkipsSubagents(t *testing.T) {
	f := rsSetup(t)
	store := rsMinimalStore{load: func(context.Context, SessionKey) ([]map[string]any, error) {
		return []map[string]any{{"type": "user", "uuid": "u1"}}, nil
	}}
	m := rsMaterialize(t, &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID})
	if m == nil {
		t.Fatal("nil")
	}
	defer m.cleanup()
	if !rsIsFile(filepath.Join(m.configDir, "projects", f.projectKey, rsSessionID+".jsonl")) {
		t.Fatal("main transcript missing")
	}
	if rsExists(filepath.Join(m.configDir, "projects", f.projectKey, rsSessionID)) {
		t.Fatal("subagent dir created")
	}
}

// ---------- timeouts and errors ----------

func TestResumeLoadTimeoutRaises(t *testing.T) {
	f := rsSetup(t)
	block := rsBlocker(t)
	store := rsMinimalStore{load: func(context.Context, SessionKey) ([]map[string]any, error) {
		<-block
		return nil, nil
	}}
	_, err := materializeResume(context.Background(), &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID, LoadTimeoutMS: 50})
	rsWantErr(t, err, "timed out")
}

type rsHungListStore struct {
	rsMinimalStore
	block chan struct{}
}

func (s rsHungListStore) ListSessions(ctx context.Context, projectKey string) ([]SessionStoreListEntry, error) {
	<-s.block
	return nil, nil
}

func TestResumeListSessionsTimeoutOnContinuePath(t *testing.T) {
	f := rsSetup(t)
	store := rsHungListStore{rsMinimalStore{load: func(context.Context, SessionKey) ([]map[string]any, error) { return nil, nil }}, rsBlocker(t)}
	_, err := materializeResume(context.Background(), &Options{Cwd: f.cwd, SessionStore: store, ContinueConversation: true, LoadTimeoutMS: 50})
	rsWantErr(t, err, `ListSessions\(\).*timed out`)
}

// rsSubkeysStore is an InMemorySessionStore whose ListSubkeys is replaced.
type rsSubkeysStore struct {
	*InMemorySessionStore
	listSubkeys func(ctx context.Context, key SessionKey) ([]string, error)
}

func (s rsSubkeysStore) ListSubkeys(ctx context.Context, key SessionKey) ([]string, error) {
	return s.listSubkeys(ctx, key)
}

func TestResumeListSubkeysTimeoutRaisesAndCleansTempDir(t *testing.T) {
	f := rsSetup(t)
	block := rsBlocker(t)
	createdCh := make(chan []string, 1)
	store := rsSubkeysStore{NewInMemorySessionStore(), func(context.Context, SessionKey) ([]string, error) {
		createdCh <- f.resumeDirs(t)
		<-block
		return nil, nil
	}}
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "u1"})
	_, err := materializeResume(context.Background(), &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID, LoadTimeoutMS: 50})
	rsWantErr(t, err, `ListSubkeys\(\).*timed out`)
	created := <-createdCh
	if len(created) == 0 {
		t.Fatal("Load succeeded so the temp dir should have been created")
	}
	if rsExists(created[0]) {
		t.Fatal("temp dir leaked")
	}
}

// Go analogue of the anyio cancellation test: cancelling the context while
// ListSubkeys hangs must return an error and remove the temp dir (which
// already holds .credentials.json).
func TestResumeCancelledAfterMkdtempCleansTempDir(t *testing.T) {
	f := rsSetup(t)
	block := rsBlocker(t)
	entered := make(chan struct{})
	store := rsSubkeysStore{NewInMemorySessionStore(), func(context.Context, SessionKey) ([]string, error) {
		close(entered)
		<-block
		return nil, nil
	}}
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "u1"})
	ctx, cancel := context.WithCancel(context.Background())
	type res struct {
		m   *materializedResume
		err error
	}
	done := make(chan res, 1)
	go func() {
		m, err := materializeResume(ctx, &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID})
		done <- res{m, err}
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("never reached ListSubkeys")
	}
	created := f.resumeDirs(t)
	if len(created) == 0 {
		t.Fatal("temp dir should exist before cancellation")
	}
	cancel()
	var r res
	select {
	case r = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("materializeResume did not return after cancel")
	}
	if r.err == nil || r.m != nil {
		t.Fatalf("cancellation must propagate: m=%v err=%v", r.m, r.err)
	}
	if !errors.Is(r.err, context.Canceled) {
		t.Fatalf("err = %v", r.err)
	}
	if rsExists(created[0]) {
		t.Fatal("temp dir leaked")
	}
}

func TestResumeNonJSONSerializableEntrySurfacesClearError(t *testing.T) {
	f := rsSetup(t)
	// A channel is Go's non-JSON-serialisable value (Python uses a set).
	store := rsMinimalStore{load: func(context.Context, SessionKey) ([]map[string]any, error) {
		return []map[string]any{{"type": "user", "uuid": "u1", "blob": make(chan int)}}, nil
	}}
	m, err := materializeResume(context.Background(), &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID})
	if m != nil {
		m.cleanup()
	}
	if err == nil || !strings.Contains(err.Error(), "cannot write session entry") {
		t.Fatalf("a non-JSON entry must fail resume materialization clearly, got %v", err)
	}
	created := f.resumeDirs(t)
	for _, d := range created {
		t.Errorf("leaked temp dir %s", d)
	}
}

func TestResumeLoadExceptionWrapped(t *testing.T) {
	f := rsSetup(t)
	store := rsMinimalStore{load: func(context.Context, SessionKey) ([]map[string]any, error) {
		return nil, errors.New("network down")
	}}
	_, err := materializeResume(context.Background(), &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID})
	rsWantErr(t, err, "network down")
}

func TestResumeFailureAfterMkdirCleansTempDir(t *testing.T) {
	f := rsSetup(t)
	var created []string
	store := rsSubkeysStore{NewInMemorySessionStore(), func(context.Context, SessionKey) ([]string, error) {
		created = f.resumeDirs(t)
		return nil, errors.New("boom")
	}}
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "u1"})
	_, err := materializeResume(context.Background(), &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID})
	rsWantErr(t, err, "boom")
	if len(created) == 0 {
		t.Fatal("temp dir never created")
	}
	if rsExists(created[0]) {
		t.Fatal("temp dir leaked")
	}
}

// ---------- integration: Client / Query wiring ----------

// rsRecord is what the fake CLI (subprocess_test.go) records about its run.
type rsRecord struct {
	Args []string
	Env  []string
}

func rsReadRecord(t *testing.T, path string) rsRecord {
	t.Helper()
	var r rsRecord
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// envValue returns the effective value of a variable in a recorded env.
func (r rsRecord) envValue(name string) string {
	v := ""
	for _, kv := range r.Env {
		if val, ok := strings.CutPrefix(kv, name+"="); ok {
			v = val
		}
	}
	return v
}

func TestResumeConnectPassesConfigDirResumeAndSuppressesContinue(t *testing.T) {
	f := rsSetup(t)
	store := NewInMemorySessionStore()
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "u1"})
	rec := filepath.Join(t.TempDir(), "rec.json")
	opts := fakeOpts(t, "echo", &Options{Cwd: f.cwd, SessionStore: store, ContinueConversation: true})
	opts.Env["FAKE_CLAUDE_RECORD"] = rec
	c := NewClient(opts)
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := rsReadRecord(t, rec)
	configDir := r.envValue("CLAUDE_CONFIG_DIR")
	if configDir == "" || !rsIsDir(configDir) {
		t.Fatalf("CLAUDE_CONFIG_DIR = %q", configDir)
	}
	if !rsIsFile(filepath.Join(configDir, "projects", f.projectKey, rsSessionID+".jsonl")) {
		t.Fatal("transcript not materialised in CLAUDE_CONFIG_DIR")
	}
	if !hasArg(r.Args, "--resume="+rsSessionID) || hasArg(r.Args, "--resume") || hasArg(r.Args, "--continue") {
		t.Fatalf("args = %q", r.Args)
	}
	// The batcher points at the temp projects dir.
	c.mu.Lock()
	s := c.s
	c.mu.Unlock()
	if s.batcher == nil || s.batcher.projectsDir != filepath.Join(configDir, "projects") {
		t.Fatalf("batcher = %+v", s.batcher)
	}
	// The caller's options are untouched.
	if !opts.ContinueConversation || opts.Resume != "" {
		t.Fatalf("opts modified: %+v", opts)
	}
	if _, ok := opts.Env["CLAUDE_CONFIG_DIR"]; ok {
		t.Fatal("opts.Env modified")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if rsExists(configDir) {
		t.Fatal("temp dir not removed on Close")
	}
}

// rsSpyStore counts Load calls.
type rsSpyStore struct {
	*InMemorySessionStore
	loads *atomic.Int32
}

func (s rsSpyStore) Load(ctx context.Context, key SessionKey) ([]map[string]any, error) {
	s.loads.Add(1)
	return s.InMemorySessionStore.Load(ctx, key)
}

func TestResumeCustomTransportSkipsMaterialization(t *testing.T) {
	f := rsSetup(t)
	store := rsSpyStore{NewInMemorySessionStore(), &atomic.Int32{}}
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "u1"})
	c := NewClient(&Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID, Transport: newMockCLI(t)})
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := store.loads.Load(); n != 0 {
		t.Fatalf("Load called %d times", n)
	}
	if d := f.resumeDirs(t); len(d) != 0 {
		t.Fatalf("temp dirs created: %v", d)
	}
	c.mu.Lock()
	mat := c.mat
	c.mu.Unlock()
	if mat != nil {
		t.Fatal("materialized set")
	}
	c.Close()
}

// rsFailingTransport is a mock CLI whose Connect fails.
type rsFailingTransport struct{ *mockCLI }

func (rsFailingTransport) Connect(ctx context.Context) error { return errors.New("spawn failed") }

func TestResumeQueryCustomTransportSkipsMaterialization(t *testing.T) {
	f := rsSetup(t)
	store := rsSpyStore{NewInMemorySessionStore(), &atomic.Int32{}}
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "u1"})
	o := &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID, Transport: rsFailingTransport{newMockCLI(t)}}
	_, err := collect(t, Query(context.Background(), "hi", o))
	rsWantErr(t, err, "spawn failed")
	if n := store.loads.Load(); n != 0 {
		t.Fatalf("Load called %d times", n)
	}
	if d := f.resumeDirs(t); len(d) != 0 {
		t.Fatalf("temp dirs created: %v", d)
	}
}

func TestResumeConnectNoMaterializationPassthrough(t *testing.T) {
	f := rsSetup(t)
	rec := filepath.Join(t.TempDir(), "rec.json")
	opts := fakeOpts(t, "echo", &Options{Cwd: f.cwd, Resume: rsSessionID})
	opts.Env["FAKE_CLAUDE_RECORD"] = rec
	c := NewClient(opts)
	if err := c.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := rsReadRecord(t, rec)
	if v := r.envValue("CLAUDE_CONFIG_DIR"); v != "" {
		t.Fatalf("CLAUDE_CONFIG_DIR = %q", v)
	}
	if !hasArg(r.Args, "--resume="+rsSessionID) {
		t.Fatalf("args = %q", r.Args)
	}
}

func TestResumeConnectContinueWithNothingInStoreStartsFresh(t *testing.T) {
	for _, contents := range []string{"empty", "only_sidechains"} {
		t.Run(contents, func(t *testing.T) {
			f := rsSetup(t)
			store := NewInMemorySessionStore()
			if contents == "only_sidechains" {
				rsAppend(t, store, f.key(NewUUID()), map[string]any{"type": "user", "isSidechain": true})
			}
			rec := filepath.Join(t.TempDir(), "rec.json")
			opts := fakeOpts(t, "echo", &Options{Cwd: f.cwd, SessionStore: store, ContinueConversation: true})
			opts.Env["FAKE_CLAUDE_RECORD"] = rec
			c := NewClient(opts)
			if err := c.Connect(context.Background()); err != nil {
				t.Fatal(err)
			}
			c.Close()
			r := rsReadRecord(t, rec)
			if hasArg(r.Args, "--continue") || hasArgPrefix(r.Args, "--resume") {
				t.Fatalf("args = %q", r.Args)
			}
		})
	}
}

// ---------- temp-dir cleanup on failures ----------

// rsHoldParent makes dir's parent read-only (so the dir cannot be removed,
// like a Windows indexer holding a file) and restores it after d.
// rsNeedPOSIXPermissions skips a test that relies on a read-only directory
// blocking removal. Call it on the test goroutine, before any callback.
func rsNeedPOSIXPermissions(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs POSIX permissions and a non-root user")
	}
}

func rsHoldParent(t *testing.T, parent string, d time.Duration) {
	t.Helper()
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(parent, 0o700) })
	go func() {
		time.Sleep(d)
		os.Chmod(parent, 0o700)
	}()
}

func TestResumeCleanupRetriesOnTransientOSError(t *testing.T) {
	rsNeedPOSIXPermissions(t)
	f := rsSetup(t)
	m := f.materializeOne(t, nil)
	// The first removal attempts fail (EACCES on the parent); cleanup must
	// retry until the dir is removable.
	rsHoldParent(t, f.tmp, 150*time.Millisecond)
	start := time.Now()
	m.cleanup()
	if rsExists(m.configDir) {
		t.Fatal("config dir leaked")
	}
	if time.Since(start) < 100*time.Millisecond {
		t.Fatal("cleanup did not retry")
	}
}

func TestResumeFailurePathRetriesRemove(t *testing.T) {
	rsNeedPOSIXPermissions(t)
	f := rsSetup(t)
	var created []string
	store := rsSubkeysStore{NewInMemorySessionStore(), func(context.Context, SessionKey) ([]string, error) {
		created = f.resumeDirs(t)
		rsHoldParent(t, f.tmp, 150*time.Millisecond)
		return nil, errors.New("boom")
	}}
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "u1"})
	_, err := materializeResume(context.Background(), &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID})
	rsWantErr(t, err, "boom")
	if len(created) == 0 {
		t.Fatal("temp dir never created")
	}
	if rsExists(created[0]) {
		t.Fatal("temp dir leaked")
	}
}

func TestResumeClientConnectFailureRemovesTempDir(t *testing.T) {
	f := rsSetup(t)
	store := NewInMemorySessionStore()
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "u1"})
	// A CLI path that cannot be started: Connect fails after materialising.
	c := NewClient(&Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID, CLIPath: filepath.Join(t.TempDir(), "no-such-claude")})
	if err := c.Connect(context.Background()); err == nil {
		t.Fatal("Connect succeeded")
	}
	if d := f.resumeDirs(t); len(d) != 0 {
		t.Fatalf("leaked temp dirs %v", d)
	}
	if c.mat != nil {
		t.Fatal("materialized set")
	}
}

func TestResumeClientInitializeFailureClosesSubprocessBeforeCleanup(t *testing.T) {
	f := rsSetup(t)
	store := NewInMemorySessionStore()
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "u1"})
	// The CLI starts, then exits before answering initialize.
	c := NewClient(fakeOpts(t, "startup-error", &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID}))
	if err := c.Connect(context.Background()); err == nil {
		t.Fatal("Connect succeeded")
	}
	c.mu.Lock()
	s, tr, mat := c.s, c.t, c.mat
	c.mu.Unlock()
	if s != nil || tr != nil || mat != nil {
		t.Fatalf("client state not cleared: s=%v t=%v mat=%v", s, tr, mat)
	}
	if d := f.resumeDirs(t); len(d) != 0 {
		t.Fatalf("leaked temp dirs %v", d)
	}
}

func TestResumeConnectCancelledBeforeSpawnRemovesTempDir(t *testing.T) {
	f := rsSetup(t)
	block := rsBlocker(t)
	entered := make(chan struct{})
	store := rsMinimalStore{load: func(ctx context.Context, _ SessionKey) ([]map[string]any, error) {
		close(entered)
		<-block
		return []map[string]any{{"type": "user", "uuid": "u1"}}, nil
	}}
	// Spawning would fail loudly: the CLI path does not exist, and the
	// fake CLI would never run.
	c := NewClient(&Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID, LoadTimeoutMS: 10000, CLIPath: filepath.Join(t.TempDir(), "no-such-claude")})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Connect(ctx) }()
	<-entered
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation must propagate, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Connect hung after cancel")
	}
	if d := f.resumeDirs(t); len(d) != 0 {
		t.Fatalf("leaked temp dirs %v", d)
	}
	// Close after a cancelled Connect is a safe no-op.
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestResumeQueryTransportFailureRemovesTempDir(t *testing.T) {
	f := rsSetup(t)
	store := NewInMemorySessionStore()
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "u1"})
	o := &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID, CLIPath: filepath.Join(t.TempDir(), "no-such-claude")}
	if _, err := collect(t, Query(context.Background(), "hi", o)); err == nil {
		t.Fatal("Query succeeded")
	}
	if d := f.resumeDirs(t); len(d) != 0 {
		t.Fatalf("leaked temp dirs %v", d)
	}
}

func TestResumeQueryEarlyBreakClosesTransportBeforeTempDirRemoved(t *testing.T) {
	f := rsSetup(t)
	store := NewInMemorySessionStore()
	rsAppend(t, store, f.key(rsSessionID), map[string]any{"type": "user", "uuid": "u1"})
	rec := filepath.Join(t.TempDir(), "rec.json")
	o := fakeOpts(t, "echo", &Options{Cwd: f.cwd, SessionStore: store, Resume: rsSessionID})
	o.Env["FAKE_CLAUDE_RECORD"] = rec
	var dirAtFirstMsg bool
	for _, err := range Query(context.Background(), "hi", o) {
		if err != nil {
			t.Fatal(err)
		}
		// The CLI is running and its config dir is still there.
		dirAtFirstMsg = rsIsDir(rsReadRecord(t, rec).envValue("CLAUDE_CONFIG_DIR"))
		break // the consumer abandons mid-stream
	}
	if !dirAtFirstMsg {
		t.Fatal("temp CLAUDE_CONFIG_DIR was gone while the CLI ran")
	}
	if d := f.resumeDirs(t); len(d) != 0 {
		t.Fatalf("leaked temp dirs %v", d)
	}
}

// ---------- materializedResume shape ----------

func TestResumeMaterializedResumeStruct(t *testing.T) {
	sid := NewUUID()
	m := &materializedResume{configDir: "/tmp/x", sessionID: sid}
	if m.configDir != "/tmp/x" || m.sessionID != sid {
		t.Fatalf("m = %+v", m)
	}
	var nilM *materializedResume
	nilM.cleanup() // a nil materialisation cleans up as a no-op
}
