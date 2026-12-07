package claude

// Port of claude-agent-sdk-python tests/test_session_helpers_store.py.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

const stDir = "/workspace/project"

func stProjectKey() string { return ProjectKeyForDirectory(stDir) }

func stUser(text, id, parent, sid string) map[string]any {
	e := map[string]any{
		"type": "user", "uuid": id, "parentUuid": nil, "sessionId": sid,
		"timestamp": "2024-01-01T00:00:00.000Z",
		"message":   map[string]any{"role": "user", "content": text},
	}
	if parent != "" {
		e["parentUuid"] = parent
	}
	return e
}

func stAssistant(text, id, parent, sid string) map[string]any {
	return map[string]any{
		"type": "assistant", "uuid": id, "parentUuid": parent, "sessionId": sid,
		"timestamp": "2024-01-01T00:00:01.000Z",
		"message":   map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": text}}},
	}
}

func stKey(sid string) SessionKey { return SessionKey{ProjectKey: stProjectKey(), SessionID: sid} }

func stSubKey(sid, subpath string) SessionKey {
	return SessionKey{ProjectKey: stProjectKey(), SessionID: sid, Subpath: subpath}
}

// stSeedChain is _seed_chain: n user/assistant pairs, UUIDs returned in order.
func stSeedChain(t *testing.T, store SessionStore, sid string, n int) []string {
	t.Helper()
	var uuids []string
	var entries []map[string]any
	parent := ""
	for i := 0; i < n; i++ {
		u, a := NewUUID(), NewUUID()
		entries = append(entries, stUser(fmt.Sprintf("prompt %d", i), u, parent, sid), stAssistant(fmt.Sprintf("reply %d", i), a, u, sid))
		uuids = append(uuids, u, a)
		parent = a
	}
	if err := store.Append(context.Background(), stKey(sid), entries); err != nil {
		t.Fatal(err)
	}
	return uuids
}

func stEnv(t *testing.T) context.Context {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	return context.Background()
}

// stMinimalStore is _MinimalStore: only the required Append/Load.
type stMinimalStore struct {
	mu   sync.Mutex
	data map[string][]map[string]any
}

func newStMinimalStore() *stMinimalStore { return &stMinimalStore{data: map[string][]map[string]any{}} }

func stMinKey(k SessionKey) string { return k.ProjectKey + "/" + k.SessionID + "/" + k.Subpath }

func (s *stMinimalStore) Append(_ context.Context, key SessionKey, entries []map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[stMinKey(key)] = append(s.data[stMinKey(key)], entries...)
	return nil
}

func (s *stMinimalStore) Load(_ context.Context, key SessionKey) ([]map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data[stMinKey(key)], nil
}

// stSlowPathStore suppresses ListSessionSummaries (Python: raise
// NotImplementedError).
type stSlowPathStore struct{ *InMemorySessionStore }

func (stSlowPathStore) ListSessionSummaries(context.Context, string) ([]SessionSummaryEntry, error) {
	return nil, ErrNotImplemented
}

// ---------------------------------------------------------------------------
// ListSessionsFromStore
// ---------------------------------------------------------------------------

