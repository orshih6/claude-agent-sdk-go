package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// SessionKey identifies a transcript in a SessionStore. Subpath is empty for
// the main transcript and e.g. "subagents/agent-<id>" for a subagent's.
type SessionKey struct {
	ProjectKey string
	SessionID  string
	Subpath    string
}

// SessionStoreListEntry is one session from SessionLister.ListSessions.
type SessionStoreListEntry struct {
	SessionID string
	// MTime is the storage write time in Unix epoch milliseconds.
	MTime int64
}

// SessionSummaryEntry is a session summary a store keeps up to date with
// FoldSessionSummary inside Append. Data is opaque SDK state: persist it
// verbatim.
type SessionSummaryEntry struct {
	SessionID string         `json:"session_id"`
	MTime     int64          `json:"mtime"` // storage write time, same clock as ListSessions
	Data      map[string]any `json:"data"`
}

// SessionStore mirrors session transcripts to external storage (Postgres,
// Redis, S3, ...). Claude Code still writes its local transcript; the store
// gets a copy, and Resume can load a session from it.
//
// Only Append and Load are required. A store may also implement
// SessionLister, SessionSummaryLister, SessionDeleter and SubkeyLister;
// returning ErrNotImplemented from one of those counts as not implementing
// it. Run claudetest.RunSessionStoreConformance against your store.
type SessionStore interface {
	// Append stores a batch of transcript entries, in call order. Entries
	// with a "uuid" should be treated as idempotent (a retried batch may
	// overlap). Called after the local write succeeded.
	Append(ctx context.Context, key SessionKey, entries []map[string]any) error
	// Load returns a transcript's entries, or nil for a key never written.
	Load(ctx context.Context, key SessionKey) ([]map[string]any, error)
}

// SessionLister lists a project's sessions (main transcripts only).
type SessionLister interface {
	ListSessions(ctx context.Context, projectKey string) ([]SessionStoreListEntry, error)
}

// SessionSummaryLister returns every session summary of a project in one
// call (see FoldSessionSummary).
type SessionSummaryLister interface {
	ListSessionSummaries(ctx context.Context, projectKey string) ([]SessionSummaryEntry, error)
}

// SessionDeleter deletes a transcript. Deleting a main transcript must also
// delete its subkeys.
type SessionDeleter interface {
	Delete(ctx context.Context, key SessionKey) error
}

// SubkeyLister lists the subpaths under a session (key.Subpath is ignored).
type SubkeyLister interface {
	ListSubkeys(ctx context.Context, key SessionKey) ([]string, error)
}

// ErrNotImplemented, returned by an optional SessionStore method, means the
// store does not support it.
var ErrNotImplemented = errors.New("not implemented")

// Session store flush modes for Options.SessionStoreFlush.
const (
	// SessionStoreFlushBatched flushes once per turn, or past 500 entries /
	// 1 MiB (the default).
	SessionStoreFlushBatched = "batched"
	// SessionStoreFlushEager flushes after every frame, in the background.
	SessionStoreFlushEager = "eager"
)

// MirrorErrorMessage reports a batch the SessionStore failed to store (after
// retries). The session itself is unaffected: the local transcript is
// already written.
type MirrorErrorMessage struct {
	SystemMessage
	Key   *SessionKey
	Error string
}

func (*MirrorErrorMessage) isMessage() {}

// ---------- in-memory store ----------

// InMemorySessionStore is a SessionStore that keeps everything in memory,
// for tests and development. It implements every optional interface.
type InMemorySessionStore struct {
	mu        sync.Mutex
	store     map[string][]map[string]any
	order     []string
	mtimes    map[string]int64
	summaries map[[2]string]SessionSummaryEntry
	sumOrder  [][2]string
	lastMTime int64
}

// NewInMemorySessionStore returns an empty store.
func NewInMemorySessionStore() *InMemorySessionStore {
	return &InMemorySessionStore{store: map[string][]map[string]any{}, mtimes: map[string]int64{}, summaries: map[[2]string]SessionSummaryEntry{}}
}

func keyString(k SessionKey) string {
	s := k.ProjectKey + "/" + k.SessionID
	if k.Subpath != "" {
		s += "/" + k.Subpath
	}
	return s
}

func (s *InMemorySessionStore) nextMTime() int64 {
	now := time.Now().UnixMilli()
	if now <= s.lastMTime {
		now = s.lastMTime + 1
	}
	s.lastMTime = now
	return now
}

func (s *InMemorySessionStore) Append(ctx context.Context, key SessionKey, entries []map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := keyString(key)
	if _, ok := s.store[k]; !ok {
		s.order = append(s.order, k)
		s.store[k] = []map[string]any{}
	}
	s.store[k] = append(s.store[k], deepCopyEntries(entries)...)
	now := s.nextMTime()
	if key.Subpath == "" {
		sk := [2]string{key.ProjectKey, key.SessionID}
		prev, had := s.summaries[sk]
		var p *SessionSummaryEntry
		if had {
			p = &prev
		} else {
			s.sumOrder = append(s.sumOrder, sk)
		}
		f := FoldSessionSummary(p, key, entries)
		f.MTime = now
		s.summaries[sk] = f
	}
	s.mtimes[k] = now
	return nil
}

