//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	claude "github.com/orshih6/claude-agent-sdk-go"
)

// projectDirOf removes the transcripts a test created under
// ~/.claude/projects for its temporary cwd.
func cleanupProject(t *testing.T, cwd string) {
	t.Cleanup(func() {
		for _, s := range claude.ListSessions(claude.ListSessionsOptions{Directory: cwd, ExcludeWorktrees: true}) {
			_ = claude.DeleteSession(s.SessionID, cwd)
		}
		home, _ := os.UserHomeDir()
		_ = os.Remove(filepath.Join(home, ".claude", "projects", claude.ProjectKeyForDirectory(cwd)))
	})
}

func TestSessionHelpersOnRealTranscripts(t *testing.T) {
	cwd := t.TempDir()
	cleanupProject(t, cwd)
	first := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "The codeword is MARMOT-7. Reply only: noted", opts(t, &claude.Options{Cwd: cwd, MaxTurns: 1})))
	sid := first.result.SessionID

	list := claude.ListSessions(claude.ListSessionsOptions{Directory: cwd})
	if len(list) != 1 || list[0].SessionID != sid {
		t.Fatalf("ListSessions = %+v", list)
	}
	if !strings.Contains(list[0].FirstPrompt, "MARMOT-7") || list[0].CreatedAt == 0 || list[0].FileSize == 0 {
		t.Fatalf("info = %+v", list[0])
	}
	msgs := claude.GetSessionMessages(sid, cwd, 0, 0)
	if len(msgs) < 2 || msgs[0].Type != "user" || msgs[len(msgs)-1].Type != "assistant" {
		t.Fatalf("messages = %+v", msgs)
	}

	if err := claude.RenameSession(sid, "Marmot test", cwd); err != nil {
		t.Fatal(err)
	}
	tag := "e2e"
	if err := claude.TagSession(sid, &tag, cwd); err != nil {
		t.Fatal(err)
	}
	info := claude.GetSessionInfo(sid, cwd)
	if info == nil || info.CustomTitle != "Marmot test" || info.Tag != "e2e" || info.Summary != "Marmot test" {
		t.Fatalf("after rename/tag: %+v", info)
	}

	fork, err := claude.ForkSession(sid, claude.ForkOptions{Directory: cwd})
	if err != nil {
		t.Fatal(err)
	}
	finfo := claude.GetSessionInfo(fork.SessionID, cwd)
	if finfo == nil || finfo.CustomTitle != "Marmot test (fork)" {
		t.Fatalf("fork info = %+v", finfo)
	}
	// The CLI can resume the fork and still knows the codeword.
	resumed := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "What is the codeword? Reply with just it.", opts(t, &claude.Options{Cwd: cwd, MaxTurns: 1, Resume: fork.SessionID})))
	if !strings.Contains(resumed.text, "MARMOT-7") {
		t.Fatalf("resumed fork forgot: %q", resumed.text)
	}

	if err := claude.DeleteSession(sid, cwd); err != nil {
		t.Fatal(err)
	}
	if claude.GetSessionInfo(sid, cwd) != nil {
		t.Fatal("deleted session still found")
	}
}

func TestSessionStoreMirrorAndResumeFromStore(t *testing.T) {
	cwd := t.TempDir()
	cleanupProject(t, cwd)
	store := claude.NewInMemorySessionStore()
	first := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "The secret animal is an AXOLOTL. Reply only: ok", opts(t, &claude.Options{Cwd: cwd, MaxTurns: 1, SessionStore: store})))
	sid := first.result.SessionID
	key := claude.SessionKey{ProjectKey: claude.ProjectKeyForDirectory(cwd), SessionID: sid}
	if len(store.Entries(key)) == 0 {
		t.Fatal("nothing was mirrored to the store")
	}
	msgs, err := claude.GetSessionMessagesFromStore(context.Background(), store, sid, cwd, 0, 0)
	if err != nil || len(msgs) < 2 {
		t.Fatalf("messages from store = %d, %v", len(msgs), err)
	}
	listed, err := claude.ListSessionsFromStore(context.Background(), store, cwd, 0, 0)
	if err != nil || len(listed) != 1 || listed[0].SessionID != sid {
		t.Fatalf("ListSessionsFromStore = %+v, %v", listed, err)
	}

	// Remove the local transcript: the resume must come from the store.
	if err := claude.DeleteSession(sid, cwd); err != nil {
		t.Fatal(err)
	}
	resumed := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "What is the secret animal? Reply with just the word.", opts(t, &claude.Options{Cwd: cwd, MaxTurns: 1, SessionStore: store, Resume: sid})))
	if !strings.Contains(strings.ToUpper(resumed.text), "AXOLOTL") {
		t.Fatalf("store-backed resume forgot: %q", resumed.text)
	}
	if n := len(store.Entries(key)); n <= len(msgs) {
		t.Fatalf("the resumed turn was not mirrored (entries=%d)", n)
	}
}

func TestImportSessionToStore(t *testing.T) {
	cwd := t.TempDir()
	cleanupProject(t, cwd)
	r := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "Reply only: imported", opts(t, &claude.Options{Cwd: cwd, MaxTurns: 1})))
	store := claude.NewInMemorySessionStore()
	if err := claude.ImportSessionToStore(context.Background(), r.result.SessionID, store, claude.ImportOptions{Directory: cwd}); err != nil {
		t.Fatal(err)
	}
	local := claude.GetSessionMessages(r.result.SessionID, cwd, 0, 0)
	fromStore, _ := claude.GetSessionMessagesFromStore(context.Background(), store, r.result.SessionID, cwd, 0, 0)
	if len(local) == 0 || len(local) != len(fromStore) {
		t.Fatalf("local=%d store=%d", len(local), len(fromStore))
	}
}