func TestStoreHelpers_ListSessions_SeededSortedByMtime(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	a, b := NewUUID(), NewUUID()
	stSeedChain(t, store, a, 2)
	stSeedChain(t, store, b, 2)

	sessions, err := ListSessionsFromStore(ctx, store, stDir, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, s := range sessions {
		ids[s.SessionID] = true
		if s.Summary != "prompt 0" || s.FirstPrompt != "prompt 0" {
			t.Errorf("got %+v", s)
		}
	}
	if !reflect.DeepEqual(ids, map[string]bool{a: true, b: true}) {
		t.Fatalf("ids %v", ids)
	}
	for i := 1; i < len(sessions); i++ {
		if sessions[i].LastModified > sessions[i-1].LastModified {
			t.Fatal("not sorted by mtime desc")
		}
	}
}

func TestStoreHelpers_ListSessions_LimitAndOffset(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	for i := 0; i < 3; i++ {
		stSeedChain(t, store, NewUUID(), 2)
	}
	page, err := ListSessionsFromStore(ctx, store, stDir, 2, 1)
	if err != nil || len(page) != 2 {
		t.Fatalf("got %d, %v", len(page), err)
	}
}

func TestStoreHelpers_ListSessions_RaisesWhenStoreLacksListSessions(t *testing.T) {
	ctx := stEnv(t)
	_, err := ListSessionsFromStore(ctx, newStMinimalStore(), stDir, 0, 0)
	if err == nil || !strings.Contains(err.Error(), "ListSessions") {
		t.Fatalf("err = %v", err)
	}
}

func TestStoreHelpers_ListSessions_DropsSidechainSessions(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	normal, side := NewUUID(), NewUUID()
	_ = store.Append(ctx, stKey(normal), []map[string]any{stUser("hello world", NewUUID(), "", normal)})
	se := stUser("internal", NewUUID(), "", side)
	se["isSidechain"] = true
	_ = store.Append(ctx, stKey(side), []map[string]any{se})

	sessions, err := ListSessionsFromStore(ctx, store, stDir, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, s := range sessions {
		ids[s.SessionID] = true
		if s.Summary == "" {
			t.Errorf("empty summary row %+v", s)
		}
	}
	if !ids[normal] || ids[side] {
		t.Fatalf("ids %v", ids)
	}
}

func TestStoreHelpers_ListSessions_LimitOffsetAppliedAfterSidechainFilter(t *testing.T) {
	ctx := stEnv(t)
	store := stSlowPathStore{NewInMemorySessionStore()}
	valid := map[string]bool{}
	for i := 0; i < 5; i++ {
		sid := NewUUID()
		stSeedChain(t, store, sid, 1)
		valid[sid] = true
	}
	for i := 0; i < 3; i++ {
		sc := NewUUID()
		e := stUser("sidechain", NewUUID(), "", sc)
		e["isSidechain"] = true
		_ = store.Append(ctx, stKey(sc), []map[string]any{e})
	}

	page, err := ListSessionsFromStore(ctx, store, stDir, 5, 0)
	if err != nil || len(page) != 5 {
		t.Fatalf("page: %d, %v", len(page), err)
	}
	got := map[string]bool{}
	for _, s := range page {
		got[s.SessionID] = true
	}
	if !reflect.DeepEqual(got, valid) {
		t.Fatalf("page ids %v", got)
	}

	page2, err := ListSessionsFromStore(ctx, store, stDir, 5, 2)
	if err != nil || len(page2) != 3 {
		t.Fatalf("page2: %d, %v", len(page2), err)
	}
	for _, s := range page2 {
		if !valid[s.SessionID] {
			t.Fatalf("unexpected %s", s.SessionID)
		}
	}
}

// stRefStore returns its internal slice from ListSessions.
type stRefStore struct{ internal []SessionStoreListEntry }

func (*stRefStore) Append(context.Context, SessionKey, []map[string]any) error { return nil }
func (*stRefStore) Load(context.Context, SessionKey) ([]map[string]any, error) { return nil, nil }
func (s *stRefStore) ListSessions(context.Context, string) ([]SessionStoreListEntry, error) {
	return s.internal, nil
}

func TestStoreHelpers_ListSessions_DoesNotMutateAdapterReturnedList(t *testing.T) {
	ctx := stEnv(t)
	store := &stRefStore{internal: []SessionStoreListEntry{{SessionID: "a", MTime: 1}, {SessionID: "b", MTime: 2}}}
	if _, err := ListSessionsFromStore(ctx, store, stDir, 0, 0); err != nil {
		t.Fatal(err)
	}
	if store.internal[0].SessionID != "a" || store.internal[1].SessionID != "b" {
		t.Fatalf("mutated: %+v", store.internal)
	}
}

type stFlakeyStore struct {
	*InMemorySessionStore
	bad string
}

func (stFlakeyStore) ListSessionSummaries(context.Context, string) ([]SessionSummaryEntry, error) {
	return nil, ErrNotImplemented
}

func (s stFlakeyStore) Load(ctx context.Context, key SessionKey) ([]map[string]any, error) {
	if key.SessionID == s.bad {
		return nil, errors.New("backend down")
	}
	return s.InMemorySessionStore.Load(ctx, key)
}

func TestStoreHelpers_ListSessions_AdapterLoadErrorDegradesRow(t *testing.T) {
	ctx := stEnv(t)
	good, bad := NewUUID(), NewUUID()
	store := stFlakeyStore{NewInMemorySessionStore(), bad}
	stSeedChain(t, store, good, 2)
	stSeedChain(t, store, bad, 2)

	sessions, err := ListSessionsFromStore(ctx, store, stDir, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]SessionInfo{}
	for _, s := range sessions {
		byID[s.SessionID] = s
	}
	if byID[good].Summary != "prompt 0" {
		t.Errorf("good: %+v", byID[good])
	}
	if b, ok := byID[bad]; !ok || b.Summary != "" {
		t.Errorf("bad: %+v (present %v)", b, ok)
	}
}

// stStoreListLoadConcurrency mirrors the semaphore size in
// deriveInfosViaLoad (store.go), Python's _STORE_LIST_LOAD_CONCURRENCY.
const stStoreListLoadConcurrency = 16

type stSlowStore struct {
	*InMemorySessionStore
	mu       sync.Mutex
	inFlight int
	peak     int
	gate     chan struct{}
}

func (*stSlowStore) ListSessionSummaries(context.Context, string) ([]SessionSummaryEntry, error) {
	return nil, ErrNotImplemented
}

func (s *stSlowStore) Load(ctx context.Context, key SessionKey) ([]map[string]any, error) {
	s.mu.Lock()
	s.inFlight++
	s.peak = max(s.peak, s.inFlight)
	s.mu.Unlock()
	<-s.gate
	s.mu.Lock()
	s.inFlight--
	s.mu.Unlock()
	return s.InMemorySessionStore.Load(ctx, key)
}

func (s *stSlowStore) peakNow() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peak
}

func TestStoreHelpers_ListSessions_LoadConcurrencyIsBounded(t *testing.T) {
	ctx := stEnv(t)
	store := &stSlowStore{InMemorySessionStore: NewInMemorySessionStore(), gate: make(chan struct{})}
	n := stStoreListLoadConcurrency * 3
	for i := 0; i < n; i++ {
		_ = store.InMemorySessionStore.Append(ctx, stKey(NewUUID()), []map[string]any{{"type": "user", "uuid": fmt.Sprintf("u%d", i)}})
	}

	type res struct {
		s   []SessionInfo
		err error
	}
	done := make(chan res, 1)
	go func() {
		s, err := ListSessionsFromStore(ctx, store, stDir, 0, 0)
		done <- res{s, err}
	}()
	// Let the loader saturate the semaphore.
	deadline := time.Now().Add(5 * time.Second)
	for store.peakNow() < stStoreListLoadConcurrency && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	peakAtSaturation := store.peakNow()
	close(store.gate)
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	if peakAtSaturation <= 0 || peakAtSaturation > stStoreListLoadConcurrency {
		t.Fatalf("peak at saturation %d", peakAtSaturation)
	}
	if p := store.peakNow(); p != stStoreListLoadConcurrency {
		t.Fatalf("peak %d", p)
	}
	if len(r.s) > n {
		t.Fatalf("len %d", len(r.s))
	}
}

// ---------------------------------------------------------------------------
// GetSessionInfoFromStore
// ---------------------------------------------------------------------------

func TestStoreHelpers_GetSessionInfo_ReturnsInfoForSeededSession(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 2)
	info, err := GetSessionInfoFromStore(ctx, store, sid, stDir)
	if err != nil || info == nil || info.SessionID != sid || info.Summary != "prompt 0" || info.CreatedAt == 0 {
		t.Fatalf("got %+v, %v", info, err)
	}
}