func (s *InMemorySessionStore) Load(ctx context.Context, key SessionKey) ([]map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.store[keyString(key)]
	if !ok {
		return nil, nil
	}
	return deepCopyEntries(e), nil
}

func (s *InMemorySessionStore) ListSessions(ctx context.Context, projectKey string) ([]SessionStoreListEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []SessionStoreListEntry{}
	prefix := projectKey + "/"
	for _, k := range s.order {
		if _, ok := s.store[k]; !ok {
			continue
		}
		if rest, ok := strings.CutPrefix(k, prefix); ok && !strings.Contains(rest, "/") {
			out = append(out, SessionStoreListEntry{SessionID: rest, MTime: s.mtimes[k]})
		}
	}
	return out, nil
}

func (s *InMemorySessionStore) ListSessionSummaries(ctx context.Context, projectKey string) ([]SessionSummaryEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []SessionSummaryEntry{}
	for _, sk := range s.sumOrder {
		if v, ok := s.summaries[sk]; ok && sk[0] == projectKey {
			out = append(out, v)
		}
	}
	return out, nil
}

func (s *InMemorySessionStore) Delete(ctx context.Context, key SessionKey) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := keyString(key)
	delete(s.store, k)
	delete(s.mtimes, k)
	if key.Subpath == "" {
		delete(s.summaries, [2]string{key.ProjectKey, key.SessionID})
		prefix := key.ProjectKey + "/" + key.SessionID + "/"
		for sk := range s.store {
			if strings.HasPrefix(sk, prefix) {
				delete(s.store, sk)
				delete(s.mtimes, sk)
			}
		}
	}
	return nil
}

func (s *InMemorySessionStore) ListSubkeys(ctx context.Context, key SessionKey) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	prefix := key.ProjectKey + "/" + key.SessionID + "/"
	for _, k := range s.order {
		if _, ok := s.store[k]; !ok {
			continue
		}
		if rest, ok := strings.CutPrefix(k, prefix); ok {
			out = append(out, rest)
		}
	}
	return out, nil
}

// Entries returns a copy of a key's entries (empty if absent).
func (s *InMemorySessionStore) Entries(key SessionKey) []map[string]any {
	e, _ := s.Load(context.Background(), key)
	if e == nil {
		return []map[string]any{}
	}
	return e
}

// Size is the number of main transcripts stored.
func (s *InMemorySessionStore) Size() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k := range s.store {
		if i := strings.IndexByte(k, '/'); i >= 0 && !strings.Contains(k[i+1:], "/") {
			n++
		}
	}
	return n
}

// Clear removes everything.
func (s *InMemorySessionStore) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.store, s.mtimes, s.summaries = map[string][]map[string]any{}, map[string]int64{}, map[[2]string]SessionSummaryEntry{}
	s.order, s.sumOrder, s.lastMTime = nil, nil, 0
}

func deepCopyEntries(e []map[string]any) []map[string]any {
	b, _ := json.Marshal(e)
	var out []map[string]any
	_ = json.Unmarshal(b, &out)
	if out == nil {
		out = []map[string]any{}
	}
	return out
}

// FilePathToSessionKey turns a transcript path under projectsDir into its
// SessionKey, or nil for any other path.
func FilePathToSessionKey(filePath, projectsDir string) *SessionKey {
	rel, err := filepath.Rel(projectsDir, filePath)
	if err != nil || filepath.IsAbs(rel) {
		return nil
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) < 2 || parts[0] == ".." {
		return nil
	}
	if len(parts) == 2 && strings.HasSuffix(parts[1], ".jsonl") {
		return &SessionKey{ProjectKey: parts[0], SessionID: strings.TrimSuffix(parts[1], ".jsonl")}
	}
	if len(parts) >= 4 {
		sub := append([]string{}, parts[2:]...)
		sub[len(sub)-1] = strings.TrimSuffix(sub[len(sub)-1], ".jsonl")
		return &SessionKey{ProjectKey: parts[0], SessionID: parts[1], Subpath: strings.Join(sub, "/")}
	}
	return nil
}

// ---------- summaries ----------

var lastWinsFields = [][2]string{{"customTitle", "custom_title"}, {"aiTitle", "ai_title"}, {"lastPrompt", "last_prompt"}, {"summary", "summary_hint"}, {"gitBranch", "git_branch"}}