// ---------- TypeScript-SDK features ----------

func TestTitleAndPersistSession(t *testing.T) {
	cwd := t.TempDir()
	cleanupProject(t, cwd)
	r := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "Reply only: hi", opts(t, &claude.Options{Cwd: cwd, MaxTurns: 1, Title: "Titled from Go"})))
	info := claude.GetSessionInfo(r.result.SessionID, cwd)
	if info == nil || info.Summary != "Titled from Go" {
		t.Fatalf("info = %+v", info)
	}
	cwd2 := t.TempDir()
	cleanupProject(t, cwd2)
	r = mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "Reply only: hi", opts(t, &claude.Options{Cwd: cwd2, MaxTurns: 1, PersistSession: claude.Bool(false)})))
	if claude.GetSessionInfo(r.result.SessionID, cwd2) != nil {
		t.Fatal("PersistSession false still wrote a transcript")
	}
}

func TestPermissionPromptsNoneDeniesWithoutAsking(t *testing.T) {
	file := filepath.Join(t.TempDir(), "never-"+randID())
	called := false
	r := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "Run the command: touch "+file+" . If it is denied, just say so.", opts(t, &claude.Options{MaxTurns: 3, PermissionPrompts: "none",
		CanUseTool: func(ctx context.Context, n string, in map[string]any, p claude.ToolPermissionContext) (claude.PermissionResult, error) {
			called = true
			return &claude.PermissionAllow{}, nil
		}})))
	if called {
		t.Fatal("PermissionPrompts none must never ask CanUseTool")
	}
	if _, err := os.Stat(file); err == nil {
		t.Fatal("the command ran")
	}
	if r.result == nil {
		t.Fatal("no result")
	}
}

func TestServerInfoAccessorsAndNewControls(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "note.txt"), []byte("hello from a file"), 0o644)
	c := connect(t, opts(t, &claude.Options{Cwd: dir}))
	ctx := ctxFor(t, 2*time.Minute)
	if len(c.SupportedCommands()) == 0 || len(c.SupportedModels()) == 0 {
		t.Fatalf("commands=%d models=%d", len(c.SupportedCommands()), len(c.SupportedModels()))
	}
	if err := c.SetMaxThinkingTokens(ctx, claude.Int(1024), ""); err != nil {
		t.Fatalf("SetMaxThinkingTokens: %v", err)
	}
	if err := c.ApplyFlagSettings(ctx, map[string]any{"includeCoAuthoredBy": false}); err != nil {
		t.Fatalf("ApplyFlagSettings: %v", err)
	}
	fr, err := c.ReadFile(ctx, filepath.Join(dir, "note.txt"), 0, "")
	if err != nil || !strings.Contains(jsonOf(fr), "hello from a file") {
		t.Fatalf("ReadFile = %v, %v", fr, err)
	}
	usage, err := c.ContextUsageDetail(ctx, "summary")
	if err != nil || usage == nil {
		t.Fatalf("ContextUsageDetail = %v, %v", usage, err)
	}
	ir, err := c.InterruptWithOptions(ctx, true)
	if err != nil || ir == nil {
		t.Fatalf("InterruptWithOptions = %v, %v", ir, err)
	}
	if r := ask(t, c, "Reply with exactly: alive"); !strings.Contains(strings.ToLower(r.text), "alive") {
		t.Fatalf("session after controls: %q", r.text)
	}
}

func TestSetMCPServersAddsInProcessToolMidSession(t *testing.T) {
	var calls []string
	c := connect(t, opts(t, &claude.Options{AllowedTools: []string{"mcp__late__shout"}}))
	ctx := ctxFor(t, 2*time.Minute)
	shout := claude.NewTool("shout", "Upper-case a word", func(ctx context.Context, a struct {
		Word string `json:"word"`
	}) (*claude.ToolResult, error) {
		calls = append(calls, a.Word)
		return claude.TextResult(strings.ToUpper(a.Word) + "!!!"), nil
	})
	res, err := c.SetMCPServers(ctx, map[string]claude.MCPServerConfig{"late": claude.NewMCPServer("late", "1.0.0", shout)})
	if err != nil || !slices.Contains(res.Added, "late") {
		t.Fatalf("SetMCPServers = %+v, %v", res, err)
	}
	r := ask(t, c, "Use the mcp__late__shout tool on the word 'gopher' and tell me what it returned.")
	if len(calls) == 0 || !strings.Contains(r.text, "GOPHER") {
		t.Fatalf("calls=%v text=%q", calls, r.text)
	}
}

func TestToolUseSummaryOrProgressMessagesParse(t *testing.T) {
	// Not every CLI build emits these; this only checks that nothing in a
	// tool-using run fails to parse and that unknown kinds are skipped.
	r := mustDrain(t, claude.Query(ctxFor(t, 2*time.Minute), "Run: sleep 2 && echo done", opts(t, &claude.Options{AllowedTools: []string{"Bash"}, MaxTurns: 3})))
	if r.result == nil || r.result.IsError {
		t.Fatalf("result = %+v", r.result)
	}
}

func jsonOf(v any) string { b, _ := json.Marshal(v); return string(b) }
