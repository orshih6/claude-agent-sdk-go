package claude

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// ErrSessionNotFound is returned (wrapped) when a session cannot be found.
var ErrSessionNotFound = errors.New("session not found")

// ForkSessionResult is the result of ForkSession.
type ForkSessionResult struct {
	// SessionID is the new session's UUID.
	SessionID string
}

// ForkOptions configures ForkSession and ForkSessionViaStore.
type ForkOptions struct {
	// Directory is the project path ("" searches every project, or the
	// working directory for a store).
	Directory string
	// UpToMessageID copies the transcript up to and including this message.
	UpToMessageID string
	// Title for the fork; default: the original title + " (fork)".
	Title string
}

// NewUUID returns a random (version 4) UUID.
func NewUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func isoNow() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000000Z") }

func notFound(sessionID, directory string) error {
	if directory != "" {
		return fmt.Errorf("%w: session %s not found in project directory for %s", ErrSessionNotFound, sessionID, directory)
	}
	return fmt.Errorf("%w: session %s not found", ErrSessionNotFound, sessionID)
}

// RenameSession sets a session's title by appending a custom-title entry
// (the last one wins). title is trimmed and must not be empty.
func RenameSession(sessionID, title, directory string) error {
	if !validUUID(sessionID) {
		return fmt.Errorf("invalid session_id: %s", sessionID)
	}
	t := strings.TrimSpace(title)
	if t == "" {
		return errors.New("title must be non-empty")
	}
	return appendToSession(sessionID, orderedJSON("type", "custom-title", "customTitle", t, "sessionId", sessionID)+"\n", directory)
}

// TagSession tags a session; nil clears the tag. Tags are Unicode-sanitised
// (zero-width, directional, private-use and unassigned characters removed).
func TagSession(sessionID string, tag *string, directory string) error {
	if !validUUID(sessionID) {
		return fmt.Errorf("invalid session_id: %s", sessionID)
	}
	value, err := cleanTag(tag)
	if err != nil {
		return err
	}
	return appendToSession(sessionID, orderedJSON("type", "tag", "tag", value, "sessionId", sessionID)+"\n", directory)
}

func cleanTag(tag *string) (string, error) {
	if tag == nil {
		return "", nil
	}
	s := strings.TrimSpace(sanitizeUnicode(*tag))
	if s == "" {
		return "", errors.New("tag must be non-empty (use nil to clear)")
	}
	return s, nil
}

// DeleteSession removes a session's transcript and its subagent transcripts.
// This is a hard delete; for a soft one, tag the session and filter.
func DeleteSession(sessionID, directory string) error {
	if !validUUID(sessionID) {
		return fmt.Errorf("invalid session_id: %s", sessionID)
	}
	path, _ := findSessionFileWithDir(sessionID, directory)
	if path == "" {
		return notFound(sessionID, directory)
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return notFound(sessionID, "")
		}
		return err
	}
	_ = os.RemoveAll(filepath.Join(filepath.Dir(path), sessionID))
	return nil
}