// FoldSessionSummary folds appended entries into a session's running
// summary. Call it from SessionStore.Append for main transcripts only
// (key.Subpath == ""), then set MTime to your storage write time.
func FoldSessionSummary(prev *SessionSummaryEntry, key SessionKey, entries []map[string]any) SessionSummaryEntry {
	var s SessionSummaryEntry
	if prev != nil {
		s = SessionSummaryEntry{SessionID: prev.SessionID, MTime: prev.MTime, Data: map[string]any{}}
		for k, v := range prev.Data {
			s.Data[k] = v
		}
	} else {
		s = SessionSummaryEntry{SessionID: key.SessionID, Data: map[string]any{}}
	}
	d := s.Data
	for _, e := range entries {
		if _, ok := d["is_sidechain"]; !ok {
			d["is_sidechain"] = e["isSidechain"] == true
		}
		if _, ok := d["created_at"]; !ok {
			if ts, ok := e["timestamp"].(string); ok {
				if t, ok := parseISOTime(ts); ok {
					d["created_at"] = t.UnixMilli()
				}
			}
		}
		if _, ok := d["cwd"]; !ok {
			if c, ok := e["cwd"].(string); ok && c != "" {
				d["cwd"] = c
			}
		}
		foldFirstPrompt(d, e)
		for _, f := range lastWinsFields {
			if v, ok := e[f[0]].(string); ok {
				d[f[1]] = v
			}
		}
		if e["type"] == "tag" {
			if t, ok := e["tag"].(string); ok && t != "" {
				d["tag"] = t
			} else {
				delete(d, "tag")
			}
		}
	}
	return s
}

func foldFirstPrompt(d map[string]any, e map[string]any) {
	if d["first_prompt_locked"] == true || e["type"] != "user" || e["isMeta"] == true || e["isCompactSummary"] == true {
		return
	}
	msg, _ := e["message"].(map[string]any)
	var texts []string
	switch c := msg["content"].(type) {
	case string:
		texts = append(texts, c)
	case []any:
		for _, b := range c {
			if bm, ok := b.(map[string]any); ok {
				if bm["type"] == "tool_result" {
					return
				}
				if bm["type"] == "text" {
					if t, ok := bm["text"].(string); ok {
						texts = append(texts, t)
					}
				}
			}
		}
	}
	for _, raw := range texts {
		r := strings.TrimSpace(strings.ReplaceAll(raw, "\n", " "))
		if r == "" {
			continue
		}
		if m := commandNameRe.FindStringSubmatch(r); m != nil {
			if s, _ := d["command_fallback"].(string); s == "" {
				d["command_fallback"] = m[1]
			}
			continue
		}
		if skipFirstPromptRe.MatchString(r) {
			continue
		}
		if rr := []rune(r); len(rr) > 200 {
			r = strings.TrimRight(string(rr[:200]), " \t\r\n") + "…"
		}
		d["first_prompt"] = r
		d["first_prompt_locked"] = true
		return
	}
}

func summaryToSessionInfo(e SessionSummaryEntry, projectPath string) *SessionInfo {
	d := e.Data
	if truthy(d["is_sidechain"]) {
		return nil
	}
	str := func(k string) string { s, _ := d[k].(string); return s }
	firstPrompt := str("command_fallback")
	if truthy(d["first_prompt_locked"]) {
		firstPrompt = str("first_prompt")
	}
	custom := str("custom_title")
	if custom == "" {
		custom = str("ai_title")
	}
	summary := custom
	for _, v := range []string{str("last_prompt"), str("summary_hint"), firstPrompt} {
		if summary == "" {
			summary = v
		}
	}
	if summary == "" {
		return nil
	}
	cwd := str("cwd")
	if cwd == "" {
		cwd = projectPath
	}
	created, _ := asInt64(d["created_at"])
	return &SessionInfo{SessionID: e.SessionID, Summary: summary, LastModified: e.MTime, CustomTitle: custom, FirstPrompt: firstPrompt, GitBranch: str("git_branch"), Cwd: cwd, Tag: str("tag"), CreatedAt: created}
}

// ---------- store-backed reads ----------

func implements[T any](store SessionStore) (T, bool) {
	v, ok := store.(T)
	return v, ok
}

func loadStoreJSONL(ctx context.Context, store SessionStore, sessionID, directory string) (string, error) {
	entries, err := store.Load(ctx, storeKey(sessionID, directory))
	if err != nil || len(entries) == 0 {
		return "", err
	}
	return entriesToJSONL(entries), nil
}

func deriveInfosViaLoad(ctx context.Context, store SessionStore, listing []SessionStoreListEntry, directory, projectPath string) []SessionInfo {
	type res struct {
		jsonl string
		err   error
	}
	settled := make([]res, len(listing))
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for i, e := range listing {
		wg.Add(1)
		go func(i int, sid string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			j, err := loadStoreJSONL(ctx, store, sid, directory)
			settled[i] = res{j, err}
		}(i, e.SessionID)
	}
	wg.Wait()
	var out []SessionInfo
	for i, e := range listing {
		r := settled[i]
		if r.err != nil {
			out = append(out, SessionInfo{SessionID: e.SessionID, LastModified: e.MTime})
			continue
		}
		if r.jsonl == "" {
			continue
		}
		if info := parseSessionInfoFromLite(e.SessionID, jsonlToLite(r.jsonl, e.MTime), projectPath); info != nil {
			info.LastModified = e.MTime
			out = append(out, *info)
		}
	}
	return out
}

