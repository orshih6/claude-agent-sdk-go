package claude

// Ported from claude-agent-sdk-python tests/test_session_mutations.py and
// tests/test_session_import.py.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// ---------- fixtures (test_session_mutations.py) ----------

// mutConfigDir creates a temporary config dir with projects/ and points
// CLAUDE_CONFIG_DIR at it.
func mutConfigDir(t *testing.T) string {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), ".claude")
	if err := os.MkdirAll(filepath.Join(cfg, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	return cfg
}

func mutProjectDir(t *testing.T, cfg, projectPath string) string {
	t.Helper()
	d := filepath.Join(cfg, "projects", sanitizePath(projectPath))
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

// mutRealProject makes <tmp>/proj and its project directory; it returns the
// project path (as passed to the API) and the project directory.
func mutRealProject(t *testing.T, cfg string) (string, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	realp, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return p, mutProjectDir(t, cfg, realp)
}

func mutWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mutReadFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mutDumps(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mutMakeSessionFile(t *testing.T, projectDir, sid, firstPrompt string) (string, string) {
	t.Helper()
	if sid == "" {
		sid = NewUUID()
	}
	if firstPrompt == "" {
		firstPrompt = "Hello Claude"
	}
	path := filepath.Join(projectDir, sid+".jsonl")
	lines := []string{
		mutDumps(t, map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": firstPrompt}}),
		mutDumps(t, map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": "Hi!"}}),
	}
	mutWriteFile(t, path, strings.Join(lines, "\n")+"\n")
	return sid, path
}

func mutLines(t *testing.T, path string) []string {
	t.Helper()
	return strings.Split(strings.TrimSpace(mutReadFile(t, path)), "\n")
}

func mutLastEntry(t *testing.T, path string) map[string]any {
	t.Helper()
	l := mutLines(t, path)
	var e map[string]any
	if err := json.Unmarshal([]byte(l[len(l)-1]), &e); err != nil {
		t.Fatal(err)
	}
	return e
}

// mutWantErr asserts err is non-nil and contains substr. Go error strings
// are lower-case by convention, so "Invalid session_id" in Python is
// "invalid session_id" here.
func mutWantErr(t *testing.T, err error, substr string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want error containing %q, got nil", substr)
	}
	if !strings.Contains(err.Error(), substr) {
		t.Fatalf("error %q does not contain %q", err, substr)
	}
}

// mutWantValueErr is Python's ValueError: a plain error, not ErrSessionNotFound.
func mutWantValueErr(t *testing.T, err error, substr string) {
	t.Helper()
	mutWantErr(t, err, substr)
	if errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("error %q is ErrSessionNotFound, want a plain (ValueError) error", err)
	}
}

// mutWantNotFound is Python's FileNotFoundError.
func mutWantNotFound(t *testing.T, err error, substr string) {
	t.Helper()
	if !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("want ErrSessionNotFound, got %v", err)
	}
	if substr != "" && !strings.Contains(err.Error(), substr) {
		t.Fatalf("error %q does not contain %q", err, substr)
	}
}

func mutStrp(s string) *string { return &s }

// ---------- tryAppend ----------

func TestMutationsTryAppend(t *testing.T) {
	t.Run("append_to_existing_file", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "test.jsonl")
		mutWriteFile(t, f, "line1\n")
		ok, err := tryAppend(f, "line2\n")
		if err != nil || !ok {
			t.Fatalf("tryAppend = %v, %v; want true, nil", ok, err)
		}
		if got := mutReadFile(t, f); got != "line1\nline2\n" {
			t.Fatalf("content = %q", got)
		}
	})
	t.Run("missing_file_returns_false", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "nonexistent.jsonl")
		ok, err := tryAppend(f, "data\n")
		if err != nil || ok {
			t.Fatalf("tryAppend = %v, %v; want false, nil", ok, err)
		}
		if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("tryAppend created the file")
		}
	})
	t.Run("missing_parent_dir_returns_false", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "nonexistent", "file.jsonl")
		ok, err := tryAppend(f, "data\n")
		if err != nil || ok {
			t.Fatalf("tryAppend = %v, %v; want false, nil", ok, err)
		}
	})
	t.Run("zero_byte_file_returns_false", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "stub.jsonl")
		mutWriteFile(t, f, "")
		ok, err := tryAppend(f, "data\n")
		if err != nil || ok {
			t.Fatalf("tryAppend = %v, %v; want false, nil", ok, err)
		}
		if got := mutReadFile(t, f); got != "" {
			t.Fatalf("stub modified: %q", got)
		}
	})
	t.Run("multiple_appends", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "test.jsonl")
		mutWriteFile(t, f, "line1\n")
		_, _ = tryAppend(f, "line2\n")
		_, _ = tryAppend(f, "line3\n")
		if got := mutReadFile(t, f); got != "line1\nline2\nline3\n" {
			t.Fatalf("content = %q", got)
		}
	})
}

// ---------- RenameSession ----------

