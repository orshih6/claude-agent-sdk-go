package claude

// Ported from claude-agent-sdk-python tests/test_session_summary.py.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const sumDir = "/workspace/project"

var sumProjectKey = ProjectKeyForDirectory(sumDir)

var sumKey = SessionKey{ProjectKey: sumProjectKey, SessionID: "11111111-1111-4111-8111-111111111111"}

// sumUser builds a user entry; extra adds top-level keys.
func sumUser(content any, ts string, extra map[string]any) map[string]any {
	if ts == "" {
		ts = "2024-01-01T00:00:00.000Z"
	}
	e := map[string]any{"type": "user", "timestamp": ts, "message": map[string]any{"role": "user", "content": content}}
	for k, v := range extra {
		e[k] = v
	}
	return e
}

func sumEntries(e ...map[string]any) []map[string]any { return e }

// ---------- FoldSessionSummary ----------

func TestSummaryFoldSessionSummary(t *testing.T) {
	t.Run("init_from_none", func(t *testing.T) {
		s := FoldSessionSummary(nil, sumKey, nil)
		want := SessionSummaryEntry{SessionID: sumKey.SessionID, MTime: 0, Data: map[string]any{}}
		if !reflect.DeepEqual(s, want) {
			t.Fatalf("got %+v, want %+v", s, want)
		}
	})
	t.Run("set_once_fields_freeze", func(t *testing.T) {
		s := FoldSessionSummary(nil, sumKey, sumEntries(
			map[string]any{"type": "x", "timestamp": "2024-01-01T00:00:00.000Z", "cwd": "/a", "isSidechain": false},
			map[string]any{"type": "x", "timestamp": "2024-01-01T00:00:05.000Z", "cwd": "/b"},
		))
		check := func(s SessionSummaryEntry) {
			t.Helper()
			if s.Data["created_at"] != int64(1704067200000) || s.Data["cwd"] != "/a" || s.Data["is_sidechain"] != false {
				t.Fatalf("data = %v", s.Data)
			}
		}
		check(s)
		s2 := FoldSessionSummary(&s, sumKey, sumEntries(
			map[string]any{"type": "x", "timestamp": "2024-01-02T00:00:00.000Z", "cwd": "/c", "isSidechain": true},
		))
		check(s2)
	})
	t.Run("last_wins_overwrite", func(t *testing.T) {
		s := FoldSessionSummary(nil, sumKey, sumEntries(
			map[string]any{"type": "x", "timestamp": "2024-01-01T00:00:00Z", "customTitle": "t1", "gitBranch": "main"},
			map[string]any{"type": "x", "timestamp": "2024-01-01T00:00:01Z", "customTitle": "t2"},
		))
		if s.Data["custom_title"] != "t2" || s.Data["git_branch"] != "main" {
			t.Fatalf("data = %v", s.Data)
		}
		s2 := FoldSessionSummary(&s, sumKey, sumEntries(
			map[string]any{"type": "x", "aiTitle": "ai", "lastPrompt": "lp", "summary": "sm", "gitBranch": "dev"},
		))
		want := map[string]any{"custom_title": "t2", "ai_title": "ai", "last_prompt": "lp", "summary_hint": "sm", "git_branch": "dev"}
		for k, v := range want {
			if s2.Data[k] != v {
				t.Fatalf("data[%s] = %v, want %v", k, s2.Data[k], v)
			}
		}
	})
	t.Run("mtime_not_derived_from_entries", func(t *testing.T) {
		s := FoldSessionSummary(nil, sumKey, sumEntries(
			map[string]any{"type": "x", "timestamp": "2024-01-01T00:00:05.000Z"},
			map[string]any{"type": "x", "timestamp": "2024-01-01T00:00:01.000Z"},
		))
		if s.MTime != 0 {
			t.Fatalf("MTime = %d, want 0", s.MTime)
		}
		prev := SessionSummaryEntry{SessionID: sumKey.SessionID, MTime: 42, Data: map[string]any{}}
		s2 := FoldSessionSummary(&prev, sumKey, sumEntries(map[string]any{"type": "x", "timestamp": "2024-01-01T00:00:10.000Z"}))
		if s2.MTime != 42 {
			t.Fatalf("MTime = %d, want 42", s2.MTime)
		}
	})
	t.Run("tag_set_and_clear", func(t *testing.T) {
		s := FoldSessionSummary(nil, sumKey, sumEntries(map[string]any{"type": "tag", "tag": "wip"}))
		if s.Data["tag"] != "wip" {
			t.Fatalf("tag = %v", s.Data["tag"])
		}
		s2 := FoldSessionSummary(&s, sumKey, sumEntries(map[string]any{"type": "tag", "tag": ""}))
		if _, ok := s2.Data["tag"]; ok {
			t.Fatalf("tag not cleared: %v", s2.Data)
		}
		s3 := FoldSessionSummary(&s, sumKey, sumEntries(map[string]any{"type": "user", "tag": "ignored"}))
		if s3.Data["tag"] != "wip" {
			t.Fatalf("tag = %v", s3.Data["tag"])
		}
	})
	t.Run("sidechain_from_first_entry", func(t *testing.T) {
		s := FoldSessionSummary(nil, sumKey, sumEntries(map[string]any{"type": "x", "timestamp": "2024-01-01T00:00:00Z", "isSidechain": true}))
		if s.Data["is_sidechain"] != true {
			t.Fatalf("is_sidechain = %v", s.Data["is_sidechain"])
		}
	})
	t.Run("sidechain_latched_when_first_entry_lacks_timestamp", func(t *testing.T) {
		s := FoldSessionSummary(nil, sumKey, sumEntries(
			map[string]any{"type": "user", "isSidechain": true},
			map[string]any{"type": "x", "timestamp": "2024-01-01T00:00:00Z"},
		))
		if s.Data["is_sidechain"] != true {
			t.Fatalf("is_sidechain = %v", s.Data["is_sidechain"])
		}
		if s.Data["created_at"] != int64(1704067200000) {
			t.Fatalf("created_at = %v", s.Data["created_at"])
		}
	})
	t.Run("first_prompt_skips_meta_tool_result_and_compact", func(t *testing.T) {
		s := FoldSessionSummary(nil, sumKey, sumEntries(
			sumUser("ignored meta", "", map[string]any{"isMeta": true}),
			sumUser("ignored compact", "", map[string]any{"isCompactSummary": true}),
			sumUser([]any{map[string]any{"type": "tool_result", "tool_use_id": "x", "content": "res"}}, "", nil),
			sumUser("real first", "", nil),
			sumUser("not me", "", nil),
		))
		if s.Data["first_prompt"] != "real first" || s.Data["first_prompt_locked"] != true {
			t.Fatalf("data = %v", s.Data)
		}
	})
	t.Run("first_prompt_command_fallback", func(t *testing.T) {
		s := FoldSessionSummary(nil, sumKey, sumEntries(
			sumUser("<command-name>/init</command-name> stuff", "", nil),
			sumUser("<command-name>/second</command-name>", "", nil),
		))
		if s.Data["first_prompt_locked"] == true {
			t.Fatal("first_prompt locked by a command")
		}
		if s.Data["command_fallback"] != "/init" {
			t.Fatalf("command_fallback = %v", s.Data["command_fallback"])
		}
		s2 := FoldSessionSummary(&s, sumKey, sumEntries(sumUser("now real", "", nil)))
		if s2.Data["first_prompt"] != "now real" || s2.Data["first_prompt_locked"] != true {
			t.Fatalf("data = %v", s2.Data)
		}
	})
	t.Run("first_prompt_skip_pattern", func(t *testing.T) {
		s := FoldSessionSummary(nil, sumKey, sumEntries(
			sumUser("<local-command-stdout> some output", "", nil),
			sumUser("hello", "", nil),
		))
		if s.Data["first_prompt"] != "hello" {
			t.Fatalf("first_prompt = %v", s.Data["first_prompt"])
		}
	})
	t.Run("first_prompt_truncated", func(t *testing.T) {
		s := FoldSessionSummary(nil, sumKey, sumEntries(sumUser(strings.Repeat("x", 300), "", nil)))
		fp, _ := s.Data["first_prompt"].(string)
		if n := len([]rune(fp)); n > 201 {
			t.Fatalf("first_prompt has %d characters", n)
		}
		if !strings.HasSuffix(fp, "…") {
			t.Fatalf("first_prompt %q lacks the ellipsis", fp)
		}
	})
	t.Run("prev_is_not_mutated", func(t *testing.T) {
		prev := SessionSummaryEntry{SessionID: "a", MTime: 5, Data: map[string]any{}}
		FoldSessionSummary(&prev, sumKey, sumEntries(map[string]any{"type": "x", "customTitle": "t"}))
		if !reflect.DeepEqual(prev, SessionSummaryEntry{SessionID: "a", MTime: 5, Data: map[string]any{}}) {
			t.Fatalf("prev mutated: %+v", prev)
		}
	})
}