// ListSessionsFromStore lists a project's sessions from a store, newest
// first. It uses SessionSummaryLister when the store has it (one call,
// plus loads only for missing or stale summaries), else SessionLister and
// one Load per session. directory derives the project key ("" = working
// directory).
func ListSessionsFromStore(ctx context.Context, store SessionStore, directory string, limit, offset int) ([]SessionInfo, error) {
	projectPath := canonicalizePath(orDot(directory))
	projectKey := sanitizePath(projectPath)
	lister, hasList := implements[SessionLister](store)
	if sl, ok := implements[SessionSummaryLister](store); ok {
		summaries, err := sl.ListSessionSummaries(ctx, projectKey)
		if err == nil {
			var listing []SessionStoreListEntry
			known := map[string]int64{}
			if hasList {
				if listing, err = lister.ListSessions(ctx, projectKey); err != nil {
					if !errors.Is(err, ErrNotImplemented) {
						return nil, err
					}
					hasList = false
				}
				for _, e := range listing {
					known[e.SessionID] = e.MTime
				}
			}
			type slot struct {
				mtime int64
				sid   string
				info  *SessionInfo
			}
			var slots []slot
			fresh := map[string]bool{}
			for _, s := range summaries {
				if hasList {
					k, ok := known[s.SessionID]
					if !ok || s.MTime < k {
						continue
					}
				}
				fresh[s.SessionID] = true
				if info := summaryToSessionInfo(s, projectPath); info != nil {
					slots = append(slots, slot{s.MTime, s.SessionID, info})
				}
			}
			if hasList {
				for _, e := range listing {
					if !fresh[e.SessionID] {
						slots = append(slots, slot{e.MTime, e.SessionID, nil})
					}
				}
			}
			sort.SliceStable(slots, func(i, j int) bool { return slots[i].mtime > slots[j].mtime })
			page := slots
			if offset > 0 {
				page = page[min(offset, len(page)):]
			}
			if limit > 0 && limit < len(page) {
				page = page[:limit]
			}
			var toFill []SessionStoreListEntry
			for _, s := range page {
				if s.info == nil {
					toFill = append(toFill, SessionStoreListEntry{SessionID: s.sid, MTime: s.mtime})
				}
			}
			filled := map[string]SessionInfo{}
			for _, f := range deriveInfosViaLoad(ctx, store, toFill, directory, projectPath) {
				filled[f.SessionID] = f
			}
			out := []SessionInfo{}
			for _, s := range page {
				if s.info != nil {
					out = append(out, *s.info)
				} else if f, ok := filled[s.sid]; ok {
					out = append(out, f)
				}
			}
			return out, nil
		}
		if !errors.Is(err, ErrNotImplemented) {
			return nil, err
		}
	}
	if !hasList {
		return nil, errors.New("session store implements neither ListSessionSummaries nor ListSessions -- cannot list sessions")
	}
	listing, err := lister.ListSessions(ctx, projectKey)
	if err != nil {
		return nil, err
	}
	return sortLimitOffset(deriveInfosViaLoad(ctx, store, listing, directory, projectPath), limit, offset), nil
}

func orDot(d string) string {
	if d == "" {
		return "."
	}
	return d
}

// GetSessionInfoFromStore is GetSessionInfo for a store.
func GetSessionInfoFromStore(ctx context.Context, store SessionStore, sessionID, directory string) (*SessionInfo, error) {
	if !validUUID(sessionID) {
		return nil, nil
	}
	j, err := loadStoreJSONL(ctx, store, sessionID, directory)
	if err != nil || j == "" {
		return nil, err
	}
	return parseSessionInfoFromLite(sessionID, jsonlToLite(j, mtimeFromJSONLTail(j)), canonicalizePath(orDot(directory))), nil
}

// GetSessionMessagesFromStore is GetSessionMessages for a store.
func GetSessionMessagesFromStore(ctx context.Context, store SessionStore, sessionID, directory string, limit, offset int) ([]SessionMessage, error) {
	if !validUUID(sessionID) {
		return []SessionMessage{}, nil
	}
	entries, err := store.Load(ctx, storeKey(sessionID, directory))
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return []SessionMessage{}, nil
	}
	return entriesToSessionMessages(filterTranscriptEntries(entries), limit, offset), nil
}