func TestMutationsRenameSession(t *testing.T) {
	t.Run("invalid_session_id_raises", func(t *testing.T) {
		mutConfigDir(t)
		mutWantValueErr(t, RenameSession("not-a-uuid", "title", ""), "invalid session_id")
		mutWantValueErr(t, RenameSession("", "title", ""), "invalid session_id")
	})
	t.Run("empty_title_raises", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _ := mutMakeSessionFile(t, pd, "", "")
		for _, title := range []string{"", "   ", "\n\t"} {
			mutWantValueErr(t, RenameSession(sid, title, p), "title must be non-empty")
		}
	})
	t.Run("session_not_found_raises", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, _ := mutRealProject(t, cfg)
		mutWantNotFound(t, RenameSession(NewUUID(), "title", p), "")
	})
	t.Run("no_projects_dir_raises", func(t *testing.T) {
		t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "nonexistent"))
		mutWantNotFound(t, RenameSession(NewUUID(), "title", ""), "no projects directory")
	})
	t.Run("appends_custom_title_entry", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, fp := mutMakeSessionFile(t, pd, "", "")
		if err := RenameSession(sid, "My New Title", p); err != nil {
			t.Fatal(err)
		}
		e := mutLastEntry(t, fp)
		if e["type"] != "custom-title" || e["customTitle"] != "My New Title" || e["sessionId"] != sid {
			t.Fatalf("entry = %v", e)
		}
	})
	t.Run("title_trimmed_before_storing", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, fp := mutMakeSessionFile(t, pd, "", "")
		if err := RenameSession(sid, "  Trimmed Title  ", p); err != nil {
			t.Fatal(err)
		}
		if e := mutLastEntry(t, fp); e["customTitle"] != "Trimmed Title" {
			t.Fatalf("customTitle = %v", e["customTitle"])
		}
	})
	t.Run("last_wins_via_list_sessions", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _ := mutMakeSessionFile(t, pd, "", "original")
		for _, title := range []string{"First Title", "Second Title", "Final Title"} {
			if err := RenameSession(sid, title, p); err != nil {
				t.Fatal(err)
			}
		}
		sessions := ListSessions(ListSessionsOptions{Directory: p, ExcludeWorktrees: true})
		if len(sessions) != 1 {
			t.Fatalf("len(sessions) = %d", len(sessions))
		}
		if sessions[0].CustomTitle != "Final Title" || sessions[0].Summary != "Final Title" {
			t.Fatalf("session = %+v", sessions[0])
		}
	})
	t.Run("search_all_projects", func(t *testing.T) {
		cfg := mutConfigDir(t)
		pd := mutProjectDir(t, cfg, "/some/project")
		sid, fp := mutMakeSessionFile(t, pd, "", "")
		if err := RenameSession(sid, "Found Without Dir", ""); err != nil {
			t.Fatal(err)
		}
		if e := mutLastEntry(t, fp); e["customTitle"] != "Found Without Dir" {
			t.Fatalf("customTitle = %v", e["customTitle"])
		}
	})
	t.Run("skips_zero_byte_stub", func(t *testing.T) {
		cfg := mutConfigDir(t)
		projA := mutProjectDir(t, cfg, "/aaa/project")
		projZ := mutProjectDir(t, cfg, "/zzz/project")
		sid := NewUUID()
		mutWriteFile(t, filepath.Join(projA, sid+".jsonl"), "")
		mutMakeSessionFile(t, projZ, sid, "real")
		if err := RenameSession(sid, "New Title", ""); err != nil {
			t.Fatal(err)
		}
		if got := mutReadFile(t, filepath.Join(projA, sid+".jsonl")); got != "" {
			t.Fatalf("stub modified: %q", got)
		}
		if got := mutReadFile(t, filepath.Join(projZ, sid+".jsonl")); !strings.Contains(got, `"customTitle":"New Title"`) {
			t.Fatalf("real file lacks entry: %q", got)
		}
	})
	t.Run("compact_json_format", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, fp := mutMakeSessionFile(t, pd, "", "")
		if err := RenameSession(sid, "Title", p); err != nil {
			t.Fatal(err)
		}
		l := mutLines(t, fp)
		want := fmt.Sprintf(`{"type":"custom-title","customTitle":"Title","sessionId":"%s"}`, sid)
		if l[len(l)-1] != want {
			t.Fatalf("last line = %s\nwant        %s", l[len(l)-1], want)
		}
	})
}

// ---------- TagSession ----------