// ForkSession copies a session into a new one with fresh UUIDs, keeping the
// parentUuid chain, optionally only up to a message. The fork starts
// without undo history.
func ForkSession(sessionID string, o ForkOptions) (ForkSessionResult, error) {
	if !validUUID(sessionID) {
		return ForkSessionResult{}, fmt.Errorf("invalid session_id: %s", sessionID)
	}
	if o.UpToMessageID != "" && !validUUID(o.UpToMessageID) {
		return ForkSessionResult{}, fmt.Errorf("invalid up_to_message_id: %s", o.UpToMessageID)
	}
	path, projectDir := findSessionFileWithDir(sessionID, o.Directory)
	if path == "" {
		return ForkSessionResult{}, notFound(sessionID, o.Directory)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return ForkSessionResult{}, err
	}
	if len(content) == 0 {
		return ForkSessionResult{}, fmt.Errorf("session %s has no messages to fork", sessionID)
	}
	var raw []map[string]any
	for _, line := range strings.Split(decodeLossy(content), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) == nil && e != nil {
			raw = append(raw, e)
		}
	}
	transcript, replacements := splitForkTranscript(raw, sessionID)
	deriveTitle := func() string {
		head := decodeLossy(content[:min(len(content), liteReadBufSize)])
		tail := decodeLossy(content[max(0, len(content)-liteReadBufSize):])
		for _, v := range []string{
			extractJSONStringField(tail, "customTitle", true), extractJSONStringField(head, "customTitle", true),
			extractJSONStringField(tail, "aiTitle", true), extractJSONStringField(head, "aiTitle", true),
			extractFirstPromptFromHead(head),
		} {
			if v != "" {
				return v
			}
		}
		return ""
	}
	id, lines, err := buildForkLines(transcript, replacements, sessionID, o.UpToMessageID, o.Title, deriveTitle)
	if err != nil {
		return ForkSessionResult{}, err
	}
	f, err := os.OpenFile(filepath.Join(projectDir, id+".jsonl"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ForkSessionResult{}, err
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		return ForkSessionResult{}, err
	}
	return ForkSessionResult{SessionID: id}, nil
}

var forkTranscriptTypes = map[string]bool{"user": true, "assistant": true, "attachment": true, "system": true, "progress": true}

func splitForkTranscript(raw []map[string]any, sessionID string) ([]map[string]any, []any) {
	var transcript []map[string]any
	var replacements []any
	for _, e := range raw {
		t, _ := e["type"].(string)
		if _, ok := e["uuid"].(string); ok && forkTranscriptTypes[t] {
			transcript = append(transcript, e)
		} else if t == "content-replacement" && e["sessionId"] == sessionID {
			if r, ok := e["replacements"].([]any); ok {
				replacements = append(replacements, r...)
			}
		}
	}
	return transcript, replacements
}

// buildForkLines remaps UUIDs and returns the fork's JSONL lines.
func buildForkLines(transcript []map[string]any, replacements []any, sessionID, upTo, title string, deriveTitle func() string) (string, []string, error) {
	var kept []map[string]any
	for _, e := range transcript {
		if !truthy(e["isSidechain"]) {
			kept = append(kept, e)
		}
	}
	noMsgs := fmt.Errorf("session %s has no messages to fork", sessionID)
	if len(kept) == 0 {
		return "", nil, noMsgs
	}
	if upTo != "" {
		cut := -1
		for i, e := range kept {
			if e["uuid"] == upTo {
				cut = i
				break
			}
		}
		if cut < 0 {
			return "", nil, fmt.Errorf("message %s not found in session %s", upTo, sessionID)
		}
		kept = kept[:cut+1]
	}
	mapping := map[string]string{}
	byUUID := map[string]map[string]any{}
	for _, e := range kept {
		id := e["uuid"].(string)
		mapping[id] = NewUUID()
		byUUID[id] = e
	}
	var writable []map[string]any
	for _, e := range kept {
		if e["type"] != "progress" {
			writable = append(writable, e)
		}
	}
	if len(writable) == 0 {
		return "", nil, noMsgs
	}
	forkID := NewUUID()
	now := isoNow()
	var lines []string
	for i, orig := range writable {
		var newParent any
		pid, _ := orig["parentUuid"].(string)
		for pid != "" {
			p := byUUID[pid]
			if p == nil {
				break
			}
			if p["type"] != "progress" {
				if m, ok := mapping[pid]; ok {
					newParent = m
				}
				break
			}
			pid, _ = p["parentUuid"].(string)
		}
		ts := orig["timestamp"]
		if ts == nil || i == len(writable)-1 {
			ts = now
		}
		var logical any = orig["logicalParentUuid"]
		if lp, ok := logical.(string); ok && lp != "" {
			if m, ok := mapping[lp]; ok {
				logical = m
			} else {
				logical = nil
			}
		}
		forked := make(map[string]any, len(orig)+4)
		for k, v := range orig {
			forked[k] = v
		}
		forked["uuid"] = mapping[orig["uuid"].(string)]
		forked["parentUuid"] = newParent
		forked["logicalParentUuid"] = logical
		forked["sessionId"] = forkID
		forked["timestamp"] = ts
		forked["isSidechain"] = false
		forked["forkedFrom"] = map[string]any{"sessionId": sessionID, "messageUuid": orig["uuid"]}
		for _, k := range []string{"teamName", "agentName", "slug", "sourceToolAssistantUUID"} {
			delete(forked, k)
		}
		lines = append(lines, marshalTypeFirst(forked))
	}
	if len(replacements) > 0 {
		lines = append(lines, marshalTypeFirst(map[string]any{"type": "content-replacement", "sessionId": forkID, "replacements": replacements, "uuid": NewUUID(), "timestamp": now}))
	}
	ft := strings.TrimSpace(title)
	if ft == "" {
		d := deriveTitle()
		if d == "" {
			d = "Forked session"
		}
		ft = d + " (fork)"
	}
	lines = append(lines, marshalTypeFirst(map[string]any{"type": "custom-title", "sessionId": forkID, "customTitle": ft, "uuid": NewUUID(), "timestamp": now}))
	return forkID, lines, nil
}