// ListSubagentsFromStore is ListSubagents for a store; the store must
// implement SubkeyLister.
func ListSubagentsFromStore(ctx context.Context, store SessionStore, sessionID, directory string) ([]string, error) {
	if !validUUID(sessionID) {
		return []string{}, nil
	}
	sl, ok := implements[SubkeyLister](store)
	if !ok {
		return nil, errors.New("session store does not implement ListSubkeys -- cannot list subagents")
	}
	subs, err := sl.ListSubkeys(ctx, storeKey(sessionID, directory))
	if err != nil {
		return nil, err
	}
	ids := []string{}
	seen := map[string]bool{}
	for _, s := range subs {
		if !strings.HasPrefix(s, "subagents/") {
			continue
		}
		last := s[strings.LastIndexByte(s, '/')+1:]
		if id, ok := strings.CutPrefix(last, "agent-"); ok && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// GetSubagentMessagesFromStore is GetSubagentMessages for a store.
func GetSubagentMessagesFromStore(ctx context.Context, store SessionStore, sessionID, agentID, directory string, limit, offset int) ([]SessionMessage, error) {
	if !validUUID(sessionID) || agentID == "" {
		return []SessionMessage{}, nil
	}
	key := storeKey(sessionID, directory)
	key.Subpath = "subagents/agent-" + agentID
	if sl, ok := implements[SubkeyLister](store); ok {
		subs, err := sl.ListSubkeys(ctx, storeKey(sessionID, directory))
		if err != nil && !errors.Is(err, ErrNotImplemented) {
			return nil, err
		}
		if err == nil {
			match := ""
			for _, s := range subs {
				if strings.HasPrefix(s, "subagents/") && s[strings.LastIndexByte(s, '/')+1:] == "agent-"+agentID {
					match = s
					break
				}
			}
			if match == "" {
				return []SessionMessage{}, nil
			}
			key.Subpath = match
		}
	}
	entries, err := store.Load(ctx, key)
	if err != nil {
		return nil, err
	}
	meta, transcript := splitAgentMetadata(entries)
	if len(transcript) == 0 {
		return []SessionMessage{}, nil
	}
	tool, parent := parentIDsFromAgentMetadata(meta)
	return entriesToSubagentMessages(filterTranscriptEntries(transcript), limit, offset, tool, parent), nil
}

func splitAgentMetadata(entries []map[string]any) (map[string]any, []map[string]any) {
	var meta map[string]any
	var transcript []map[string]any
	for _, e := range entries {
		if e["type"] == "agent_metadata" {
			meta = e
		} else {
			transcript = append(transcript, e)
		}
	}
	return meta, transcript
}

// ---------- import ----------

// ImportOptions configures ImportSessionToStore.
type ImportOptions struct {
	Directory string
	// ExcludeSubagents skips subagent transcripts and their metadata.
	ExcludeSubagents bool
	// BatchSize is the most entries per Append (default 500).
	BatchSize int
}

// ImportSessionToStore copies a local session transcript (and its subagent
// transcripts) into a store, under the key live mirroring would have used,
// so the session can then be resumed from the store.
func ImportSessionToStore(ctx context.Context, sessionID string, store SessionStore, o ImportOptions) error {
	if !validUUID(sessionID) {
		return fmt.Errorf("invalid session_id: %s", sessionID)
	}
	path := resolveSessionFilePath(sessionID, o.Directory)
	if path == "" {
		return notFound(sessionID, "")
	}
	projectKey := filepath.Base(filepath.Dir(path))
	batch := o.BatchSize
	if batch <= 0 {
		batch = mirrorMaxPendingEntries
	}
	if err := appendJSONLFile(ctx, path, SessionKey{ProjectKey: projectKey, SessionID: sessionID}, store, batch); err != nil {
		return err
	}
	if o.ExcludeSubagents {
		return nil
	}
	sessionDir := strings.TrimSuffix(path, ".jsonl")
	var files []string
	var walk func(string)
	walk = func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			if e.IsDir() {
				walk(p)
			} else if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".jsonl") {
				files = append(files, p)
			}
		}
	}
	walk(filepath.Join(sessionDir, "subagents"))
	for _, f := range files {
		rel, _ := filepath.Rel(sessionDir, f)
		key := SessionKey{ProjectKey: projectKey, SessionID: sessionID, Subpath: strings.TrimSuffix(filepath.ToSlash(rel), ".jsonl")}
		if err := appendJSONLFile(ctx, f, key, store, batch); err != nil {
			return err
		}
		if meta := readAgentMetadataSidecar(f); meta != nil {
			m := map[string]any{}
			for k, v := range meta {
				m[k] = v
			}
			m["type"] = "agent_metadata"
			if err := store.Append(ctx, key, []map[string]any{m}); err != nil {
				return err
			}
		}
	}
	return nil
}

func appendJSONLFile(ctx context.Context, path string, key SessionKey, store SessionStore, batchSize int) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var batch []map[string]any
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		batch = append(batch, e)
		n += len(line)
		if len(batch) >= batchSize || n >= mirrorMaxPendingBytes {
			if err := store.Append(ctx, key, batch); err != nil {
				return err
			}
			batch, n = nil, 0
		}
	}
	if len(batch) > 0 {
		return store.Append(ctx, key, batch)
	}
	return nil
}

// ---------- validation ----------

func validateSessionStoreOptions(o *Options) error {
	if o.SessionStore == nil {
		return nil
	}
	if o.ContinueConversation && o.Resume == "" {
		if _, ok := o.SessionStore.(SessionLister); !ok {
			return errors.New("ContinueConversation with SessionStore requires the store to implement ListSessions")
		}
	}
	if o.EnableFileCheckpointing {
		return errors.New("SessionStore cannot be combined with EnableFileCheckpointing (checkpoints are local-disk only and would diverge from the mirrored transcript)")
	}
	return nil
}

// ---------- resume from a store ----------

type materializedResume struct {
	configDir string
	sessionID string
}