// ---------- summaryToSessionInfo ----------

func TestSummaryToSessionInfo(t *testing.T) {
	t.Run("sidechain_returns_none", func(t *testing.T) {
		if info := summaryToSessionInfo(SessionSummaryEntry{SessionID: "s", MTime: 1, Data: map[string]any{"is_sidechain": true, "custom_title": "t"}}, ""); info != nil {
			t.Fatalf("got %+v, want nil", info)
		}
	})
	t.Run("empty_summary_returns_none", func(t *testing.T) {
		if info := summaryToSessionInfo(SessionSummaryEntry{SessionID: "s", MTime: 1, Data: map[string]any{}}, ""); info != nil {
			t.Fatalf("got %+v, want nil", info)
		}
	})
	t.Run("precedence_chain", func(t *testing.T) {
		data := map[string]any{
			"first_prompt": "fp", "first_prompt_locked": true, "command_fallback": "/cmd",
			"summary_hint": "sh", "last_prompt": "lp", "ai_title": "ai", "custom_title": "ct",
		}
		base := SessionSummaryEntry{SessionID: "s", MTime: 1, Data: data}
		get := func() SessionInfo {
			t.Helper()
			info := summaryToSessionInfo(base, "")
			if info == nil {
				t.Fatal("info is nil")
			}
			return *info
		}
		if i := get(); i.Summary != "ct" || i.CustomTitle != "ct" {
			t.Fatalf("%+v", i)
		}
		delete(data, "custom_title")
		if i := get(); i.Summary != "ai" || i.CustomTitle != "ai" {
			t.Fatalf("%+v", i)
		}
		delete(data, "ai_title")
		if i := get(); i.Summary != "lp" || i.CustomTitle != "" {
			t.Fatalf("%+v", i)
		}
		delete(data, "last_prompt")
		if i := get(); i.Summary != "sh" {
			t.Fatalf("%+v", i)
		}
		delete(data, "summary_hint")
		if i := get(); i.Summary != "fp" || i.FirstPrompt != "fp" {
			t.Fatalf("%+v", i)
		}
		data["first_prompt_locked"] = false
		if i := get(); i.Summary != "/cmd" || i.FirstPrompt != "/cmd" {
			t.Fatalf("%+v", i)
		}
	})
	t.Run("cwd_fallback_to_project_path", func(t *testing.T) {
		info := summaryToSessionInfo(SessionSummaryEntry{SessionID: "s", MTime: 1, Data: map[string]any{"custom_title": "t"}}, "/proj")
		if info == nil || info.Cwd != "/proj" {
			t.Fatalf("%+v", info)
		}
		info2 := summaryToSessionInfo(SessionSummaryEntry{SessionID: "s", MTime: 1, Data: map[string]any{"custom_title": "t", "cwd": "/own"}}, "/proj")
		if info2 == nil || info2.Cwd != "/own" {
			t.Fatalf("%+v", info2)
		}
	})
	t.Run("field_passthrough", func(t *testing.T) {
		info := summaryToSessionInfo(SessionSummaryEntry{SessionID: "s", MTime: 99, Data: map[string]any{
			"custom_title": "t", "git_branch": "main", "tag": "wip", "created_at": 50,
		}}, "")
		if info == nil {
			t.Fatal("info is nil")
		}
		if info.SessionID != "s" || info.LastModified != 99 || info.GitBranch != "main" || info.Tag != "wip" || info.CreatedAt != 50 {
			t.Fatalf("%+v", info)
		}
		// FileSize is local-JSONL-only; store-backed summaries leave it 0 (Python None).
		if info.FileSize != 0 {
			t.Fatalf("FileSize = %d", info.FileSize)
		}
	})
}