func TestMutationsTagSession(t *testing.T) {
	t.Run("invalid_session_id_raises", func(t *testing.T) {
		mutConfigDir(t)
		mutWantValueErr(t, TagSession("not-a-uuid", mutStrp("tag"), ""), "invalid session_id")
		mutWantValueErr(t, TagSession("", mutStrp("tag"), ""), "invalid session_id")
	})
	t.Run("empty_tag_raises", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _ := mutMakeSessionFile(t, pd, "", "")
		mutWantValueErr(t, TagSession(sid, mutStrp(""), p), "tag must be non-empty")
		mutWantValueErr(t, TagSession(sid, mutStrp("   "), p), "tag must be non-empty")
	})
	t.Run("session_not_found_raises", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, _ := mutRealProject(t, cfg)
		mutWantNotFound(t, TagSession(NewUUID(), mutStrp("tag"), p), "")
	})
	t.Run("appends_tag_entry", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, fp := mutMakeSessionFile(t, pd, "", "")
		if err := TagSession(sid, mutStrp("experiment"), p); err != nil {
			t.Fatal(err)
		}
		e := mutLastEntry(t, fp)
		if e["type"] != "tag" || e["tag"] != "experiment" || e["sessionId"] != sid {
			t.Fatalf("entry = %v", e)
		}
	})
	t.Run("tag_trimmed", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, fp := mutMakeSessionFile(t, pd, "", "")
		if err := TagSession(sid, mutStrp("  my-tag  "), p); err != nil {
			t.Fatal(err)
		}
		if e := mutLastEntry(t, fp); e["tag"] != "my-tag" {
			t.Fatalf("tag = %v", e["tag"])
		}
	})
	t.Run("none_clears_tag", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, fp := mutMakeSessionFile(t, pd, "", "")
		if err := TagSession(sid, mutStrp("original-tag"), p); err != nil {
			t.Fatal(err)
		}
		if err := TagSession(sid, nil, p); err != nil {
			t.Fatal(err)
		}
		e := mutLastEntry(t, fp)
		if e["type"] != "tag" || e["tag"] != "" || e["sessionId"] != sid {
			t.Fatalf("entry = %v", e)
		}
	})
	t.Run("last_wins", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, fp := mutMakeSessionFile(t, pd, "", "")
		for _, tag := range []string{"first", "second", "third"} {
			if err := TagSession(sid, mutStrp(tag), p); err != nil {
				t.Fatal(err)
			}
		}
		if e := mutLastEntry(t, fp); e["tag"] != "third" {
			t.Fatalf("tag = %v", e["tag"])
		}
		n := 0
		for _, l := range mutLines(t, fp) {
			var e map[string]any
			if json.Unmarshal([]byte(l), &e) == nil && e["type"] == "tag" {
				n++
			}
		}
		if n != 3 {
			t.Fatalf("tag entries = %d, want 3", n)
		}
	})
	t.Run("compact_json_format", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, fp := mutMakeSessionFile(t, pd, "", "")
		if err := TagSession(sid, mutStrp("mytag"), p); err != nil {
			t.Fatal(err)
		}
		l := mutLines(t, fp)
		want := fmt.Sprintf(`{"type":"tag","tag":"mytag","sessionId":"%s"}`, sid)
		if l[len(l)-1] != want {
			t.Fatalf("last line = %s\nwant        %s", l[len(l)-1], want)
		}
	})
	t.Run("unicode_sanitization", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, fp := mutMakeSessionFile(t, pd, "", "")
		if err := TagSession(sid, mutStrp("clean\u200btag\ufeff"), p); err != nil {
			t.Fatal(err)
		}
		if e := mutLastEntry(t, fp); e["tag"] != "cleantag" {
			t.Fatalf("tag = %q", e["tag"])
		}
	})
	t.Run("sanitization_rejects_pure_invisible", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _ := mutMakeSessionFile(t, pd, "", "")
		mutWantValueErr(t, TagSession(sid, mutStrp("\u200b\u200c\ufeff"), p), "tag must be non-empty")
	})
}

// ---------- sanitizeUnicode ----------

func TestMutationsSanitizeUnicode(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"passthrough_clean_string", "hello", "hello"},
		{"passthrough_clean_string_2", "tag-with-dashes_123", "tag-with-dashes_123"},
		{"strips_zero_width_space", "a\u200bb", "ab"},
		{"strips_zero_width_non_joiner", "a\u200cb", "ab"},
		{"strips_zero_width_joiner", "a\u200db", "ab"},
		{"strips_bom", "\ufeffhello", "hello"},
		{"strips_directional_marks", "a\u202ab\u202cc", "abc"},
		{"strips_directional_isolates", "a\u2066b\u2069c", "abc"},
		{"strips_private_use_e000", "a\ue000b", "ab"},
		{"strips_private_use_f8ff", "a\uf8ffb", "ab"},
		{"nfkc_normalization", "\uff21", "A"},
		{"iterative_converges", "a" + strings.Repeat("\u200b", 20) + "b", "ab"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := sanitizeUnicode(c.in); got != c.want {
				t.Fatalf("sanitizeUnicode(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// ---------- DeleteSession ----------

func TestMutationsDeleteSession(t *testing.T) {
	t.Run("invalid_session_id_raises", func(t *testing.T) {
		mutConfigDir(t)
		mutWantValueErr(t, DeleteSession("not-a-uuid", ""), "invalid session_id")
	})
	t.Run("session_not_found_raises", func(t *testing.T) {
		mutConfigDir(t)
		mutWantNotFound(t, DeleteSession(NewUUID(), ""), "not found")
	})
	t.Run("deletes_session_file", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, fp := mutMakeSessionFile(t, pd, "", "")
		if _, err := os.Stat(fp); err != nil {
			t.Fatal(err)
		}
		if err := DeleteSession(sid, p); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(fp); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("session file still exists")
		}
	})
	t.Run("removes_subagent_transcript_dir", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, fp := mutMakeSessionFile(t, pd, "", "")
		sub := filepath.Join(pd, sid)
		if err := os.Mkdir(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		mutWriteFile(t, filepath.Join(sub, NewUUID()+".jsonl"), "{}\n")
		if err := DeleteSession(sid, p); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(fp); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("session file still exists")
		}
		if _, err := os.Stat(sub); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("subagent dir still exists")
		}
	})
	t.Run("deletes_without_directory", func(t *testing.T) {
		cfg := mutConfigDir(t)
		pd := mutProjectDir(t, cfg, "/any/project")
		sid, fp := mutMakeSessionFile(t, pd, "", "")
		if err := DeleteSession(sid, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(fp); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("session file still exists")
		}
	})
	t.Run("no_longer_in_list_sessions", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _ := mutMakeSessionFile(t, pd, "", "")
		has := func() bool {
			for _, s := range ListSessions(ListSessionsOptions{Directory: p}) {
				if s.SessionID == sid {
					return true
				}
			}
			return false
		}
		if !has() {
			t.Fatal("session not listed before delete")
		}
		if err := DeleteSession(sid, p); err != nil {
			t.Fatal(err)
		}
		if has() {
			t.Fatal("session still listed after delete")
		}
	})
}