func TestStoreHelpers_GetSessionInfo_ReturnsNoneForUnknown(t *testing.T) {
	ctx := stEnv(t)
	info, err := GetSessionInfoFromStore(ctx, NewInMemorySessionStore(), NewUUID(), stDir)
	if err != nil || info != nil {
		t.Fatalf("got %+v, %v", info, err)
	}
}

func TestStoreHelpers_GetSessionInfo_ReflectsCustomTitle(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 2)
	if err := RenameSessionViaStore(ctx, store, sid, "My Title", stDir); err != nil {
		t.Fatal(err)
	}
	info, err := GetSessionInfoFromStore(ctx, store, sid, stDir)
	if err != nil || info == nil || info.CustomTitle != "My Title" || info.Summary != "My Title" {
		t.Fatalf("got %+v, %v", info, err)
	}
}

func TestStoreHelpers_GetSessionInfo_CwdFallsBackToDirectory(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 2)
	canonical := canonicalizePath(stDir)

	info, err := GetSessionInfoFromStore(ctx, store, sid, stDir)
	if err != nil || info == nil || info.Cwd != canonical {
		t.Fatalf("got %+v, %v", info, err)
	}
	listed, err := ListSessionsFromStore(ctx, store, stDir, 0, 0)
	if err != nil || len(listed) == 0 || listed[0].Cwd != canonical {
		t.Fatalf("listed %+v, %v", listed, err)
	}
}

// ---------------------------------------------------------------------------
// GetSessionMessagesFromStore
// ---------------------------------------------------------------------------

func stUUIDs(msgs []SessionMessage) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.UUID
	}
	return out
}