// ---------- InMemorySessionStore.ListSessionSummaries ----------

func TestSummaryInMemoryListSessionSummaries(t *testing.T) {
	ctx := context.Background()
	mustAppend := func(t *testing.T, s SessionStore, k SessionKey, e ...map[string]any) {
		t.Helper()
		if err := s.Append(ctx, k, e); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("tracks_appends", func(t *testing.T) {
		store := NewInMemorySessionStore()
		a := SessionKey{ProjectKey: sumProjectKey, SessionID: "a"}
		b := SessionKey{ProjectKey: sumProjectKey, SessionID: "b"}
		mustAppend(t, store, a, sumUser("hello a", "2024-01-01T00:00:00Z", nil))
		mustAppend(t, store, a, map[string]any{"type": "x", "customTitle": "Title A"})
		mustAppend(t, store, b, sumUser("hello b", "2024-01-02T00:00:00Z", nil))
		list, err := store.ListSessionSummaries(ctx, sumProjectKey)
		if err != nil {
			t.Fatal(err)
		}
		by := map[string]SessionSummaryEntry{}
		for _, s := range list {
			by[s.SessionID] = s
		}
		if len(by) != 2 || by["a"].Data == nil || by["b"].Data == nil {
			t.Fatalf("summaries = %+v", list)
		}
		if by["a"].Data["custom_title"] != "Title A" || by["a"].Data["first_prompt"] != "hello a" || by["b"].Data["first_prompt"] != "hello b" {
			t.Fatalf("summaries = %+v", list)
		}
	})
	t.Run("subpath_appends_ignored", func(t *testing.T) {
		store := NewInMemorySessionStore()
		main := SessionKey{ProjectKey: sumProjectKey, SessionID: "m"}
		sub := SessionKey{ProjectKey: sumProjectKey, SessionID: "m", Subpath: "subagents/agent-1"}
		mustAppend(t, store, main, sumUser("main prompt", "", nil))
		mustAppend(t, store, sub, sumUser("sub prompt", "", nil), map[string]any{"type": "x", "customTitle": "sub"})
		list, _ := store.ListSessionSummaries(ctx, sumProjectKey)
		if len(list) != 1 || list[0].Data["first_prompt"] != "main prompt" {
			t.Fatalf("summaries = %+v", list)
		}
		if _, ok := list[0].Data["custom_title"]; ok {
			t.Fatalf("subpath append leaked into summary: %+v", list[0])
		}
	})
	t.Run("delete_drops_summary", func(t *testing.T) {
		store := NewInMemorySessionStore()
		k := SessionKey{ProjectKey: sumProjectKey, SessionID: "x"}
		mustAppend(t, store, k, sumUser("hi", "", nil))
		if list, _ := store.ListSessionSummaries(ctx, sumProjectKey); len(list) != 1 {
			t.Fatalf("summaries = %+v", list)
		}
		if err := store.Delete(ctx, k); err != nil {
			t.Fatal(err)
		}
		if list, _ := store.ListSessionSummaries(ctx, sumProjectKey); len(list) != 0 {
			t.Fatalf("summaries = %+v", list)
		}
	})
	t.Run("project_isolation", func(t *testing.T) {
		store := NewInMemorySessionStore()
		mustAppend(t, store, SessionKey{ProjectKey: "A", SessionID: "s"}, sumUser("a", "", nil))
		mustAppend(t, store, SessionKey{ProjectKey: "B", SessionID: "s"}, sumUser("b", "", nil))
		for pk, want := range map[string]int{"A": 1, "B": 1, "C": 0} {
			if list, _ := store.ListSessionSummaries(ctx, pk); len(list) != want {
				t.Fatalf("project %s: %d summaries, want %d", pk, len(list), want)
			}
		}
	})
}

// ---------- ListSessionsFromStore fast path ----------

// sumStore wraps InMemorySessionStore with overridable methods, standing in
// for the Python subclasses.
type sumStore struct {
	*InMemorySessionStore
	load      func(ctx context.Context, key SessionKey) ([]map[string]any, error)
	list      func(ctx context.Context, projectKey string) ([]SessionStoreListEntry, error)
	summaries func(ctx context.Context, projectKey string) ([]SessionSummaryEntry, error)
	mu        sync.Mutex
	loadCalls []string
}

func newSumStore() *sumStore { return &sumStore{InMemorySessionStore: NewInMemorySessionStore()} }

func (s *sumStore) Load(ctx context.Context, key SessionKey) ([]map[string]any, error) {
	s.mu.Lock()
	s.loadCalls = append(s.loadCalls, key.SessionID)
	s.mu.Unlock()
	if s.load != nil {
		return s.load(ctx, key)
	}
	return s.InMemorySessionStore.Load(ctx, key)
}

func (s *sumStore) ListSessions(ctx context.Context, projectKey string) ([]SessionStoreListEntry, error) {
	if s.list != nil {
		return s.list(ctx, projectKey)
	}
	return s.InMemorySessionStore.ListSessions(ctx, projectKey)
}

func (s *sumStore) ListSessionSummaries(ctx context.Context, projectKey string) ([]SessionSummaryEntry, error) {
	if s.summaries != nil {
		return s.summaries(ctx, projectKey)
	}
	return s.InMemorySessionStore.ListSessionSummaries(ctx, projectKey)
}

func (s *sumStore) calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.loadCalls...)
}