// ---------- ForkSession ----------

// mutMakeTranscriptSession writes a session with a uuid/parentUuid chain and
// returns its ID, path and message UUIDs.
func mutMakeTranscriptSession(t *testing.T, projectDir string, numTurns int) (string, string, []string) {
	t.Helper()
	sid := NewUUID()
	path := filepath.Join(projectDir, sid+".jsonl")
	var uuids, lines []string
	var parent any
	for i := 0; i < numTurns; i++ {
		u := NewUUID()
		uuids = append(uuids, u)
		lines = append(lines, mutDumps(t, map[string]any{
			"type": "user", "uuid": u, "parentUuid": parent, "sessionId": sid,
			"timestamp": "2026-03-01T00:00:00Z",
			"message":   map[string]any{"role": "user", "content": fmt.Sprintf("Turn %d question", i+1)},
		}))
		parent = u
		a := NewUUID()
		uuids = append(uuids, a)
		lines = append(lines, mutDumps(t, map[string]any{
			"type": "assistant", "uuid": a, "parentUuid": parent, "sessionId": sid,
			"timestamp": "2026-03-01T00:00:00Z",
			"message": map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "text", "text": fmt.Sprintf("Turn %d answer", i+1)},
			}},
		}))
		parent = a
	}
	mutWriteFile(t, path, strings.Join(lines, "\n")+"\n")
	return sid, path, uuids
}

func mutForkEntries(t *testing.T, path string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range mutLines(t, path) {
		var e map[string]any
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("bad fork line %q: %v", l, err)
		}
		out = append(out, e)
	}
	return out
}