// findSessionFileWithDir returns a session's non-empty transcript and its
// project directory.
func findSessionFileWithDir(sessionID, directory string) (string, string) {
	for _, c := range candidateProjectDirs(directory) {
		p := filepath.Join(c.dir, sessionID+".jsonl")
		if st, err := os.Stat(p); err == nil && st.Size() > 0 {
			return p, c.dir
		}
	}
	return "", ""
}

func appendToSession(sessionID, data, directory string) error {
	cands := candidateProjectDirs(directory)
	if directory == "" && cands == nil {
		if _, err := os.Stat(projectsDir(nil)); err != nil {
			return fmt.Errorf("%w: session %s not found (no projects directory)", ErrSessionNotFound, sessionID)
		}
	}
	for _, c := range cands {
		ok, err := tryAppend(filepath.Join(c.dir, sessionID+".jsonl"), data)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
	if directory != "" {
		return notFound(sessionID, directory)
	}
	return fmt.Errorf("%w: session %s not found in any project directory", ErrSessionNotFound, sessionID)
}

// tryAppend appends to an existing, non-empty file. It reports false when
// the file does not exist or is empty (keep searching).
func tryAppend(path, data string) (bool, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return false, nil
		}
		return false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, err
	}
	if st.Size() == 0 {
		return false, nil
	}
	_, err = f.WriteString(data)
	return err == nil, err
}

func isUnassigned(r rune) bool {
	return !unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z, unicode.C)
}

// sanitizeUnicode removes characters often used for injection: format
// (Cf), private-use (Co) and unassigned (Cn) code points, after NFKC, until
// nothing changes (at most 10 rounds).
func sanitizeUnicode(v string) string {
	cur := v
	for i := 0; i < 10; i++ {
		prev := cur
		cur = norm.NFKC.String(cur)
		cur = strings.Map(func(r rune) rune {
			if unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Co, r) || isUnassigned(r) {
				return -1
			}
			switch {
			case r >= 0x200b && r <= 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0xfeff, r >= 0xe000 && r <= 0xf8ff:
				return -1
			}
			return r
		}, cur)
		if cur == prev {
			break
		}
	}
	return cur
}

// ---------- store-backed mutations ----------

func storeKey(sessionID, directory string) SessionKey {
	return SessionKey{ProjectKey: ProjectKeyForDirectory(directory), SessionID: sessionID}
}

// RenameSessionViaStore is RenameSession for a SessionStore. directory
// derives the project key ("" = working directory).
func RenameSessionViaStore(ctx context.Context, store SessionStore, sessionID, title, directory string) error {
	if !validUUID(sessionID) {
		return fmt.Errorf("invalid session_id: %s", sessionID)
	}
	t := strings.TrimSpace(title)
	if t == "" {
		return errors.New("title must be non-empty")
	}
	return store.Append(ctx, storeKey(sessionID, directory), []map[string]any{{
		"type": "custom-title", "customTitle": t, "sessionId": sessionID, "uuid": NewUUID(), "timestamp": isoNow(),
	}})
}