func sumAppend(t *testing.T, s SessionStore, sid string, e ...map[string]any) {
	t.Helper()
	if err := s.Append(context.Background(), SessionKey{ProjectKey: sumProjectKey, SessionID: sid}, e); err != nil {
		t.Fatal(err)
	}
}

func sumList(t *testing.T, s SessionStore, limit, offset int) []SessionInfo {
	t.Helper()
	out, err := ListSessionsFromStore(context.Background(), s, sumDir, limit, offset)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sumIDs(infos []SessionInfo) []string {
	var ids []string
	for _, i := range infos {
		ids = append(ids, i.SessionID)
	}
	return ids
}

func sumIDSet(infos []SessionInfo) map[string]bool {
	m := map[string]bool{}
	for _, i := range infos {
		m[i.SessionID] = true
	}
	return m
}

func TestSummaryListSessionsFromStoreFastPath(t *testing.T) {
	t.Run("fast_path_skips_load", func(t *testing.T) {
		store := newSumStore()
		sidA, sidB := NewUUID(), NewUUID()
		sumAppend(t, store, sidA, sumUser("first a", "2024-01-01T00:00:00Z", map[string]any{"cwd": sumDir}))
		sumAppend(t, store, sidB, sumUser("first b", "2024-01-02T00:00:00Z", map[string]any{"cwd": sumDir}))
		store.load = func(context.Context, SessionKey) ([]map[string]any, error) {
			t.Error("Load must not be called on the fast path")
			return nil, errors.New("boom")
		}
		sessions := sumList(t, store, 0, 0)
		if !reflect.DeepEqual(sumIDSet(sessions), map[string]bool{sidA: true, sidB: true}) {
			t.Fatalf("sessions = %v", sumIDs(sessions))
		}
		if sessions[0].SessionID != sidB || sessions[0].Summary != "first b" || sessions[1].FirstPrompt != "first a" {
			t.Fatalf("sessions = %+v", sessions)
		}
	})
	t.Run("fast_path_filters_sidechain_and_empty", func(t *testing.T) {
		store := NewInMemorySessionStore()
		sidMain, sidSide, sidEmpty := NewUUID(), NewUUID(), NewUUID()
		sumAppend(t, store, sidMain, sumUser("hello", "2024-01-01T00:00:00Z", nil))
		sumAppend(t, store, sidSide, map[string]any{"type": "user", "timestamp": "2024-01-01T00:00:00Z", "isSidechain": true, "message": map[string]any{"content": "x"}})
		sumAppend(t, store, sidEmpty, map[string]any{"type": "x", "timestamp": "2024-01-01T00:00:00Z"})
		if got := sumIDSet(sumList(t, store, 0, 0)); !reflect.DeepEqual(got, map[string]bool{sidMain: true}) {
			t.Fatalf("sessions = %v", got)
		}
	})
	t.Run("fast_path_limit_offset", func(t *testing.T) {
		store := NewInMemorySessionStore()
		var sids []string
		for i := 0; i < 5; i++ {
			sid := NewUUID()
			sids = append(sids, sid)
			sumAppend(t, store, sid, sumUser(fmt.Sprintf("p%d", i), fmt.Sprintf("2024-01-0%dT00:00:00Z", i+1), nil))
		}
		page := sumList(t, store, 2, 1)
		if !reflect.DeepEqual(sumIDs(page), []string{sids[3], sids[2]}) {
			t.Fatalf("page = %v", sumIDs(page))
		}
	})
	t.Run("not_implemented_falls_back_to_load", func(t *testing.T) {
		store := newSumStore()
		store.summaries = func(context.Context, string) ([]SessionSummaryEntry, error) { return nil, ErrNotImplemented }
		sid := NewUUID()
		sumAppend(t, store, sid, sumUser("hi", "2024-01-01T00:00:00Z", nil))
		sessions := sumList(t, store, 0, 0)
		if len(sessions) != 1 || sessions[0].Summary != "hi" {
			t.Fatalf("sessions = %+v", sessions)
		}
	})
	t.Run("mixed_sessions_gap_filled", func(t *testing.T) {
		sidWith, sidWithout := NewUUID(), NewUUID()
		store := newSumStore()
		store.summaries = func(ctx context.Context, pk string) ([]SessionSummaryEntry, error) {
			full, err := store.InMemorySessionStore.ListSessionSummaries(ctx, pk)
			var out []SessionSummaryEntry
			for _, s := range full {
				if s.SessionID == sidWith {
					out = append(out, s)
				}
			}
			return out, err
		}
		sumAppend(t, store, sidWith, sumUser("has sidecar", "2024-01-02T00:00:00Z", nil))
		sumAppend(t, store, sidWithout, sumUser("no sidecar", "2024-01-01T00:00:00Z", nil))
		sessions := sumList(t, store, 0, 0)
		by := map[string]SessionInfo{}
		for _, s := range sessions {
			by[s.SessionID] = s
		}
		if len(by) != 2 || by[sidWith].Summary != "has sidecar" || by[sidWithout].Summary != "no sidecar" {
			t.Fatalf("sessions = %+v", sessions)
		}
		if got := store.calls(); !reflect.DeepEqual(got, []string{sidWithout}) {
			t.Fatalf("Load calls = %v, want [%s]", got, sidWithout)
		}
		if sessions[0].SessionID != sidWithout {
			t.Fatalf("newest = %s, want %s", sessions[0].SessionID, sidWithout)
		}
	})
	t.Run("gap_fill_load_bounded_by_limit", func(t *testing.T) {
		sidWith := NewUUID()
		store := newSumStore()
		store.summaries = func(ctx context.Context, pk string) ([]SessionSummaryEntry, error) {
			full, err := store.InMemorySessionStore.ListSessionSummaries(ctx, pk)
			var out []SessionSummaryEntry
			for _, s := range full {
				if s.SessionID == sidWith {
					out = append(out, s)
				}
			}
			return out, err
		}
		for i := 0; i < 5; i++ {
			sumAppend(t, store, NewUUID(), sumUser(fmt.Sprintf("without %d", i), fmt.Sprintf("2024-01-0%dT00:00:00Z", i+1), nil))
		}
		sumAppend(t, store, sidWith, sumUser("with", "2024-01-10T00:00:00Z", nil))
		page := sumList(t, store, 2, 0)
		if len(page) != 2 || page[0].SessionID != sidWith {
			t.Fatalf("page = %+v", page)
		}
		if n := len(store.calls()); n != 1 {
			t.Fatalf("Load calls = %d, want 1", n)
		}
	})
	t.Run("sidechain_summary_does_not_consume_page_slot", func(t *testing.T) {
		store := NewInMemorySessionStore()
		sids := []string{NewUUID(), NewUUID(), NewUUID()}
		sumAppend(t, store, sids[2], sumUser("real 2", "2024-01-01T00:00:00Z", nil))
		sumAppend(t, store, sids[1], sumUser("real 1", "2024-01-02T00:00:00Z", nil))
		sumAppend(t, store, sids[0], map[string]any{"type": "user", "timestamp": "2024-01-03T00:00:00Z", "isSidechain": true, "message": map[string]any{"content": "x"}})
		page := sumList(t, store, 2, 0)
		if !reflect.DeepEqual(sumIDs(page), []string{sids[1], sids[2]}) {
			t.Fatalf("page = %v", sumIDs(page))
		}
	})
	t.Run("stale_sidecar_triggers_gap_fill", func(t *testing.T) {
		sid := NewUUID()
		const staleMTime = int64(1_704_067_260_000)
		const freshMTime = int64(1_704_153_660_000)
		store := newSumStore()
		store.summaries = func(_ context.Context, pk string) ([]SessionSummaryEntry, error) {
			if pk != sumProjectKey {
				return []SessionSummaryEntry{}, nil
			}
			return []SessionSummaryEntry{{SessionID: sid, MTime: staleMTime, Data: map[string]any{
				"custom_title": "old", "first_prompt": "old prompt", "first_prompt_locked": true, "created_at": staleMTime,
			}}}, nil
		}
		sumAppend(t, store, sid,
			sumUser("fresh prompt", "2024-01-02T00:00:00Z", nil),
			map[string]any{"type": "x", "timestamp": "2024-01-02T00:01:00Z", "customTitle": "fresh"},
		)
		listed, _ := store.InMemorySessionStore.ListSessions(context.Background(), sumProjectKey)
		if listed[0].MTime <= staleMTime {
			t.Fatalf("setup: listed mtime %d not after stale %d", listed[0].MTime, staleMTime)
		}
		sessions := sumList(t, store, 0, 0)
		if len(sessions) != 1 {
			t.Fatalf("sessions = %+v", sessions)
		}
		info := sessions[0]
		if info.SessionID != sid || info.CustomTitle != "fresh" || info.Summary != "fresh" || info.LastModified < freshMTime {
			t.Fatalf("info = %+v", info)
		}
		if got := store.calls(); !reflect.DeepEqual(got, []string{sid}) {
			t.Fatalf("Load calls = %v", got)
		}
	})
	t.Run("fresh_sidecar_with_storage_newer_mtime_not_gap_filled", func(t *testing.T) {
		sid := NewUUID()
		const t1 = int64(1_704_067_200_000)
		const t2 = int64(1_704_067_200_250)
		store := newSumStore()
		store.list = func(ctx context.Context, pk string) ([]SessionStoreListEntry, error) {
			full, err := store.InMemorySessionStore.ListSessions(ctx, pk)
			out := []SessionStoreListEntry{}
			for _, e := range full {
				out = append(out, SessionStoreListEntry{SessionID: e.SessionID, MTime: t2})
			}
			return out, err
		}
		store.summaries = func(ctx context.Context, pk string) ([]SessionSummaryEntry, error) {
			full, err := store.InMemorySessionStore.ListSessionSummaries(ctx, pk)
			out := []SessionSummaryEntry{}
			for _, s := range full {
				out = append(out, SessionSummaryEntry{SessionID: s.SessionID, MTime: t2, Data: s.Data})
			}
			return out, err
		}
		sumAppend(t, store, sid,
			sumUser("fresh prompt", "2024-01-01T00:00:00.000Z", nil),
			map[string]any{"type": "x", "timestamp": "2024-01-01T00:00:00.000Z", "customTitle": "fresh"},
		)
		listed, _ := store.ListSessions(context.Background(), sumProjectKey)
		summ, _ := store.ListSessionSummaries(context.Background(), sumProjectKey)
		if listed[0].MTime != t2 || summ[0].MTime != t2 || !(t2 > t1) {
			t.Fatal("setup")
		}
		sessions := sumList(t, store, 0, 0)
		if len(sessions) != 1 || sessions[0].SessionID != sid || sessions[0].Summary != "fresh" || sessions[0].LastModified != t2 {
			t.Fatalf("sessions = %+v", sessions)
		}
		if got := store.calls(); len(got) != 0 {
			t.Fatalf("Load calls = %v, want none", got)
		}
	})
	t.Run("summary_without_listing_is_dropped", func(t *testing.T) {
		sidReal, sidGhost := NewUUID(), NewUUID()
		store := newSumStore()
		store.list = func(ctx context.Context, pk string) ([]SessionStoreListEntry, error) {
			full, err := store.InMemorySessionStore.ListSessions(ctx, pk)
			out := []SessionStoreListEntry{}
			for _, e := range full {
				if e.SessionID != sidGhost {
					out = append(out, e)
				}
			}
			return out, err
		}
		sumAppend(t, store, sidReal, sumUser("real", "2024-01-02T00:00:00Z", nil))
		sumAppend(t, store, sidGhost, sumUser("ghost", "2024-01-01T00:00:00Z", nil))
		if got := sumIDSet(sumList(t, store, 0, 0)); !reflect.DeepEqual(got, map[string]bool{sidReal: true}) {
			t.Fatalf("sessions = %v", got)
		}
	})
	t.Run("gap_fill_bounded_concurrency", func(t *testing.T) {
		// Python's _STORE_LIST_LOAD_CONCURRENCY; Go hard-codes the same 16
		// in deriveInfosViaLoad.
		const concurrency = 16
		var inFlight, peak atomic.Int64
		gate := make(chan struct{})
		store := newSumStore()
		store.summaries = func(context.Context, string) ([]SessionSummaryEntry, error) {
			return []SessionSummaryEntry{}, nil // everything is "missing"
		}
		store.load = func(ctx context.Context, key SessionKey) ([]map[string]any, error) {
			n := inFlight.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			<-gate
			inFlight.Add(-1)
			return store.InMemorySessionStore.Load(ctx, key)
		}
		for i := 0; i < concurrency*2; i++ {
			sumAppend(t, store.InMemorySessionStore, NewUUID(), sumUser(fmt.Sprintf("p%d", i), "", nil))
		}
		done := make(chan error, 1)
		go func() {
			_, err := ListSessionsFromStore(context.Background(), store, sumDir, 0, 0)
			done <- err
		}()
		waitFor(t, "loads to saturate", 5*time.Second, func() bool { return inFlight.Load() >= concurrency })
		time.Sleep(50 * time.Millisecond) // give any excess goroutine a chance to enter Load
		peakAtSaturation := peak.Load()
		close(gate)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if peakAtSaturation <= 0 || peakAtSaturation > concurrency {
			t.Fatalf("peak at saturation = %d, want 1..%d", peakAtSaturation, concurrency)
		}
		if peak.Load() != concurrency {
			t.Fatalf("peak = %d, want %d", peak.Load(), concurrency)
		}
	})
}

// ---------- parity: incremental fold == batch lite-parse ----------

func TestSummaryParityWithLiteParse(t *testing.T) {
	t.Run("incremental_equals_batch", func(t *testing.T) {
		sid := "22222222-2222-4222-8222-222222222222"
		k := SessionKey{ProjectKey: sumProjectKey, SessionID: sid}
		entries := sumEntries(
			sumUser("<command-name>/clear</command-name>", "2024-01-01T00:00:00.000Z", map[string]any{"cwd": "/work", "gitBranch": "main"}),
			sumUser("ignored", "2024-01-01T00:00:01.000Z", map[string]any{"isMeta": true}),
			sumUser("real prompt here", "2024-01-01T00:00:02.000Z", nil),
			map[string]any{"type": "assistant", "timestamp": "2024-01-01T00:00:03.000Z", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}}},
			map[string]any{"type": "x", "timestamp": "2024-01-01T00:00:04.000Z", "aiTitle": "AI Named"},
			map[string]any{"type": "tag", "timestamp": "2024-01-01T00:00:05.000Z", "tag": "wip"},
			map[string]any{"type": "x", "timestamp": "2024-01-01T00:00:06.000Z", "customTitle": "User Named", "gitBranch": "feature"},
		)
		folded := FoldSessionSummary(nil, k, entries[:3])
		folded = FoldSessionSummary(&folded, k, entries[3:])
		incremental := summaryToSessionInfo(folded, "/work")
		batch := parseSessionInfoFromLite(sid, jsonlToLite(entriesToJSONL(entries), folded.MTime), "/work")
		if incremental == nil || batch == nil {
			t.Fatalf("incremental = %+v, batch = %+v", incremental, batch)
		}
		batch.FileSize = 0
		if !reflect.DeepEqual(*incremental, *batch) {
			t.Fatalf("incremental = %+v\nbatch       = %+v", *incremental, *batch)
		}
	})
	t.Run("parity_first_prompt_only", func(t *testing.T) {
		sid := "33333333-3333-4333-8333-333333333333"
		k := SessionKey{ProjectKey: sumProjectKey, SessionID: sid}
		entries := sumEntries(sumUser("just a prompt", "2024-02-01T00:00:00.000Z", map[string]any{"cwd": "/w"}))
		folded := FoldSessionSummary(nil, k, entries)
		incremental := summaryToSessionInfo(folded, "/w")
		batch := parseSessionInfoFromLite(sid, jsonlToLite(entriesToJSONL(entries), folded.MTime), "/w")
		if incremental == nil || batch == nil {
			t.Fatalf("incremental = %+v, batch = %+v", incremental, batch)
		}
		batch.FileSize = 0
		if !reflect.DeepEqual(*incremental, *batch) {
			t.Fatalf("incremental = %+v\nbatch       = %+v", *incremental, *batch)
		}
	})
}