func TestStoreHelpers_GetSessionMessages_ReturnsChainInOrder(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	uuids := stSeedChain(t, store, sid, 2)
	msgs, err := GetSessionMessagesFromStore(ctx, store, sid, stDir, 0, 0)
	if err != nil || !reflect.DeepEqual(stUUIDs(msgs), uuids) {
		t.Fatalf("got %v, %v", stUUIDs(msgs), err)
	}
	if msgs[0].Type != "user" || msgs[1].Type != "assistant" {
		t.Fatalf("types %s %s", msgs[0].Type, msgs[1].Type)
	}
}

func TestStoreHelpers_GetSessionMessages_IgnoresMetadataEntries(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 1)
	if err := RenameSessionViaStore(ctx, store, sid, "Title", stDir); err != nil {
		t.Fatal(err)
	}
	tag := "exp"
	if err := TagSessionViaStore(ctx, store, sid, &tag, stDir); err != nil {
		t.Fatal(err)
	}
	msgs, err := GetSessionMessagesFromStore(ctx, store, sid, stDir, 0, 0)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("got %d, %v", len(msgs), err)
	}
}

func TestStoreHelpers_GetSessionMessages_LimitOffset(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 3)
	msgs, err := GetSessionMessagesFromStore(ctx, store, sid, stDir, 2, 2)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("got %d, %v", len(msgs), err)
	}
}

func TestStoreHelpers_GetSessionMessages_UnknownSessionEmpty(t *testing.T) {
	ctx := stEnv(t)
	msgs, err := GetSessionMessagesFromStore(ctx, NewInMemorySessionStore(), NewUUID(), stDir, 0, 0)
	if err != nil || msgs == nil || len(msgs) != 0 {
		t.Fatalf("got %#v, %v", msgs, err)
	}
}

func TestStoreHelpers_GetSessionMessages_ParallelToolCallsKeepEveryCallAndResult(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	entries := []map[string]any{stUser("read them", "prompt", "", sid)}
	for i := 0; i < 3; i++ {
		call := stAssistant("", fmt.Sprintf("call-%d", i), entries[len(entries)-1]["uuid"].(string), sid)
		call["message"] = map[string]any{"id": "msg_parallel", "role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_%d", i), "name": "Read", "input": map[string]any{}},
		}}
		entries = append(entries, call)
	}
	for i := 0; i < 3; i++ {
		r := stUser("", fmt.Sprintf("result-%d", i), fmt.Sprintf("call-%d", i), sid)
		r["message"].(map[string]any)["content"] = []any{map[string]any{"type": "tool_result", "tool_use_id": fmt.Sprintf("toolu_%d", i), "content": "ok"}}
		entries = append(entries, r)
	}
	entries = append(entries, stAssistant("done", "answer", "result-0", sid))
	if err := store.Append(ctx, stKey(sid), entries); err != nil {
		t.Fatal(err)
	}
	msgs, err := GetSessionMessagesFromStore(ctx, store, sid, stDir, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"prompt", "call-0", "call-1", "call-2", "result-1", "result-2", "result-0", "answer"}
	if got := stUUIDs(msgs); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// ---------------------------------------------------------------------------
// Subagent helpers
// ---------------------------------------------------------------------------

func TestStoreHelpers_Subagents_ListAndGetSubagentMessages(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 2)
	u, a := NewUUID(), NewUUID()
	_ = store.Append(ctx, stSubKey(sid, "subagents/agent-abc123"), []map[string]any{stUser("sub prompt", u, "", sid), stAssistant("sub reply", a, u, sid)})

	ids, err := ListSubagentsFromStore(ctx, store, sid, stDir)
	if err != nil || !reflect.DeepEqual(ids, []string{"abc123"}) {
		t.Fatalf("ids %v, %v", ids, err)
	}
	msgs, err := GetSubagentMessagesFromStore(ctx, store, sid, "abc123", stDir, 0, 0)
	if err != nil || len(msgs) != 2 || msgs[0].Type != "user" || msgs[1].Type != "assistant" {
		t.Fatalf("msgs %+v, %v", msgs, err)
	}
}

func TestStoreHelpers_Subagents_NestedWorkflowSubpath(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 2)
	_ = store.Append(ctx, stSubKey(sid, "subagents/workflows/run-1/agent-nested"), []map[string]any{stUser("hi", NewUUID(), "", sid)})

	ids, err := ListSubagentsFromStore(ctx, store, sid, stDir)
	if err != nil || !reflect.DeepEqual(ids, []string{"nested"}) {
		t.Fatalf("ids %v, %v", ids, err)
	}
	msgs, err := GetSubagentMessagesFromStore(ctx, store, sid, "nested", stDir, 0, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("msgs %d, %v", len(msgs), err)
	}
}