func TestMutationsForkSession(t *testing.T) {
	t.Run("invalid_session_id_raises", func(t *testing.T) {
		mutConfigDir(t)
		_, err := ForkSession("not-a-uuid", ForkOptions{})
		mutWantValueErr(t, err, "invalid session_id")
	})
	t.Run("session_not_found_raises", func(t *testing.T) {
		mutConfigDir(t)
		_, err := ForkSession(NewUUID(), ForkOptions{})
		mutWantNotFound(t, err, "not found")
	})
	t.Run("invalid_up_to_message_id_raises", func(t *testing.T) {
		mutConfigDir(t)
		_, err := ForkSession(NewUUID(), ForkOptions{UpToMessageID: "not-valid"})
		mutWantValueErr(t, err, "invalid up_to_message_id")
	})
	t.Run("fork_creates_new_session", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _, _ := mutMakeTranscriptSession(t, pd, 2)
		res, err := ForkSession(sid, ForkOptions{Directory: p})
		if err != nil {
			t.Fatal(err)
		}
		if res.SessionID == sid {
			t.Fatal("fork has the original session ID")
		}
		if _, err := os.Stat(filepath.Join(pd, res.SessionID+".jsonl")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("fork_remaps_uuids", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _, orig := mutMakeTranscriptSession(t, pd, 2)
		res, err := ForkSession(sid, ForkOptions{Directory: p})
		if err != nil {
			t.Fatal(err)
		}
		isOrig := map[string]bool{}
		for _, u := range orig {
			isOrig[u] = true
		}
		for _, e := range mutForkEntries(t, filepath.Join(pd, res.SessionID+".jsonl")) {
			if e["type"] != "user" && e["type"] != "assistant" {
				continue
			}
			if u, _ := e["uuid"].(string); isOrig[u] {
				t.Fatalf("uuid %s not remapped", u)
			}
			if e["parentUuid"] != nil {
				if u, _ := e["parentUuid"].(string); isOrig[u] {
					t.Fatalf("parentUuid %s not remapped", u)
				}
			}
		}
	})
	t.Run("fork_preserves_message_count", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _, _ := mutMakeTranscriptSession(t, pd, 3)
		res, err := ForkSession(sid, ForkOptions{Directory: p})
		if err != nil {
			t.Fatal(err)
		}
		orig := GetSessionMessages(sid, p, 0, 0)
		fork := GetSessionMessages(res.SessionID, p, 0, 0)
		if len(fork) != len(orig) {
			t.Fatalf("fork has %d messages, original %d", len(fork), len(orig))
		}
	})
	t.Run("fork_up_to_message_id", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _, uuids := mutMakeTranscriptSession(t, pd, 3)
		res, err := ForkSession(sid, ForkOptions{Directory: p, UpToMessageID: uuids[1]})
		if err != nil {
			t.Fatal(err)
		}
		if n := len(GetSessionMessages(res.SessionID, p, 0, 0)); n != 2 {
			t.Fatalf("fork has %d messages, want 2", n)
		}
	})
	t.Run("fork_up_to_message_id_not_found_raises", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _, _ := mutMakeTranscriptSession(t, pd, 2)
		_, err := ForkSession(sid, ForkOptions{Directory: p, UpToMessageID: NewUUID()})
		mutWantValueErr(t, err, "not found in session")
	})
	t.Run("fork_custom_title", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _, _ := mutMakeTranscriptSession(t, pd, 2)
		res, err := ForkSession(sid, ForkOptions{Directory: p, Title: "My Fork"})
		if err != nil {
			t.Fatal(err)
		}
		info := mutFindSession(t, ListSessions(ListSessionsOptions{Directory: p}), res.SessionID)
		if info.CustomTitle != "My Fork" {
			t.Fatalf("CustomTitle = %q", info.CustomTitle)
		}
	})
	t.Run("fork_default_title_has_suffix", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _, _ := mutMakeTranscriptSession(t, pd, 2)
		res, err := ForkSession(sid, ForkOptions{Directory: p})
		if err != nil {
			t.Fatal(err)
		}
		info := mutFindSession(t, ListSessions(ListSessionsOptions{Directory: p}), res.SessionID)
		if info.CustomTitle == "" || !strings.HasSuffix(info.CustomTitle, "(fork)") {
			t.Fatalf("CustomTitle = %q", info.CustomTitle)
		}
	})
	t.Run("fork_session_id_in_entries", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _, _ := mutMakeTranscriptSession(t, pd, 2)
		res, err := ForkSession(sid, ForkOptions{Directory: p})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range mutForkEntries(t, filepath.Join(pd, res.SessionID+".jsonl")) {
			if e["sessionId"] != res.SessionID {
				t.Fatalf("entry sessionId = %v, want %s", e["sessionId"], res.SessionID)
			}
		}
	})
	t.Run("fork_forked_from_field", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid, _, _ := mutMakeTranscriptSession(t, pd, 2)
		res, err := ForkSession(sid, ForkOptions{Directory: p})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range mutForkEntries(t, filepath.Join(pd, res.SessionID+".jsonl")) {
			if e["type"] != "user" && e["type"] != "assistant" {
				continue
			}
			ff, _ := e["forkedFrom"].(map[string]any)
			if ff["sessionId"] != sid {
				t.Fatalf("forkedFrom = %v", e["forkedFrom"])
			}
		}
	})
	t.Run("fork_without_directory", func(t *testing.T) {
		cfg := mutConfigDir(t)
		pd := mutProjectDir(t, cfg, "/any/project")
		sid, _, _ := mutMakeTranscriptSession(t, pd, 2)
		res, err := ForkSession(sid, ForkOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(pd, res.SessionID+".jsonl")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("fork_clears_stale_fields", func(t *testing.T) {
		cfg := mutConfigDir(t)
		p, pd := mutRealProject(t, cfg)
		sid := NewUUID()
		mutWriteFile(t, filepath.Join(pd, sid+".jsonl"), mutDumps(t, map[string]any{
			"type": "user", "uuid": NewUUID(), "parentUuid": nil, "sessionId": sid,
			"timestamp": "2026-03-01T00:00:00Z", "teamName": "test-team",
			"agentName": "test-agent", "slug": "test-slug",
			"message": map[string]any{"role": "user", "content": "Hello"},
		})+"\n")
		res, err := ForkSession(sid, ForkOptions{Directory: p})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range mutForkEntries(t, filepath.Join(pd, res.SessionID+".jsonl")) {
			if e["type"] != "user" {
				continue
			}
			for _, k := range []string{"teamName", "agentName", "slug"} {
				if _, ok := e[k]; ok {
					t.Fatalf("forked entry still has %s: %v", k, e)
				}
			}
		}
	})
}

func mutFindSession(t *testing.T, sessions []SessionInfo, id string) SessionInfo {
	t.Helper()
	for _, s := range sessions {
		if s.SessionID == id {
			return s
		}
	}
	t.Fatalf("session %s not listed", id)
	return SessionInfo{}
}

// ---------- ImportSessionToStore (test_session_import.py) ----------

const importSessionID = "550e8400-e29b-41d4-a716-446655440000"

// importFixture creates <tmp>/project (the cwd), its project key and an
// isolated <tmp>/claude_config/projects/<key>/ directory.
func importFixture(t *testing.T) (claudeDir, cwd, projectKey string) {
	t.Helper()
	tmp := t.TempDir()
	cwd = filepath.Join(tmp, "project")
	if err := os.Mkdir(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	projectKey = ProjectKeyForDirectory(cwd)
	cfg := filepath.Join(tmp, "claude_config")
	claudeDir = filepath.Join(cfg, "projects", projectKey)
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	return
}

func importEntry(i int) map[string]any {
	return map[string]any{"type": "user", "uuid": fmt.Sprintf("u%d", i), "timestamp": fmt.Sprintf("2026-01-01T00:00:%02dZ", i)}
}

func importEntries(from, to int) []map[string]any {
	var out []map[string]any
	for i := from; i < to; i++ {
		out = append(out, importEntry(i))
	}
	return out
}

func importWriteJSONL(t *testing.T, path string, entries []map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range entries {
		lines = append(lines, mutDumps(t, e))
	}
	mutWriteFile(t, path, strings.Join(lines, "\n")+"\n")
}

func importWantEntries(t *testing.T, got, want []map[string]any) {
	t.Helper()
	if want == nil {
		want = []map[string]any{}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("entries = %v\nwant %v", got, want)
	}
}

// spyAppendStore records every Append call before passing it on.
type spyAppendStore struct {
	*InMemorySessionStore
	mu    sync.Mutex
	calls []struct {
		key     SessionKey
		entries []map[string]any
	}
}

func (s *spyAppendStore) Append(ctx context.Context, key SessionKey, entries []map[string]any) error {
	s.mu.Lock()
	s.calls = append(s.calls, struct {
		key     SessionKey
		entries []map[string]any
	}{key, deepCopyEntries(entries)})
	s.mu.Unlock()
	return s.InMemorySessionStore.Append(ctx, key, entries)
}

func TestImportMainTranscript(t *testing.T) {
	ctx := context.Background()
	t.Run("imports_main_transcript", func(t *testing.T) {
		claudeDir, cwd, pk := importFixture(t)
		entries := importEntries(0, 7)
		importWriteJSONL(t, filepath.Join(claudeDir, importSessionID+".jsonl"), entries)
		store := NewInMemorySessionStore()
		if err := ImportSessionToStore(ctx, importSessionID, store, ImportOptions{Directory: cwd}); err != nil {
			t.Fatal(err)
		}
		importWantEntries(t, store.Entries(SessionKey{ProjectKey: pk, SessionID: importSessionID}), entries)
	})
	t.Run("batching_calls_append_per_chunk", func(t *testing.T) {
		claudeDir, cwd, pk := importFixture(t)
		entries := importEntries(0, 5)
		importWriteJSONL(t, filepath.Join(claudeDir, importSessionID+".jsonl"), entries)
		store := &spyAppendStore{InMemorySessionStore: NewInMemorySessionStore()}
		if err := ImportSessionToStore(ctx, importSessionID, store, ImportOptions{Directory: cwd, BatchSize: 2}); err != nil {
			t.Fatal(err)
		}
		if len(store.calls) != 3 {
			t.Fatalf("Append calls = %d, want 3", len(store.calls))
		}
		key := SessionKey{ProjectKey: pk, SessionID: importSessionID}
		for i, want := range [][]map[string]any{entries[0:2], entries[2:4], entries[4:5]} {
			if store.calls[i].key != key {
				t.Fatalf("call %d key = %+v, want %+v", i, store.calls[i].key, key)
			}
			importWantEntries(t, store.calls[i].entries, want)
		}
		importWantEntries(t, store.Entries(key), entries)
	})
	t.Run("skips_blank_lines", func(t *testing.T) {
		claudeDir, cwd, pk := importFixture(t)
		mutWriteFile(t, filepath.Join(claudeDir, importSessionID+".jsonl"),
			mutDumps(t, importEntry(0))+"\n\n"+mutDumps(t, importEntry(1))+"\n")
		store := NewInMemorySessionStore()
		if err := ImportSessionToStore(ctx, importSessionID, store, ImportOptions{Directory: cwd}); err != nil {
			t.Fatal(err)
		}
		importWantEntries(t, store.Entries(SessionKey{ProjectKey: pk, SessionID: importSessionID}), importEntries(0, 2))
	})
	t.Run("nonpositive_batch_size_uses_default", func(t *testing.T) {
		claudeDir, cwd, pk := importFixture(t)
		entries := importEntries(0, 3)
		importWriteJSONL(t, filepath.Join(claudeDir, importSessionID+".jsonl"), entries)
		store := &spyAppendStore{InMemorySessionStore: NewInMemorySessionStore()}
		if err := ImportSessionToStore(ctx, importSessionID, store, ImportOptions{Directory: cwd, BatchSize: 0}); err != nil {
			t.Fatal(err)
		}
		if len(store.calls) != 1 {
			t.Fatalf("Append calls = %d, want 1", len(store.calls))
		}
		importWantEntries(t, store.Entries(SessionKey{ProjectKey: pk, SessionID: importSessionID}), entries)
	})
}

func TestImportSubagents(t *testing.T) {
	ctx := context.Background()
	t.Run("imports_subagent_transcripts_with_subpath", func(t *testing.T) {
		claudeDir, cwd, pk := importFixture(t)
		importWriteJSONL(t, filepath.Join(claudeDir, importSessionID+".jsonl"), importEntries(0, 1))
		sub := importEntries(10, 12)
		importWriteJSONL(t, filepath.Join(claudeDir, importSessionID, "subagents", "agent-abc.jsonl"), sub)
		store := NewInMemorySessionStore()
		if err := ImportSessionToStore(ctx, importSessionID, store, ImportOptions{Directory: cwd}); err != nil {
			t.Fatal(err)
		}
		importWantEntries(t, store.Entries(SessionKey{ProjectKey: pk, SessionID: importSessionID, Subpath: "subagents/agent-abc"}), sub)
		subs, err := store.ListSubkeys(ctx, SessionKey{ProjectKey: pk, SessionID: importSessionID})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(subs, []string{"subagents/agent-abc"}) {
			t.Fatalf("subkeys = %v", subs)
		}
	})
	t.Run("imports_nested_subagent_transcripts", func(t *testing.T) {
		claudeDir, cwd, pk := importFixture(t)
		importWriteJSONL(t, filepath.Join(claudeDir, importSessionID+".jsonl"), importEntries(0, 1))
		nested := filepath.Join(claudeDir, importSessionID, "subagents", "workflows", "run-1")
		importWriteJSONL(t, filepath.Join(nested, "agent-def.jsonl"), importEntries(20, 21))
		store := NewInMemorySessionStore()
		if err := ImportSessionToStore(ctx, importSessionID, store, ImportOptions{Directory: cwd}); err != nil {
			t.Fatal(err)
		}
		importWantEntries(t, store.Entries(SessionKey{ProjectKey: pk, SessionID: importSessionID, Subpath: "subagents/workflows/run-1/agent-def"}), importEntries(20, 21))
	})
	t.Run("imports_meta_json_sidecar_as_agent_metadata", func(t *testing.T) {
		claudeDir, cwd, pk := importFixture(t)
		importWriteJSONL(t, filepath.Join(claudeDir, importSessionID+".jsonl"), importEntries(0, 1))
		subDir := filepath.Join(claudeDir, importSessionID, "subagents")
		importWriteJSONL(t, filepath.Join(subDir, "agent-abc.jsonl"), importEntries(10, 11))
		mutWriteFile(t, filepath.Join(subDir, "agent-abc.meta.json"), `{"agentType": "coder", "worktreePath": "/tmp/wt"}`)
		store := NewInMemorySessionStore()
		if err := ImportSessionToStore(ctx, importSessionID, store, ImportOptions{Directory: cwd}); err != nil {
			t.Fatal(err)
		}
		importWantEntries(t, store.Entries(SessionKey{ProjectKey: pk, SessionID: importSessionID, Subpath: "subagents/agent-abc"}), []map[string]any{
			importEntry(10),
			{"type": "agent_metadata", "agentType": "coder", "worktreePath": "/tmp/wt"},
		})
	})
	t.Run("meta_json_type_key_cannot_shadow_agent_metadata_marker", func(t *testing.T) {
		claudeDir, cwd, pk := importFixture(t)
		importWriteJSONL(t, filepath.Join(claudeDir, importSessionID+".jsonl"), importEntries(0, 1))
		subDir := filepath.Join(claudeDir, importSessionID, "subagents")
		importWriteJSONL(t, filepath.Join(subDir, "agent-abc.jsonl"), importEntries(10, 11))
		mutWriteFile(t, filepath.Join(subDir, "agent-abc.meta.json"), `{"type": "something-else", "toolUseId": "toolu_1"}`)
		store := NewInMemorySessionStore()
		if err := ImportSessionToStore(ctx, importSessionID, store, ImportOptions{Directory: cwd}); err != nil {
			t.Fatal(err)
		}
		got := store.Entries(SessionKey{ProjectKey: pk, SessionID: importSessionID, Subpath: "subagents/agent-abc"})
		if len(got) != 2 || !reflect.DeepEqual(got[1], map[string]any{"type": "agent_metadata", "toolUseId": "toolu_1"}) {
			t.Fatalf("entries = %v", got)
		}
	})
	for _, sidecar := range []string{"not json {", "[1, 2]", "42"} {
		t.Run("unusable_meta_json_sidecar_is_treated_as_absent/"+sidecar, func(t *testing.T) {
			claudeDir, cwd, pk := importFixture(t)
			importWriteJSONL(t, filepath.Join(claudeDir, importSessionID+".jsonl"), importEntries(0, 1))
			subDir := filepath.Join(claudeDir, importSessionID, "subagents")
			importWriteJSONL(t, filepath.Join(subDir, "agent-abc.jsonl"), importEntries(10, 11))
			mutWriteFile(t, filepath.Join(subDir, "agent-abc.meta.json"), sidecar)
			store := NewInMemorySessionStore()
			if err := ImportSessionToStore(ctx, importSessionID, store, ImportOptions{Directory: cwd}); err != nil {
				t.Fatal(err)
			}
			importWantEntries(t, store.Entries(SessionKey{ProjectKey: pk, SessionID: importSessionID, Subpath: "subagents/agent-abc"}), importEntries(10, 11))
		})
	}
	t.Run("include_subagents_false_skips_subagents", func(t *testing.T) {
		claudeDir, cwd, pk := importFixture(t)
		importWriteJSONL(t, filepath.Join(claudeDir, importSessionID+".jsonl"), importEntries(0, 1))
		importWriteJSONL(t, filepath.Join(claudeDir, importSessionID, "subagents", "agent-abc.jsonl"), importEntries(10, 11))
		store := NewInMemorySessionStore()
		if err := ImportSessionToStore(ctx, importSessionID, store, ImportOptions{Directory: cwd, ExcludeSubagents: true}); err != nil {
			t.Fatal(err)
		}
		subs, err := store.ListSubkeys(ctx, SessionKey{ProjectKey: pk, SessionID: importSessionID})
		if err != nil {
			t.Fatal(err)
		}
		if len(subs) != 0 {
			t.Fatalf("subkeys = %v, want none", subs)
		}
	})
	t.Run("no_subagents_dir_is_noop", func(t *testing.T) {
		claudeDir, cwd, pk := importFixture(t)
		importWriteJSONL(t, filepath.Join(claudeDir, importSessionID+".jsonl"), importEntries(0, 1))
		store := NewInMemorySessionStore()
		if err := ImportSessionToStore(ctx, importSessionID, store, ImportOptions{Directory: cwd}); err != nil {
			t.Fatal(err)
		}
		importWantEntries(t, store.Entries(SessionKey{ProjectKey: pk, SessionID: importSessionID}), importEntries(0, 1))
	})
}

func TestImportValidation(t *testing.T) {
	ctx := context.Background()
	t.Run("invalid_uuid_raises", func(t *testing.T) {
		t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
		err := ImportSessionToStore(ctx, "../../etc/passwd", NewInMemorySessionStore(), ImportOptions{})
		mutWantValueErr(t, err, "invalid session_id")
	})
	t.Run("session_not_found_raises", func(t *testing.T) {
		_, cwd, _ := importFixture(t)
		err := ImportSessionToStore(ctx, importSessionID, NewInMemorySessionStore(), ImportOptions{Directory: cwd})
		mutWantNotFound(t, err, "not found")
	})
}

func TestImportKeyParity(t *testing.T) {
	ctx := context.Background()
	t.Run("subpath_matches_file_path_to_session_key", func(t *testing.T) {
		claudeDir, cwd, _ := importFixture(t)
		mainFile := filepath.Join(claudeDir, importSessionID+".jsonl")
		importWriteJSONL(t, mainFile, importEntries(0, 1))
		subFile := filepath.Join(claudeDir, importSessionID, "subagents", "agent-xyz.jsonl")
		importWriteJSONL(t, subFile, importEntries(1, 2))
		store := NewInMemorySessionStore()
		if err := ImportSessionToStore(ctx, importSessionID, store, ImportOptions{Directory: cwd}); err != nil {
			t.Fatal(err)
		}
		projects := filepath.Dir(claudeDir)
		wantMain := FilePathToSessionKey(mainFile, projects)
		wantSub := FilePathToSessionKey(subFile, projects)
		if wantMain == nil || wantSub == nil {
			t.Fatalf("FilePathToSessionKey = %v, %v", wantMain, wantSub)
		}
		importWantEntries(t, store.Entries(*wantMain), importEntries(0, 1))
		importWantEntries(t, store.Entries(*wantSub), importEntries(1, 2))
	})
	t.Run("directory_none_keys_from_resolved_path_not_cwd", func(t *testing.T) {
		claudeDir, _, pk := importFixture(t)
		importWriteJSONL(t, filepath.Join(claudeDir, importSessionID+".jsonl"), importEntries(0, 1))
		elsewhere := filepath.Join(t.TempDir(), "elsewhere")
		if err := os.Mkdir(elsewhere, 0o755); err != nil {
			t.Fatal(err)
		}
		old, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(elsewhere); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chdir(old) })
		if ProjectKeyForDirectory("") == pk {
			t.Fatal("precondition: cwd project key equals the session's")
		}
		store := NewInMemorySessionStore()
		if err := ImportSessionToStore(ctx, importSessionID, store, ImportOptions{}); err != nil {
			t.Fatal(err)
		}
		importWantEntries(t, store.Entries(SessionKey{ProjectKey: pk, SessionID: importSessionID}), importEntries(0, 1))
	})
}
