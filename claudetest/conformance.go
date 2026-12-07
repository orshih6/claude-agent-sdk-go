// Package claudetest holds test helpers for code built on the Claude Agent
// SDK. RunSessionStoreConformance checks a SessionStore adapter against the
// contracts every store must keep (a port of the official SDK's
// session_store_conformance suite).
package claudetest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"testing"

	claude "github.com/orshih6/claude-agent-sdk-go"
)

// Optional SessionStore methods, for skipOptional.
const (
	ListSessions         = "ListSessions"
	ListSessionSummaries = "ListSessionSummaries"
	Delete               = "Delete"
	ListSubkeys          = "ListSubkeys"
)

var key = claude.SessionKey{ProjectKey: "proj", SessionID: "sess"}

func e(fields map[string]any) map[string]any {
	m := map[string]any{"type": "x"}
	for k, v := range fields {
		m[k] = v
	}
	return m
}

func norm(v any) string {
	b, _ := json.Marshal(v)
	var x any
	_ = json.Unmarshal(b, &x)
	b, _ = json.Marshal(x)
	return string(b)
}

// RunSessionStoreConformance runs the 14 SessionStore contracts as
// subtests. makeStore is called once per contract, for isolation. Contracts
// of optional methods are skipped when the store does not implement them
// (or they return claude.ErrNotImplemented), or when named in skipOptional.
func RunSessionStoreConformance(t *testing.T, makeStore func() claude.SessionStore, skipOptional ...string) {
	t.Helper()
	skip := map[string]bool{}
	for _, s := range skipOptional {
		switch s {
		case ListSessions, ListSessionSummaries, Delete, ListSubkeys:
			skip[s] = true
		default:
			t.Fatalf("unknown optional method in skipOptional: %q", s)
		}
	}
	ctx := context.Background()
	probe := makeStore()
	lister, hasList := probe.(claude.SessionLister)
	_, hasSummaries := probe.(claude.SessionSummaryLister)
	_, hasDelete := probe.(claude.SessionDeleter)
	_, hasSubkeys := probe.(claude.SubkeyLister)
	if hasList {
		if _, err := lister.ListSessions(ctx, "probe"); errors.Is(err, claude.ErrNotImplemented) {
			hasList = false
		}
	}
	hasList = hasList && !skip[ListSessions]
	hasSummaries = hasSummaries && !skip[ListSessionSummaries]
	hasDelete = hasDelete && !skip[Delete]
	hasSubkeys = hasSubkeys && !skip[ListSubkeys]

	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	appendE := func(t *testing.T, s claude.SessionStore, k claude.SessionKey, entries ...map[string]any) {
		t.Helper()
		if entries == nil {
			entries = []map[string]any{}
		}
		must(t, s.Append(ctx, k, entries))
	}
	load := func(t *testing.T, s claude.SessionStore, k claude.SessionKey) []map[string]any {
		t.Helper()
		v, err := s.Load(ctx, k)
		must(t, err)
		return v
	}
	eq := func(t *testing.T, got, want any, what string) {
		t.Helper()
		if norm(got) != norm(want) {
			t.Fatalf("%s: got %s, want %s", what, norm(got), norm(want))
		}
	}
	sessions := func(t *testing.T, s claude.SessionStore, pk string) []claude.SessionStoreListEntry {
		t.Helper()
		v, err := s.(claude.SessionLister).ListSessions(ctx, pk)
		must(t, err)
		return v
	}
	subkeys := func(t *testing.T, s claude.SessionStore, k claude.SessionKey) []string {
		t.Helper()
		v, err := s.(claude.SubkeyLister).ListSubkeys(ctx, k)
		must(t, err)
		return v
	}

	t.Run("append then load returns entries in order", func(t *testing.T) {
		s := makeStore()
		appendE(t, s, key, e(map[string]any{"uuid": "b", "n": 1}), e(map[string]any{"uuid": "a", "n": 2}))
		eq(t, load(t, s, key), []any{e(map[string]any{"uuid": "b", "n": 1}), e(map[string]any{"uuid": "a", "n": 2})}, "load")
	})
	t.Run("load of an unknown key is nil", func(t *testing.T) {
		s := makeStore()
		if v := load(t, s, claude.SessionKey{ProjectKey: "proj", SessionID: "nope"}); v != nil {
			t.Fatalf("got %v, want nil", v)
		}
		appendE(t, s, key, e(map[string]any{"uuid": "x", "n": 1}))
		k := key
		k.Subpath = "nope"
		if v := load(t, s, k); v != nil {
			t.Fatalf("unknown subpath: got %v, want nil", v)
		}
	})
	t.Run("multiple appends keep call order", func(t *testing.T) {
		s := makeStore()
		appendE(t, s, key, e(map[string]any{"uuid": "z", "n": 1}))
		appendE(t, s, key, e(map[string]any{"uuid": "a", "n": 2}), e(map[string]any{"uuid": "m", "n": 3}))
		appendE(t, s, key, e(map[string]any{"uuid": "b", "n": 4}))
		eq(t, load(t, s, key), []any{e(map[string]any{"uuid": "z", "n": 1}), e(map[string]any{"uuid": "a", "n": 2}), e(map[string]any{"uuid": "m", "n": 3}), e(map[string]any{"uuid": "b", "n": 4})}, "load")
	})
	t.Run("empty append is a no-op", func(t *testing.T) {
		s := makeStore()
		appendE(t, s, key, e(map[string]any{"uuid": "a", "n": 1}))
		appendE(t, s, key)
		eq(t, load(t, s, key), []any{e(map[string]any{"uuid": "a", "n": 1})}, "load")
	})
	t.Run("subpath keys are separate from the main transcript", func(t *testing.T) {
		s := makeStore()
		sub := key
		sub.Subpath = "subagents/agent-1"
		appendE(t, s, key, e(map[string]any{"uuid": "m", "n": 1}))
		appendE(t, s, sub, e(map[string]any{"uuid": "s", "n": 1}))
		eq(t, load(t, s, key), []any{e(map[string]any{"uuid": "m", "n": 1})}, "main")
		eq(t, load(t, s, sub), []any{e(map[string]any{"uuid": "s", "n": 1})}, "sub")
	})
	t.Run("project keys isolate sessions", func(t *testing.T) {
		s := makeStore()
		a := claude.SessionKey{ProjectKey: "A", SessionID: "s1"}
		b := claude.SessionKey{ProjectKey: "B", SessionID: "s1"}
		appendE(t, s, a, e(map[string]any{"from": "A"}))
		appendE(t, s, b, e(map[string]any{"from": "B"}))
		eq(t, load(t, s, a), []any{e(map[string]any{"from": "A"})}, "A")
		eq(t, load(t, s, b), []any{e(map[string]any{"from": "B"})}, "B")
		if hasList {
			if len(sessions(t, s, "A")) != 1 || len(sessions(t, s, "B")) != 1 {
				t.Fatal("ListSessions must be scoped to a project key")
			}
		}
	})
	t.Run("ListSessions", func(t *testing.T) {
		if !hasList {
			t.Skip("store does not implement ListSessions")
		}
		s := makeStore()
		appendE(t, s, claude.SessionKey{ProjectKey: "proj", SessionID: "a"}, e(map[string]any{"n": 1}))
		appendE(t, s, claude.SessionKey{ProjectKey: "proj", SessionID: "b"}, e(map[string]any{"n": 1}))
		appendE(t, s, claude.SessionKey{ProjectKey: "other", SessionID: "c"}, e(map[string]any{"n": 1}))
		list := sessions(t, s, "proj")
		var ids []string
		for _, x := range list {
			ids = append(ids, x.SessionID)
			if x.MTime <= 1e12 {
				t.Fatalf("mtime must be epoch milliseconds, got %d", x.MTime)
			}
		}
		sort.Strings(ids)
		eq(t, ids, []string{"a", "b"}, "ids")
		if len(sessions(t, s, "never-appended-project")) != 0 {
			t.Fatal("unknown project must list nothing")
		}
	})
	t.Run("ListSessions excludes subagent transcripts", func(t *testing.T) {
		if !hasList {
			t.Skip("store does not implement ListSessions")
		}
		s := makeStore()
		appendE(t, s, claude.SessionKey{ProjectKey: "proj", SessionID: "main"}, e(map[string]any{"n": 1}))
		appendE(t, s, claude.SessionKey{ProjectKey: "proj", SessionID: "main", Subpath: "subagents/agent-1"}, e(map[string]any{"n": 1}))
		list := sessions(t, s, "proj")
		if len(list) != 1 || list[0].SessionID != "main" {
			t.Fatalf("got %+v", list)
		}
	})
	t.Run("ListSessionSummaries", func(t *testing.T) {
		if !hasSummaries {
			t.Skip("store does not implement ListSessionSummaries")
		}
		s := makeStore()
		sl := s.(claude.SessionSummaryLister)
		k := claude.SessionKey{ProjectKey: "proj", SessionID: "summ-sess"}
		appendE(t, s, k, e(map[string]any{"timestamp": "2024-01-01T00:00:00.000Z", "customTitle": "first"}), e(map[string]any{"timestamp": "2024-01-01T00:00:01.000Z"}))
		appendE(t, s, k, e(map[string]any{"timestamp": "2024-01-01T00:00:02.000Z", "customTitle": "second"}))
		appendE(t, s, claude.SessionKey{ProjectKey: "other", SessionID: "elsewhere"}, e(map[string]any{"timestamp": "2024-01-01T00:00:00.000Z"}))
		sums, err := sl.ListSessionSummaries(ctx, "proj")
		must(t, err)
		if len(sums) != 1 || sums[0].SessionID != "summ-sess" {
			t.Fatalf("summaries = %+v", sums)
		}
		summ := sums[0]
		if summ.MTime <= 1e12 {
			t.Fatalf("summary mtime must be epoch ms, got %d", summ.MTime)
		}
		if hasList {
			for _, x := range sessions(t, s, "proj") {
				if x.SessionID == "summ-sess" && summ.MTime < x.MTime {
					t.Fatal("summary mtime must not be older than the session's ListSessions mtime")
				}
			}
		}
		if summ.Data == nil {
			t.Fatal("summary data must be an object")
		}
		re := claude.FoldSessionSummary(&summ, k, []map[string]any{e(map[string]any{"timestamp": "2024-01-01T00:00:03.000Z"})})
		if re.SessionID != "summ-sess" || re.MTime != summ.MTime {
			t.Fatal("a stored summary must fold again")
		}
		sub := k
		sub.Subpath = "subagents/agent-1"
		appendE(t, s, sub, e(map[string]any{"timestamp": "2024-01-01T00:00:09.000Z", "customTitle": "subagent"}))
		after, err := sl.ListSessionSummaries(ctx, "proj")
		must(t, err)
		for _, a := range after {
			if a.SessionID == "summ-sess" && !reflect.DeepEqual(norm(a.Data), norm(summ.Data)) {
				t.Fatal("subagent appends must not change the main session's summary")
			}
		}
		if v, _ := sl.ListSessionSummaries(ctx, "never-appended-project"); len(v) != 0 {
			t.Fatal("unknown project must have no summaries")
		}
		if hasDelete {
			must(t, s.(claude.SessionDeleter).Delete(ctx, k))
			if v, _ := sl.ListSessionSummaries(ctx, "proj"); len(v) != 0 {
				t.Fatal("deleting a session must drop its summary")
			}
		}
	})
	t.Run("Delete", func(t *testing.T) {
		if !hasDelete {
			t.Skip("store does not implement Delete")
		}
		s := makeStore()
		d := s.(claude.SessionDeleter)
		must(t, d.Delete(ctx, claude.SessionKey{ProjectKey: "proj", SessionID: "never-written"}))
		appendE(t, s, key, e(map[string]any{"n": 1}))
		must(t, d.Delete(ctx, key))
		if load(t, s, key) != nil {
			t.Fatal("deleted key must load as nil")
		}
	})
	t.Run("Delete of a main transcript cascades to its subkeys only", func(t *testing.T) {
		if !hasDelete {
			t.Skip("store does not implement Delete")
		}
		s := makeStore()
		sub1, sub2 := key, key
		sub1.Subpath, sub2.Subpath = "subagents/agent-1", "subagents/agent-2"
		other := claude.SessionKey{ProjectKey: "proj", SessionID: "sess2"}
		otherProj := claude.SessionKey{ProjectKey: "other-proj", SessionID: key.SessionID}
		for _, k := range []claude.SessionKey{key, sub1, sub2, other, otherProj} {
			appendE(t, s, k, e(map[string]any{"n": 1}))
		}
		must(t, s.(claude.SessionDeleter).Delete(ctx, key))
		for _, k := range []claude.SessionKey{key, sub1, sub2} {
			if load(t, s, k) != nil {
				t.Fatalf("%+v survived the cascade", k)
			}
		}
		for _, k := range []claude.SessionKey{other, otherProj} {
			if len(load(t, s, k)) != 1 {
				t.Fatalf("%+v must survive", k)
			}
		}
		if hasSubkeys && len(subkeys(t, s, key)) != 0 {
			t.Fatal("no subkeys may remain")
		}
		if hasList {
			for _, x := range sessions(t, s, key.ProjectKey) {
				if x.SessionID == key.SessionID {
					t.Fatal("deleted session still listed")
				}
			}
		}
	})
	t.Run("Delete with a subpath removes only that subkey", func(t *testing.T) {
		if !hasDelete {
			t.Skip("store does not implement Delete")
		}
		s := makeStore()
		sub1, sub2 := key, key
		sub1.Subpath, sub2.Subpath = "subagents/agent-1", "subagents/agent-2"
		for _, k := range []claude.SessionKey{key, sub1, sub2} {
			appendE(t, s, k, e(map[string]any{"n": 1}))
		}
		must(t, s.(claude.SessionDeleter).Delete(ctx, sub1))
		if load(t, s, sub1) != nil || len(load(t, s, sub2)) != 1 || len(load(t, s, key)) != 1 {
			t.Fatal("a targeted delete must remove only that subkey")
		}
		if hasSubkeys {
			eq(t, subkeys(t, s, key), []string{"subagents/agent-2"}, "subkeys")
		}
	})
	t.Run("ListSubkeys", func(t *testing.T) {
		if !hasSubkeys {
			t.Skip("store does not implement ListSubkeys")
		}
		s := makeStore()
		appendE(t, s, key, e(map[string]any{"n": 1}))
		for _, sp := range []string{"subagents/agent-1", "subagents/agent-2"} {
			k := key
			k.Subpath = sp
			appendE(t, s, k, e(map[string]any{"n": 1}))
		}
		appendE(t, s, claude.SessionKey{ProjectKey: key.ProjectKey, SessionID: "other-sess", Subpath: "subagents/agent-x"}, e(map[string]any{"n": 1}))
		got := subkeys(t, s, key)
		sort.Strings(got)
		eq(t, got, []string{"subagents/agent-1", "subagents/agent-2"}, "subkeys")
	})
	t.Run("ListSubkeys of a session without subkeys is empty", func(t *testing.T) {
		if !hasSubkeys {
			t.Skip("store does not implement ListSubkeys")
		}
		s := makeStore()
		appendE(t, s, key, e(map[string]any{"n": 1}))
		if len(subkeys(t, s, key)) != 0 || len(subkeys(t, s, claude.SessionKey{ProjectKey: "proj", SessionID: "never-appended"})) != 0 {
			t.Fatal("want no subkeys")
		}
	})
}