func TestStoreHelpers_Subagents_FiltersAgentMetadataEntries(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	_ = store.Append(ctx, stSubKey(sid, "subagents/agent-x"), []map[string]any{
		{"type": "agent_metadata", "name": "x"},
		stUser("hi", NewUUID(), "", sid),
	})
	msgs, err := GetSubagentMessagesFromStore(ctx, store, sid, "x", stDir, 0, 0)
	if err != nil || len(msgs) != 1 || msgs[0].ParentToolUseID != "" || msgs[0].ParentAgentID != "" {
		t.Fatalf("msgs %+v, %v", msgs, err)
	}
}

func TestStoreHelpers_Subagents_ParentIDsFromAgentMetadataEntry(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	u, a := NewUUID(), NewUUID()
	_ = store.Append(ctx, stSubKey(sid, "subagents/agent-x"), []map[string]any{
		{"type": "agent_metadata", "agentType": "gp", "toolUseId": "toolu_old"},
		stUser("hi", u, "", sid),
		stAssistant("hello", a, u, sid),
		{"type": "agent_metadata", "agentType": "gp", "toolUseId": "toolu_new", "parentAgentId": "a-parent"},
	})
	msgs, err := GetSubagentMessagesFromStore(ctx, store, sid, "x", stDir, 0, 0)
	if err != nil || !reflect.DeepEqual(stUUIDs(msgs), []string{u, a}) {
		t.Fatalf("msgs %v, %v", stUUIDs(msgs), err)
	}
	for _, m := range msgs {
		if m.ParentToolUseID != "toolu_new" || m.ParentAgentID != "a-parent" {
			t.Fatalf("got %+v", m)
		}
	}
}

func TestStoreHelpers_Subagents_ParentIDsIgnoreNonStringMetadata(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	_ = store.Append(ctx, stSubKey(sid, "subagents/agent-x"), []map[string]any{
		{"type": "agent_metadata", "toolUseId": 7, "parentAgentId": nil},
		stUser("hi", NewUUID(), "", sid),
	})
	msgs, err := GetSubagentMessagesFromStore(ctx, store, sid, "x", stDir, 0, 0)
	if err != nil || len(msgs) != 1 || msgs[0].ParentToolUseID != "" || msgs[0].ParentAgentID != "" {
		t.Fatalf("msgs %+v, %v", msgs, err)
	}
}

func TestStoreHelpers_Subagents_SessionMessagesParentIDsAreNone(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 1)
	msgs, err := GetSessionMessagesFromStore(ctx, store, sid, stDir, 0, 0)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("msgs %d, %v", len(msgs), err)
	}
	for _, m := range msgs {
		if m.ParentToolUseID != "" || m.ParentAgentID != "" {
			t.Fatalf("got %+v", m)
		}
	}
}

func TestStoreHelpers_Subagents_ListDedupesAgentIDAcrossSubpaths(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	u := NewUUID()
	for _, sp := range []string{"subagents/agent-abc", "subagents/workflows/run-1/agent-abc"} {
		_ = store.Append(ctx, stSubKey(sid, sp), []map[string]any{stUser("x", u, "", sid)})
	}
	ids, err := ListSubagentsFromStore(ctx, store, sid, stDir)
	if err != nil || !reflect.DeepEqual(ids, []string{"abc"}) {
		t.Fatalf("ids %v, %v", ids, err)
	}
}

func TestStoreHelpers_Subagents_NonUUIDSessionID(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	ids, err := ListSubagentsFromStore(ctx, store, "not-a-uuid", stDir)
	if err != nil || ids == nil || len(ids) != 0 {
		t.Fatalf("ids %#v, %v", ids, err)
	}
	msgs, err := GetSubagentMessagesFromStore(ctx, store, "not-a-uuid", "x", stDir, 0, 0)
	if err != nil || msgs == nil || len(msgs) != 0 {
		t.Fatalf("msgs %#v, %v", msgs, err)
	}
}

func TestStoreHelpers_Subagents_ListRaisesWhenStoreLacksListSubkeys(t *testing.T) {
	ctx := stEnv(t)
	_, err := ListSubagentsFromStore(ctx, newStMinimalStore(), NewUUID(), stDir)
	if err == nil || !strings.Contains(err.Error(), "does not implement ListSubkeys") {
		t.Fatalf("err = %v", err)
	}
}

func TestStoreHelpers_Subagents_GetDirectPathWithoutListSubkeys(t *testing.T) {
	ctx := stEnv(t)
	store := newStMinimalStore()
	sid := NewUUID()
	_ = store.Append(ctx, stSubKey(sid, "subagents/agent-direct"), []map[string]any{stUser("hi", NewUUID(), "", sid)})
	msgs, err := GetSubagentMessagesFromStore(ctx, store, sid, "direct", stDir, 0, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("msgs %d, %v", len(msgs), err)
	}
}