func (m *materializedResume) cleanup() {
	if m == nil {
		return
	}
	for i := 0; i < 4; i++ {
		if err := os.RemoveAll(m.configDir); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = os.RemoveAll(m.configDir)
}

func applyMaterialized(o *Options, m *materializedResume) *Options {
	c := o.clone()
	env := map[string]string{}
	for k, v := range o.Env {
		env[k] = v
	}
	env["CLAUDE_CONFIG_DIR"] = m.configDir
	c.Env, c.Resume, c.ContinueConversation = env, m.sessionID, false
	return c
}

func withTimeout[T any](ctx context.Context, d time.Duration, what string, f func(context.Context) (T, error)) (T, error) {
	cctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	type r struct {
		v   T
		err error
	}
	ch := make(chan r, 1)
	go func() { v, err := f(cctx); ch <- r{v, err} }()
	select {
	case x := <-ch:
		if x.err != nil {
			var zero T
			return zero, fmt.Errorf("%s failed during resume materialization: %w", what, x.err)
		}
		return x.v, nil
	case <-cctx.Done():
		var zero T
		if ctx.Err() != nil {
			return zero, ctx.Err()
		}
		return zero, fmt.Errorf("%s timed out after %dms during resume materialization", what, d.Milliseconds())
	}
}

// materializeResume loads a Resume/ContinueConversation session from the
// store into a temporary config directory the CLI can resume from. It
// returns nil when there is nothing to materialise.
func materializeResume(ctx context.Context, o *Options) (*materializedResume, error) {
	store := o.SessionStore
	if store == nil || (o.Resume == "" && !o.ContinueConversation) {
		return nil, nil
	}
	timeout := time.Duration(o.loadTimeoutMS()) * time.Millisecond
	projectKey := ProjectKeyForDirectory(o.Cwd)
	load := func(sid string) ([]map[string]any, error) {
		return withTimeout(ctx, timeout, "SessionStore.Load() for session "+sid, func(c context.Context) ([]map[string]any, error) {
			return store.Load(c, SessionKey{ProjectKey: projectKey, SessionID: sid})
		})
	}
	var sid string
	var entries []map[string]any
	if o.Resume != "" {
		if !validUUID(o.Resume) {
			return nil, nil
		}
		e, err := load(o.Resume)
		if err != nil {
			return nil, err
		}
		sid, entries = o.Resume, e
	} else {
		lister := store.(SessionLister)
		sessions, err := withTimeout(ctx, timeout, "SessionStore.ListSessions()", func(c context.Context) ([]SessionStoreListEntry, error) {
			return lister.ListSessions(c, projectKey)
		})
		if err != nil {
			return nil, err
		}
		sort.SliceStable(sessions, func(i, j int) bool { return sessions[i].MTime > sessions[j].MTime })
		for _, c := range sessions {
			if !validUUID(c.SessionID) {
				continue
			}
			e, err := load(c.SessionID)
			if err != nil {
				return nil, err
			}
			if len(e) == 0 || e[0]["isSidechain"] == true {
				continue
			}
			sid, entries = c.SessionID, e
			break
		}
	}
	if len(entries) == 0 {
		return nil, nil
	}
	tmp, err := os.MkdirTemp("", "claude-resume-")
	if err != nil {
		return nil, err
	}
	m := &materializedResume{configDir: tmp, sessionID: sid}
	fail := func(err error) (*materializedResume, error) { m.cleanup(); return nil, err }
	projectDir := filepath.Join(tmp, "projects", projectKey)
	if err := writeJSONLFile(filepath.Join(projectDir, sid+".jsonl"), entries); err != nil {
		return fail(err)
	}
	copyAuthFiles(tmp, o.Env, o.logger())
	if sl, ok := store.(SubkeyLister); ok {
		subs, err := withTimeout(ctx, timeout, "SessionStore.ListSubkeys() for session "+sid, func(c context.Context) ([]string, error) {
			return sl.ListSubkeys(c, SessionKey{ProjectKey: projectKey, SessionID: sid})
		})
		if err != nil && !errors.Is(err, ErrNotImplemented) {
			return fail(err)
		}
		sessionDir := filepath.Join(projectDir, sid)
		for _, sub := range subs {
			if !isSafeSubpath(sub, sessionDir) {
				o.logger().Warn("[SessionStore] skipping unsafe subpath from ListSubkeys", "subpath", sub)
				continue
			}
			se, err := withTimeout(ctx, timeout, "SessionStore.Load() for session "+sid+" subpath "+sub, func(c context.Context) ([]map[string]any, error) {
				return store.Load(c, SessionKey{ProjectKey: projectKey, SessionID: sid, Subpath: sub})
			})
			if err != nil {
				return fail(err)
			}
			if len(se) == 0 {
				continue
			}
			meta, transcript := splitAgentMetadata(se)
			subFile := filepath.Join(sessionDir, filepath.FromSlash(sub)) + ".jsonl"
			if len(transcript) > 0 {
				if err := writeJSONLFile(subFile, transcript); err != nil {
					return fail(err)
				}
			}
			if meta != nil {
				mc := map[string]any{}
				for k, v := range meta {
					if k != "type" {
						mc[k] = v
					}
				}
				b, _ := json.Marshal(mc)
				p := agentMetadataSidecarPath(subFile)
				_ = os.MkdirAll(filepath.Dir(p), 0o700)
				if err := os.WriteFile(p, b, 0o600); err != nil {
					return fail(err)
				}
			}
		}
	}
	return m, nil
}

var subpathSplit = regexp.MustCompile(`[\\/]`)

func isSafeSubpath(sub, sessionDir string) bool {
	if sub == "" || strings.HasPrefix(sub, "/") || strings.HasPrefix(sub, `\`) || filepath.IsAbs(sub) || strings.ContainsRune(sub, 0) {
		return false
	}
	if len(sub) >= 2 && sub[1] == ':' {
		return false // drive-prefixed
	}
	for _, p := range subpathSplit.Split(sub, -1) {
		if p == "." || p == ".." {
			return false
		}
	}
	target := filepath.Clean(filepath.Join(sessionDir, filepath.FromSlash(sub)) + ".jsonl")
	rel, err := filepath.Rel(filepath.Clean(sessionDir), target)
	return err == nil && !strings.HasPrefix(rel, "..")
}

func writeJSONLFile(path string, entries []map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, e := range entries {
		// Encode writes the line's "\n"; a value JSON cannot hold is an error,
		// never a silently empty line.
		if err := enc.Encode(e); err != nil {
			return fmt.Errorf("cannot write session entry: %w", err)
		}
	}
	return os.WriteFile(path, buf.Bytes(), 0o600)
}

// copyAuthFiles seeds the temporary config directory with the caller's
// credentials (refresh token removed, so the resumed CLI cannot rotate the
// parent's tokens), .claude.json and user settings (plugin declarations
// removed).
func copyAuthFiles(tmp string, optEnv map[string]string, log *slog.Logger) {
	callerDir := optEnv["CLAUDE_CONFIG_DIR"]
	if callerDir == "" {
		callerDir = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	home, _ := os.UserHomeDir()
	src := callerDir
	if src == "" {
		src = filepath.Join(home, ".claude")
	}
	creds := readIfPresent(filepath.Join(src, ".credentials.json"), log)
	envSet := func(k string) bool { return optEnv[k] != "" || os.Getenv(k) != "" }
	if callerDir == "" && !envSet("ANTHROPIC_API_KEY") && !envSet("CLAUDE_CODE_OAUTH_TOKEN") {
		if kc := readKeychainCredentials(); kc != nil {
			creds = kc
		}
	}
	if creds != nil {
		out := creds
		var data map[string]any
		if json.Unmarshal(creds, &data) == nil {
			if oauth, ok := data["claudeAiOauth"].(map[string]any); ok {
				if _, has := oauth["refreshToken"]; has {
					delete(oauth, "refreshToken")
					out, _ = json.Marshal(data)
				}
			}
		}
		_ = os.WriteFile(filepath.Join(tmp, ".credentials.json"), out, 0o600)
	}
	claudeJSON := filepath.Join(home, ".claude.json")
	if callerDir != "" {
		claudeJSON = filepath.Join(callerDir, ".claude.json")
	}
	if b := readIfPresent(claudeJSON, log); b != nil {
		_ = os.WriteFile(filepath.Join(tmp, ".claude.json"), b, 0o600)
	}
	for _, name := range []string{"settings.json", "cowork_settings.json"} {
		if b := readIfPresent(filepath.Join(src, name), log); b != nil {
			_ = os.WriteFile(filepath.Join(tmp, name), stripSettingsForResume(b), 0o600)
		}
	}
}

func readIfPresent(p string, log *slog.Logger) []byte {
	st, err := os.Stat(p)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Warn("[SessionStore] resume: skipping file", "path", p, "error", err)
		}
		return nil
	}
	if !st.Mode().IsRegular() {
		log.Warn("[SessionStore] resume: skipping file", "path", p, "error", "not a regular file")
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		log.Warn("[SessionStore] resume: skipping file", "path", p, "error", err)
		return nil
	}
	return b
}

func stripSettingsForResume(content []byte) []byte {
	var parsed map[string]any
	if json.Unmarshal([]byte(strings.TrimPrefix(string(content), "\uFEFF")), &parsed) != nil || parsed == nil {
		return content
	}
	stripped := false
	for _, k := range []string{"enabledPlugins", "extraKnownMarketplaces"} {
		if _, ok := parsed[k]; ok {
			delete(parsed, k)
			stripped = true
		}
	}
	if env, ok := parsed["env"].(map[string]any); ok {
		if _, ok := env["CLAUDE_CONFIG_DIR"]; ok {
			delete(env, "CLAUDE_CONFIG_DIR")
			stripped = true
		}
	}
	if !stripped {
		return content
	}
	b, err := json.Marshal(parsed)
	if err != nil {
		return content
	}
	return b
}

// readKeychainCredentials reads Claude Code's OAuth credentials from the
// macOS Keychain (where they live by default), or returns nil.
var readKeychainCredentials = func() []byte {
	if runtime.GOOS != "darwin" {
		return nil
	}
	name := os.Getenv("USER")
	if name == "" {
		if u, err := user.Current(); err == nil {
			name = u.Username
		} else {
			name = "claude-code-user"
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "security", "find-generic-password", "-a", name, "-w", "-s", "Claude Code-credentials").Output()
	if err != nil {
		return nil
	}
	s := strings.TrimSpace(string(out))
	if s == "" {
		return nil
	}
	return []byte(s)
}

// ---------- live mirroring ----------

const (
	mirrorMaxPendingEntries = 500
	mirrorMaxPendingBytes   = 1 << 20
	mirrorSendTimeout       = 60 * time.Second
	mirrorMaxAttempts       = 3
)

var mirrorBackoff = []time.Duration{200 * time.Millisecond, 800 * time.Millisecond}

type mirrorItem struct {
	filePath string
	entries  []map[string]any
}

// mirrorBatcher buffers transcript_mirror frames and appends them to the
// store: at each result, past the size thresholds (in the background), or
// on close. Failures are retried, then reported through onError; they never
// stop the session.
type mirrorBatcher struct {
	store       SessionStore
	projectsDir string
	onError     func(key *SessionKey, msg string)
	log         *slog.Logger
	maxEntries  int
	maxBytes    int
	sendTimeout time.Duration

	mu             sync.Mutex
	pending        []mirrorItem
	pendingEntries int
	pendingBytes   int
	flushMu        sync.Mutex // serialises drains so appends keep their order
	wg             sync.WaitGroup
}

func newMirrorBatcher(store SessionStore, projectsDir string, eager bool, log *slog.Logger, onError func(*SessionKey, string)) *mirrorBatcher {
	b := &mirrorBatcher{store: store, projectsDir: projectsDir, onError: onError, log: log, maxEntries: mirrorMaxPendingEntries, maxBytes: mirrorMaxPendingBytes, sendTimeout: mirrorSendTimeout}
	if eager {
		b.maxEntries, b.maxBytes = 0, 0
	}
	return b
}

func (b *mirrorBatcher) enqueue(filePath string, entries []map[string]any) {
	raw, _ := json.Marshal(entries)
	b.mu.Lock()
	b.pending = append(b.pending, mirrorItem{filePath, entries})
	b.pendingEntries += len(entries)
	b.pendingBytes += len(raw)
	over := b.pendingEntries > b.maxEntries || b.pendingBytes > b.maxBytes
	b.mu.Unlock()
	if over {
		b.wg.Add(1)
		go func() { defer b.wg.Done(); b.drain() }()
	}
}

func (b *mirrorBatcher) flush() { b.drain() }

func (b *mirrorBatcher) close() {
	b.wg.Wait()
	b.drain()
}

func (b *mirrorBatcher) drain() {
	b.mu.Lock()
	items := b.pending
	b.pending, b.pendingEntries, b.pendingBytes = nil, 0, 0
	b.mu.Unlock()
	type failure struct {
		key *SessionKey
		msg string
	}
	var failures []failure
	b.flushMu.Lock()
	if len(items) > 0 {
		byPath := map[string][]map[string]any{}
		var order []string
		for _, it := range items {
			if _, ok := byPath[it.filePath]; !ok {
				order = append(order, it.filePath)
			}
			byPath[it.filePath] = append(byPath[it.filePath], it.entries...)
		}
		for _, path := range order {
			entries := byPath[path]
			if len(entries) == 0 {
				continue
			}
			key := FilePathToSessionKey(path, b.projectsDir)
			if key == nil {
				b.log.Warn("[SessionStore] dropping mirror frame: filePath is not under the projects directory -- the CLI's CLAUDE_CONFIG_DIR likely differs from this process's", "filePath", path, "projectsDir", b.projectsDir)
				continue
			}
			var lastErr error
			ok := false
			for attempt := 0; attempt < mirrorMaxAttempts; attempt++ {
				if attempt > 0 {
					time.Sleep(mirrorBackoff[attempt-1])
				}
				ctx, cancel := context.WithTimeout(context.Background(), b.sendTimeout)
				done := make(chan error, 1)
				go func() { done <- b.store.Append(ctx, *key, entries) }()
				var err error
				timedOut := false
				select {
				case err = <-done:
				case <-ctx.Done():
					err, timedOut = fmt.Errorf("append timed out after %v", b.sendTimeout), true
				}
				cancel()
				if err == nil {
					ok = true
					break
				}
				lastErr = err
				if timedOut {
					break // the call may still land; a retry could duplicate it
				}
			}
			if !ok {
				b.log.Error("[SessionStore] mirror flush failed", "filePath", path, "error", lastErr)
				failures = append(failures, failure{key, lastErr.Error()})
			}
		}
	}
	b.flushMu.Unlock()
	for _, f := range failures {
		func() {
			defer func() { recover() }()
			b.onError(f.key, f.msg)
		}()
	}
}