// TagSessionViaStore is TagSession for a SessionStore.
func TagSessionViaStore(ctx context.Context, store SessionStore, sessionID string, tag *string, directory string) error {
	if !validUUID(sessionID) {
		return fmt.Errorf("invalid session_id: %s", sessionID)
	}
	value, err := cleanTag(tag)
	if err != nil {
		return err
	}
	return store.Append(ctx, storeKey(sessionID, directory), []map[string]any{{
		"type": "tag", "tag": value, "sessionId": sessionID, "uuid": NewUUID(), "timestamp": isoNow(),
	}})
}

// DeleteSessionViaStore deletes a session from a store. A store without
// Delete (append-only, WORM) makes this a no-op.
func DeleteSessionViaStore(ctx context.Context, store SessionStore, sessionID, directory string) error {
	if !validUUID(sessionID) {
		return fmt.Errorf("invalid session_id: %s", sessionID)
	}
	d, ok := store.(SessionDeleter)
	if !ok {
		return nil
	}
	err := d.Delete(ctx, storeKey(sessionID, directory))
	if errors.Is(err, ErrNotImplemented) {
		return nil
	}
	return err
}

// ForkSessionViaStore is ForkSession for a SessionStore: it loads the
// session, remaps it and appends the fork under a new session ID.
func ForkSessionViaStore(ctx context.Context, store SessionStore, sessionID string, o ForkOptions) (ForkSessionResult, error) {
	if !validUUID(sessionID) {
		return ForkSessionResult{}, fmt.Errorf("invalid session_id: %s", sessionID)
	}
	if o.UpToMessageID != "" && !validUUID(o.UpToMessageID) {
		return ForkSessionResult{}, fmt.Errorf("invalid up_to_message_id: %s", o.UpToMessageID)
	}
	key := storeKey(sessionID, o.Directory)
	loaded, err := store.Load(ctx, key)
	if err != nil {
		return ForkSessionResult{}, err
	}
	if len(loaded) == 0 {
		return ForkSessionResult{}, notFound(sessionID, "")
	}
	transcript, replacements := splitForkTranscript(loaded, sessionID)
	id, lines, err := buildForkLines(transcript, replacements, sessionID, o.UpToMessageID, o.Title, func() string { return deriveTitleFromEntries(loaded) })
	if err != nil {
		return ForkSessionResult{}, err
	}
	entries := make([]map[string]any, 0, len(lines))
	for _, l := range lines {
		var m map[string]any
		_ = json.Unmarshal([]byte(l), &m)
		entries = append(entries, m)
	}
	if err := store.Append(ctx, SessionKey{ProjectKey: key.ProjectKey, SessionID: id}, entries); err != nil {
		return ForkSessionResult{}, err
	}
	return ForkSessionResult{SessionID: id}, nil
}

func deriveTitleFromEntries(raw []map[string]any) string {
	custom, ai := "", ""
	for _, e := range raw {
		if s, ok := e["customTitle"].(string); ok && s != "" {
			custom = s
		}
		if s, ok := e["aiTitle"].(string); ok && s != "" {
			ai = s
		}
	}
	if custom != "" {
		return custom
	}
	if ai != "" {
		return ai
	}
	var b strings.Builder
	for _, e := range raw {
		b.WriteString(compactJSON(e))
		b.WriteByte('\n')
	}
	return extractFirstPromptFromHead(b.String())
}

// orderedJSON writes a JSON object with keys in the given order (key, value,
// key, value, ...), byte-for-byte what the official SDKs write.
func orderedJSON(kv ...any) string {
	var b strings.Builder
	b.WriteByte('{')
	for i := 0; i+1 < len(kv); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(compactJSON(kv[i]))
		b.WriteByte(':')
		b.WriteString(compactJSON(kv[i+1]))
	}
	b.WriteByte('}')
	return b.String()
}