// ---------------------------------------------------------------------------
// RenameSessionViaStore
// ---------------------------------------------------------------------------

func stLast(store *InMemorySessionStore, sid string) map[string]any {
	e := store.Entries(stKey(sid))
	return e[len(e)-1]
}

func TestStoreHelpers_Rename_AppendsCustomTitleEntry(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 2)
	if err := RenameSessionViaStore(ctx, store, sid, "  New Title  ", stDir); err != nil {
		t.Fatal(err)
	}
	last := stLast(store, sid)
	_, uok := last["uuid"].(string)
	_, tok := last["timestamp"].(string)
	if last["type"] != "custom-title" || last["customTitle"] != "New Title" || last["sessionId"] != sid || !uok || !tok {
		t.Fatalf("got %v", last)
	}
}

func TestStoreHelpers_Rename_InvalidInputsRaise(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	if err := RenameSessionViaStore(ctx, store, "not-a-uuid", "t", ""); err == nil {
		t.Error("non-UUID accepted")
	}
	if err := RenameSessionViaStore(ctx, store, NewUUID(), "  ", ""); err == nil {
		t.Error("blank title accepted")
	}
}

// ---------------------------------------------------------------------------
// TagSessionViaStore
// ---------------------------------------------------------------------------

func TestStoreHelpers_Tag_AppendsTagEntry(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 2)
	tag := "experiment"
	if err := TagSessionViaStore(ctx, store, sid, &tag, stDir); err != nil {
		t.Fatal(err)
	}
	last := stLast(store, sid)
	if last["type"] != "tag" || last["tag"] != "experiment" || last["sessionId"] != sid {
		t.Fatalf("got %v", last)
	}
}

func TestStoreHelpers_Tag_NoneClearsTag(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 2)
	if err := TagSessionViaStore(ctx, store, sid, nil, stDir); err != nil {
		t.Fatal(err)
	}
	last := stLast(store, sid)
	if last["type"] != "tag" || last["tag"] != "" {
		t.Fatalf("got %v", last)
	}
}

func TestStoreHelpers_Tag_ReflectedInSessionInfo(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 2)
	tag := "exp"
	if err := TagSessionViaStore(ctx, store, sid, &tag, stDir); err != nil {
		t.Fatal(err)
	}
	info, err := GetSessionInfoFromStore(ctx, store, sid, stDir)
	if err != nil || info == nil || info.Tag != "exp" {
		t.Fatalf("got %+v, %v", info, err)
	}
}

// stReorderingStore rebuilds every loaded entry with its keys inserted in
// sorted order (Python: dict(sorted(e.items())), as Postgres JSONB does). Go
// maps have no key order, so this only checks the tag survives a re-built
// entry.
type stReorderingStore struct{ *InMemorySessionStore }

func (s stReorderingStore) Load(ctx context.Context, key SessionKey) ([]map[string]any, error) {
	entries, err := s.InMemorySessionStore.Load(ctx, key)
	if err != nil || entries == nil {
		return entries, err
	}
	out := make([]map[string]any, len(entries))
	for i, e := range entries {
		keys := make([]string, 0, len(e))
		for k := range e {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		m := make(map[string]any, len(e))
		for _, k := range keys {
			m[k] = e[k]
		}
		out[i] = m
	}
	return out, nil
}

func TestStoreHelpers_Tag_SurvivesAdapterKeyReordering(t *testing.T) {
	ctx := stEnv(t)
	store := stReorderingStore{NewInMemorySessionStore()}
	sid := NewUUID()
	stSeedChain(t, store, sid, 2)
	tag := "exp"
	if err := TagSessionViaStore(ctx, store, sid, &tag, stDir); err != nil {
		t.Fatal(err)
	}
	info, err := GetSessionInfoFromStore(ctx, store, sid, stDir)
	if err != nil || info == nil || info.Tag != "exp" {
		t.Fatalf("got %+v, %v", info, err)
	}
}

// ---------------------------------------------------------------------------
// DeleteSessionViaStore
// ---------------------------------------------------------------------------

func TestStoreHelpers_Delete_RemovesSession(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 2)
	if store.Size() != 1 {
		t.Fatalf("size %d", store.Size())
	}
	if err := DeleteSessionViaStore(ctx, store, sid, stDir); err != nil {
		t.Fatal(err)
	}
	if store.Size() != 0 {
		t.Fatalf("size %d", store.Size())
	}
	if e, err := store.Load(ctx, stKey(sid)); err != nil || e != nil {
		t.Fatalf("load %v, %v", e, err)
	}
}

func TestStoreHelpers_Delete_NoopWhenStoreLacksDelete(t *testing.T) {
	ctx := stEnv(t)
	if err := DeleteSessionViaStore(ctx, newStMinimalStore(), NewUUID(), stDir); err != nil {
		t.Fatal(err)
	}
}

type stSpyStore struct {
	*InMemorySessionStore
	appended *bool
}

func (s stSpyStore) Append(ctx context.Context, key SessionKey, entries []map[string]any) error {
	*s.appended = true
	return s.InMemorySessionStore.Append(ctx, key, entries)
}

func TestStoreHelpers_Delete_RejectsNonUUIDSessionID(t *testing.T) {
	ctx := stEnv(t)
	appended := false
	store := stSpyStore{NewInMemorySessionStore(), &appended}
	if err := DeleteSessionViaStore(ctx, store, "not-a-uuid", stDir); err == nil || !strings.Contains(err.Error(), "not-a-uuid") {
		t.Errorf("delete err = %v", err)
	}
	tag := "tag"
	if err := TagSessionViaStore(ctx, store, "not-a-uuid", &tag, stDir); err == nil || !strings.Contains(err.Error(), "not-a-uuid") {
		t.Errorf("tag err = %v", err)
	}
	if appended {
		t.Error("store was appended to")
	}
}

// ---------------------------------------------------------------------------
// ForkSessionViaStore
// ---------------------------------------------------------------------------

func stNonEmptyString(v any) bool { s, ok := v.(string); return ok && s != "" }

func stMsgEntries(entries []map[string]any) []map[string]any {
	var out []map[string]any
	for _, e := range entries {
		if e["type"] == "user" || e["type"] == "assistant" {
			out = append(out, e)
		}
	}
	return out
}

func TestStoreHelpers_Fork_RoundTripsWithNewUUIDs(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	src := stSeedChain(t, store, sid, 2)
	res, err := ForkSessionViaStore(ctx, store, sid, ForkOptions{Directory: stDir})
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionID == sid {
		t.Fatal("fork kept the session id")
	}
	forked := store.Entries(stKey(res.SessionID))
	msgs := stMsgEntries(forked)
	if len(msgs) != 4 {
		t.Fatalf("got %d messages", len(msgs))
	}
	srcSet := map[string]bool{}
	for _, u := range src {
		srcSet[u] = true
	}
	for _, e := range msgs {
		ff, _ := e["forkedFrom"].(map[string]any)
		if e["sessionId"] != res.SessionID || srcSet[e["uuid"].(string)] || ff["sessionId"] != sid {
			t.Fatalf("entry %v", e)
		}
	}
	if msgs[0]["parentUuid"] != nil {
		t.Fatalf("first parent %v", msgs[0]["parentUuid"])
	}
	for i := 1; i < len(msgs); i++ {
		if msgs[i]["parentUuid"] != msgs[i-1]["uuid"] {
			t.Fatalf("chain broken at %d", i)
		}
	}
	trailer := forked[len(forked)-1]
	if trailer["type"] != "custom-title" || !stNonEmptyString(trailer["uuid"]) || !stNonEmptyString(trailer["timestamp"]) {
		t.Fatalf("trailer %v", trailer)
	}
}

func TestStoreHelpers_Fork_DerivesTitleFromOriginalCustomTitle(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 1)
	_ = store.Append(ctx, stKey(sid), []map[string]any{{"type": "custom-title", "customTitle": "My Title", "sessionId": sid}})
	res, err := ForkSessionViaStore(ctx, store, sid, ForkOptions{Directory: stDir})
	if err != nil {
		t.Fatal(err)
	}
	forked := store.Entries(stKey(res.SessionID))
	last := forked[len(forked)-1]
	if last["type"] != "custom-title" || last["customTitle"] != "My Title (fork)" {
		t.Fatalf("got %v", last)
	}
}

func TestStoreHelpers_Fork_DerivesTitleFromAITitleWhenNoCustom(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 1)
	_ = store.Append(ctx, stKey(sid), []map[string]any{{"type": "ai-title", "aiTitle": "Generated", "sessionId": sid}})
	res, err := ForkSessionViaStore(ctx, store, sid, ForkOptions{Directory: stDir})
	if err != nil {
		t.Fatal(err)
	}
	forked := store.Entries(stKey(res.SessionID))
	if got := forked[len(forked)-1]["customTitle"]; got != "Generated (fork)" {
		t.Fatalf("got %v", got)
	}
}

func TestStoreHelpers_Fork_ContentReplacementEntryHasUUIDAndTimestamp(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 1)
	_ = store.Append(ctx, stKey(sid), []map[string]any{{
		"type": "content-replacement", "sessionId": sid,
		"replacements": []any{map[string]any{"toolUseId": "t1", "value": "redacted"}},
	}})
	res, err := ForkSessionViaStore(ctx, store, sid, ForkOptions{Directory: stDir})
	if err != nil {
		t.Fatal(err)
	}
	var cr map[string]any
	for _, e := range store.Entries(stKey(res.SessionID)) {
		if e["type"] == "content-replacement" {
			cr = e
			break
		}
	}
	if cr == nil || cr["sessionId"] != res.SessionID || !stNonEmptyString(cr["uuid"]) || !stNonEmptyString(cr["timestamp"]) {
		t.Fatalf("got %v", cr)
	}
}

func TestStoreHelpers_Fork_ReadableViaGetSessionMessages(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	stSeedChain(t, store, sid, 2)
	res, err := ForkSessionViaStore(ctx, store, sid, ForkOptions{Directory: stDir, Title: "Forked"})
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := GetSessionMessagesFromStore(ctx, store, res.SessionID, stDir, 0, 0)
	if err != nil || len(msgs) != 4 {
		t.Fatalf("got %d, %v", len(msgs), err)
	}
}

func TestStoreHelpers_Fork_UpToMessageID(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	uuids := stSeedChain(t, store, sid, 3)
	res, err := ForkSessionViaStore(ctx, store, sid, ForkOptions{Directory: stDir, UpToMessageID: uuids[1]})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(stMsgEntries(store.Entries(stKey(res.SessionID)))); n != 2 {
		t.Fatalf("got %d", n)
	}
}

func TestStoreHelpers_Fork_NotFoundRaises(t *testing.T) {
	ctx := stEnv(t)
	_, err := ForkSessionViaStore(ctx, NewInMemorySessionStore(), NewUUID(), ForkOptions{Directory: stDir})
	if !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestStoreHelpers_Fork_RejectsNonUUIDSessionIDAndUpTo(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	// Python matches "Invalid session_id"; Go errors are lower-case.
	if _, err := ForkSessionViaStore(ctx, store, "not-a-uuid", ForkOptions{Directory: stDir}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "invalid session_id") {
		t.Errorf("err = %v", err)
	}
	sid := NewUUID()
	stSeedChain(t, store, sid, 2)
	if _, err := ForkSessionViaStore(ctx, store, sid, ForkOptions{Directory: stDir, UpToMessageID: "not-a-uuid"}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "invalid up_to_message_id") {
		t.Errorf("err = %v", err)
	}
}

func TestStoreHelpers_Fork_PreservesChainAndStampsSyntheticEntries(t *testing.T) {
	ctx := stEnv(t)
	store := NewInMemorySessionStore()
	sid := NewUUID()
	u1 := stUser("one", NewUUID(), "", sid)
	a1 := stAssistant("two", NewUUID(), u1["uuid"].(string), sid)
	u2 := stUser("three", NewUUID(), a1["uuid"].(string), sid)
	cr := map[string]any{"type": "content-replacement", "sessionId": sid, "replacements": []any{map[string]any{"toolUseId": "tu_1", "newContent": "x"}}}
	_ = store.Append(ctx, stKey(sid), []map[string]any{u1, a1, u2, cr})

	res, err := ForkSessionViaStore(ctx, store, sid, ForkOptions{Directory: stDir, UpToMessageID: a1["uuid"].(string), Title: "My Fork"})
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionID == sid {
		t.Fatal("same session id")
	}
	forked := store.Entries(stKey(res.SessionID))
	if len(forked) != 4 {
		t.Fatalf("got %d entries: %v", len(forked), forked)
	}
	f0, f1, crOut, title := forked[0], forked[1], forked[2], forked[3]
	ff, _ := f0["forkedFrom"].(map[string]any)
	if f0["uuid"] == u1["uuid"] || f0["parentUuid"] != nil || f1["parentUuid"] != f0["uuid"] || f0["sessionId"] != res.SessionID || ff["messageUuid"] != u1["uuid"] {
		t.Fatalf("f0 %v f1 %v", f0, f1)
	}
	if _, ok := title["timestamp"].(string); title["type"] != "custom-title" || title["customTitle"] != "My Fork" || !stNonEmptyString(title["uuid"]) || !ok {
		t.Fatalf("title %v", title)
	}
	if _, ok := crOut["timestamp"].(string); crOut["type"] != "content-replacement" || crOut["sessionId"] != res.SessionID || !stNonEmptyString(crOut["uuid"]) || !ok {
		t.Fatalf("cr %v", crOut)
	}
}
