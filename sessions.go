package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// SessionInfo is a session's metadata, from ListSessions or GetSessionInfo.
// It is read from the transcript's head and tail, without a full parse.
type SessionInfo struct {
	SessionID string
	// Summary is the display title: custom title, AI title, last prompt,
	// summary or first prompt, whichever is found first.
	Summary string
	// LastModified is in milliseconds since the epoch.
	LastModified int64
	// FileSize is the transcript size in bytes (0 when unknown, e.g. from a
	// session store).
	FileSize    int64
	CustomTitle string
	FirstPrompt string
	GitBranch   string
	Cwd         string
	Tag         string
	// CreatedAt is in milliseconds since the epoch, from the first
	// timestamp in the transcript (0 when unknown).
	CreatedAt int64
}

// SessionMessage is a user or assistant message read back from a session
// transcript.
type SessionMessage struct {
	Type      string // "user" or "assistant"
	UUID      string
	SessionID string
	// Message is the raw API message (role, content, ...).
	Message any
	// ParentToolUseID is set on subagent messages: the Agent tool call in the
	// parent session that spawned the subagent.
	ParentToolUseID string
	// ParentAgentID is set on messages of a nested subagent.
	ParentAgentID string
}

const (
	liteReadBufSize    = 65536
	maxSanitizedLength = 200
)

var (
	uuidRe            = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	skipFirstPromptRe = regexp.MustCompile(`^(?:<local-command-stdout>|<session-start-hook>|<tick>|<goal>|\[Request interrupted by user[^\]]*\]|\s*<ide_opened_file>[\s\S]*</ide_opened_file>\s*$|\s*<ide_selection>[\s\S]*</ide_selection>\s*$)`)
	commandNameRe     = regexp.MustCompile(`<command-name>(.*?)</command-name>`)
)

func validUUID(s string) bool { return uuidRe.MatchString(s) }

// simpleHash is the CLI's 32-bit string hash in base 36, used for long
// project directory names.
func simpleHash(s string) string {
	var h int32
	for _, r := range s {
		h = (h << 5) - h + int32(r)
	}
	n := int64(h)
	if n < 0 {
		n = -n
	}
	if n == 0 {
		return "0"
	}
	const digits = "0123456789abcdefghijklmnopqrstuvwxyz"
	var out []byte
	for n > 0 {
		out = append([]byte{digits[n%36]}, out...)
		n /= 36
	}
	return string(out)
}

// sanitizePath makes a path a directory name the way Claude Code does:
// every non-alphanumeric character becomes "-", and names over 200
// characters are cut and given a hash suffix.
func sanitizePath(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	s := b.String()
	if len(s) <= maxSanitizedLength {
		return s
	}
	return s[:maxSanitizedLength] + "-" + simpleHash(name)
}

func claudeConfigHomeDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return norm.NFC.String(d)
	}
	home, _ := os.UserHomeDir()
	return norm.NFC.String(filepath.Join(home, ".claude"))
}

func projectsDir(envOverride map[string]string) string {
	if d := envOverride["CLAUDE_CONFIG_DIR"]; d != "" {
		return filepath.Join(norm.NFC.String(d), "projects")
	}
	return filepath.Join(claudeConfigHomeDir(), "projects")
}

func canonicalizePath(d string) string {
	if abs, err := filepath.Abs(d); err == nil {
		d = abs
	}
	if r, err := filepath.EvalSymlinks(d); err == nil {
		d = r
	}
	return norm.NFC.String(d)
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// findProjectDir finds the project directory of a path, tolerating the
// hash differences of long paths.
func findProjectDir(projectPath string) string {
	exact := filepath.Join(projectsDir(nil), sanitizePath(projectPath))
	if isDir(exact) {
		return exact
	}
	sanitized := sanitizePath(projectPath)
	if len(sanitized) <= maxSanitizedLength {
		return ""
	}
	prefix := sanitized[:maxSanitizedLength]
	entries, err := os.ReadDir(projectsDir(nil))
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), prefix+"-") {
			return filepath.Join(projectsDir(nil), e.Name())
		}
	}
	return ""
}

// ProjectKeyForDirectory returns the session store project key of a
// directory ("" = the working directory): the same sanitised name Claude
// Code gives the directory under ~/.claude/projects.
func ProjectKeyForDirectory(directory string) string {
	if directory == "" {
		directory = "."
	}
	return sanitizePath(canonicalizePath(directory))
}

func unescapeJSONString(raw string) string {
	if !strings.Contains(raw, `\`) {
		return raw
	}
	var s string
	if err := json.Unmarshal([]byte(`"`+raw+`"`), &s); err != nil {
		return raw
	}
	return s
}

// extractJSONStringField finds "key":"value" without a full parse (works on
// truncated text). last picks the last occurrence.
func extractJSONStringField(text, key string, last bool) string {
	found, value := false, ""
	for _, pattern := range []string{`"` + key + `":"`, `"` + key + `": "`} {
		from := 0
		for {
			idx := strings.Index(text[from:], pattern)
			if idx < 0 {
				break
			}
			start := from + idx + len(pattern)
			i := start
			for i < len(text) {
				if text[i] == '\\' {
					i += 2
					continue
				}
				if text[i] == '"' {
					v := unescapeJSONString(text[start:i])
					if !last {
						return v
					}
					found, value = true, v
					break
				}
				i++
			}
			from = i + 1
			if from >= len(text) {
				break
			}
		}
	}
	if found {
		return value
	}
	return ""
}

func extractFirstPromptFromHead(head string) string {
	commandFallback := ""
	for _, line := range strings.Split(head, "\n") {
		if !strings.Contains(line, `"type":"user"`) && !strings.Contains(line, `"type": "user"`) {
			continue
		}
		if strings.Contains(line, `"tool_result"`) ||
			strings.Contains(line, `"isMeta":true`) || strings.Contains(line, `"isMeta": true`) ||
			strings.Contains(line, `"isCompactSummary":true`) || strings.Contains(line, `"isCompactSummary": true`) {
			continue
		}
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["type"] != "user" {
			continue
		}
		msg, ok := entry["message"].(map[string]any)
		if !ok {
			continue
		}
		var texts []string
		switch c := msg["content"].(type) {
		case string:
			texts = append(texts, c)
		case []any:
			for _, b := range c {
				if bm, ok := b.(map[string]any); ok && bm["type"] == "text" {
					if t, ok := bm["text"].(string); ok {
						texts = append(texts, t)
					}
				}
			}
		}
		for _, raw := range texts {
			result := strings.TrimSpace(strings.ReplaceAll(raw, "\n", " "))
			if result == "" {
				continue
			}
			if m := commandNameRe.FindStringSubmatch(result); m != nil {
				if commandFallback == "" {
					commandFallback = m[1]
				}
				continue
			}
			if skipFirstPromptRe.MatchString(result) {
				continue
			}
			if r := []rune(result); len(r) > 200 {
				result = strings.TrimRightFunc(string(r[:200]), unicode.IsSpace) + "…"
			}
			return result
		}
	}
	return commandFallback
}

type liteSession struct {
	mtime int64
	size  int64
	head  string
	tail  string
}

func readSessionLite(path string) *liteSession {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil
	}
	size := st.Size()
	buf := make([]byte, liteReadBufSize)
	n, _ := f.Read(buf)
	if n == 0 {
		return nil
	}
	l := &liteSession{mtime: st.ModTime().UnixMilli(), size: size, head: decodeLossy(buf[:n])}
	if off := size - liteReadBufSize; off > 0 {
		tb := make([]byte, liteReadBufSize)
		m, _ := f.ReadAt(tb, off)
		l.tail = decodeLossy(tb[:m])
	} else {
		l.tail = l.head
	}
	return l
}

func decodeLossy(b []byte) string { return strings.ToValidUTF8(string(b), "�") }

func jsonlToLite(jsonl string, mtime int64) *liteSession {
	b := []byte(jsonl)
	l := &liteSession{mtime: mtime, size: int64(len(b))}
	l.head = decodeLossy(b[:min(len(b), liteReadBufSize)])
	if len(b) > liteReadBufSize {
		l.tail = decodeLossy(b[len(b)-liteReadBufSize:])
	} else {
		l.tail = l.head
	}
	return l
}

// parseISOTime parses the CLI's ISO-8601 timestamps.
func parseISOTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func parseSessionInfoFromLite(sessionID string, l *liteSession, projectPath string) *SessionInfo {
	head, tail := l.head, l.tail
	firstLine := head
	if i := strings.IndexByte(head, '\n'); i >= 0 {
		firstLine = head[:i]
	}
	if strings.Contains(firstLine, `"isSidechain":true`) || strings.Contains(firstLine, `"isSidechain": true`) {
		return nil
	}
	first := func(vals ...func() string) string {
		for _, v := range vals {
			if s := v(); s != "" {
				return s
			}
		}
		return ""
	}
	customTitle := first(
		func() string { return extractJSONStringField(tail, "customTitle", true) },
		func() string { return extractJSONStringField(head, "customTitle", true) },
		func() string { return extractJSONStringField(tail, "aiTitle", true) },
		func() string { return extractJSONStringField(head, "aiTitle", true) },
	)
	firstPrompt := extractFirstPromptFromHead(head)
	summary := first(
		func() string { return customTitle },
		func() string { return extractJSONStringField(tail, "lastPrompt", true) },
		func() string { return extractJSONStringField(tail, "summary", true) },
		func() string { return firstPrompt },
	)
	if summary == "" {
		return nil
	}
	info := &SessionInfo{
		SessionID: sessionID, Summary: summary, LastModified: l.mtime, FileSize: l.size,
		CustomTitle: customTitle, FirstPrompt: firstPrompt,
		GitBranch: first(
			func() string { return extractJSONStringField(tail, "gitBranch", true) },
			func() string { return extractJSONStringField(head, "gitBranch", false) },
		),
		Cwd: first(func() string { return extractJSONStringField(head, "cwd", false) }, func() string { return projectPath }),
	}
	lines := strings.Split(tail, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], `{"type":"tag"`) {
			info.Tag = extractJSONStringField(lines[i], "tag", true)
			break
		}
	}
	if ts := extractJSONStringField(head, "timestamp", false); ts != "" {
		if t, ok := parseISOTime(ts); ok {
			info.CreatedAt = t.UnixMilli()
		}
	}
	return info
}

func readSessionsFromDir(projectDir, projectPath string) []SessionInfo {
	entries, err := os.ReadDir(projectDir)
	if err != nil {
		return nil
	}
	var out []SessionInfo
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		id := strings.TrimSuffix(name, ".jsonl")
		if !validUUID(id) {
			continue
		}
		l := readSessionLite(filepath.Join(projectDir, name))
		if l == nil {
			continue
		}
		if info := parseSessionInfoFromLite(id, l, projectPath); info != nil {
			out = append(out, *info)
		}
	}
	return out
}

func dedupeSessions(sessions []SessionInfo) []SessionInfo {
	byID := map[string]SessionInfo{}
	var order []string
	for _, s := range sessions {
		ex, ok := byID[s.SessionID]
		if !ok {
			order = append(order, s.SessionID)
		}
		if !ok || s.LastModified > ex.LastModified {
			byID[s.SessionID] = s
		}
	}
	out := make([]SessionInfo, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	return out
}

func sortLimitOffset(sessions []SessionInfo, limit, offset int) []SessionInfo {
	sort.SliceStable(sessions, func(i, j int) bool { return sessions[i].LastModified > sessions[j].LastModified })
	if offset > 0 {
		if offset >= len(sessions) {
			return []SessionInfo{}
		}
		sessions = sessions[offset:]
	}
	if limit > 0 && limit < len(sessions) {
		sessions = sessions[:limit]
	}
	if sessions == nil {
		sessions = []SessionInfo{}
	}
	return sessions
}

// worktreePaths lists the git worktrees of the repository containing cwd.
func worktreePaths(cwd string) []string {
	cmd := exec.Command("git", "worktree", "list", "--porcelain")
	cmd.Dir = cwd
	done := make(chan struct{})
	var out []byte
	var err error
	go func() { out, err = cmd.Output(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		if cmd.Process != nil {
			cmd.Process.Kill()
		}
		<-done
		return nil
	}
	if err != nil {
		return nil
	}
	var paths []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "worktree ") {
			paths = append(paths, norm.NFC.String(strings.TrimPrefix(line, "worktree ")))
		}
	}
	return paths
}

// ListSessionsOptions configures ListSessions.
type ListSessionsOptions struct {
	// Directory lists the sessions of this project (and, unless
	// ExcludeWorktrees, its git worktrees). Empty lists every project.
	Directory string
	// Limit is the most sessions to return (0 = all).
	Limit int
	// Offset skips this many sessions of the sorted result.
	Offset int
	// ExcludeWorktrees scans only Directory, not its git worktrees.
	ExcludeWorktrees bool
}

// ListSessions lists sessions from Claude Code's local transcripts
// (~/.claude/projects, or CLAUDE_CONFIG_DIR), newest first.
func ListSessions(o ListSessionsOptions) []SessionInfo {
	if o.Directory == "" {
		dirs, err := os.ReadDir(projectsDir(nil))
		if err != nil {
			return []SessionInfo{}
		}
		var all []SessionInfo
		for _, d := range dirs {
			if d.IsDir() {
				all = append(all, readSessionsFromDir(filepath.Join(projectsDir(nil), d.Name()), "")...)
			}
		}
		return sortLimitOffset(dedupeSessions(all), o.Limit, o.Offset)
	}
	canonical := canonicalizePath(o.Directory)
	var wts []string
	if !o.ExcludeWorktrees {
		wts = worktreePaths(canonical)
	}
	if len(wts) <= 1 {
		pd := findProjectDir(canonical)
		if pd == "" {
			return []SessionInfo{}
		}
		return sortLimitOffset(readSessionsFromDir(pd, canonical), o.Limit, o.Offset)
	}
	caseInsensitive := runtime.GOOS == "windows"
	type wt struct{ path, prefix string }
	var indexed []wt
	for _, w := range wts {
		p := sanitizePath(w)
		if caseInsensitive {
			p = strings.ToLower(p)
		}
		indexed = append(indexed, wt{w, p})
	}
	sort.SliceStable(indexed, func(i, j int) bool { return len(indexed[i].prefix) > len(indexed[j].prefix) })
	dirents, err := os.ReadDir(projectsDir(nil))
	if err != nil {
		pd := findProjectDir(canonical)
		if pd == "" {
			return []SessionInfo{}
		}
		return sortLimitOffset(readSessionsFromDir(pd, canonical), o.Limit, o.Offset)
	}
	var all []SessionInfo
	seen := map[string]bool{}
	if pd := findProjectDir(canonical); pd != "" {
		base := filepath.Base(pd)
		if caseInsensitive {
			base = strings.ToLower(base)
		}
		seen[base] = true
		all = append(all, readSessionsFromDir(pd, canonical)...)
	}
	for _, e := range dirents {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if caseInsensitive {
			name = strings.ToLower(name)
		}
		if seen[name] {
			continue
		}
		for _, w := range indexed {
			if name == w.prefix || (len(w.prefix) >= maxSanitizedLength && strings.HasPrefix(name, w.prefix+"-")) {
				seen[name] = true
				all = append(all, readSessionsFromDir(filepath.Join(projectsDir(nil), e.Name()), w.path)...)
				break
			}
		}
	}
	return sortLimitOffset(dedupeSessions(all), o.Limit, o.Offset)
}

// candidateProjectDirs returns the project directories a session of
// directory may live in: the directory's own, then its worktrees'. With no
// directory, every project directory.
func candidateProjectDirs(directory string) []struct{ dir, projectPath string } {
	var out []struct{ dir, projectPath string }
	if directory != "" {
		canonical := canonicalizePath(directory)
		if pd := findProjectDir(canonical); pd != "" {
			out = append(out, struct{ dir, projectPath string }{pd, canonical})
		}
		for _, w := range worktreePaths(canonical) {
			if w == canonical {
				continue
			}
			if pd := findProjectDir(w); pd != "" {
				out = append(out, struct{ dir, projectPath string }{pd, w})
			}
		}
		return out
	}
	dirs, err := os.ReadDir(projectsDir(nil))
	if err != nil {
		return nil
	}
	for _, d := range dirs {
		if d.IsDir() {
			out = append(out, struct{ dir, projectPath string }{filepath.Join(projectsDir(nil), d.Name()), ""})
		}
	}
	return out
}

// GetSessionInfo reads one session's metadata. directory is the project
// path ("" searches every project). It returns nil if the session is not
// found, is a sidechain, or has no summary.
func GetSessionInfo(sessionID, directory string) *SessionInfo {
	if !validUUID(sessionID) {
		return nil
	}
	for _, c := range candidateProjectDirs(directory) {
		if l := readSessionLite(filepath.Join(c.dir, sessionID+".jsonl")); l != nil {
			return parseSessionInfoFromLite(sessionID, l, c.projectPath)
		}
	}
	return nil
}

// resolveSessionFilePath finds a session's non-empty transcript file.
func resolveSessionFilePath(sessionID, directory string) string {
	for _, c := range candidateProjectDirs(directory) {
		p := filepath.Join(c.dir, sessionID+".jsonl")
		if st, err := os.Stat(p); err == nil && st.Size() > 0 {
			return p
		}
	}
	return ""
}

func readSessionFile(sessionID, directory string) string {
	p := resolveSessionFilePath(sessionID, directory)
	if p == "" {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return string(b)
}

type tentry = map[string]any

var transcriptEntryTypes = map[string]bool{"user": true, "assistant": true, "progress": true, "system": true, "attachment": true}

func parseTranscriptEntries(content string) []tentry {
	var out []tentry
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) != nil || e == nil {
			continue
		}
		if t, _ := e["type"].(string); transcriptEntryTypes[t] {
			if _, ok := e["uuid"].(string); ok {
				out = append(out, e)
			}
		}
	}
	return out
}

func filterTranscriptEntries(entries []map[string]any) []tentry {
	var out []tentry
	for _, e := range entries {
		if t, _ := e["type"].(string); transcriptEntryTypes[t] {
			if _, ok := e["uuid"].(string); ok {
				out = append(out, e)
			}
		}
	}
	return out
}

func euuid(e tentry) string   { s, _ := e["uuid"].(string); return s }
func eparent(e tentry) string { s, _ := e["parentUuid"].(string); return s }
func etype(e tentry) string   { s, _ := e["type"].(string); return s }
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	}
	return true
}

func buildConversationChain(entries []tentry) []tentry {
	if len(entries) == 0 {
		return nil
	}
	byUUID := map[string]tentry{}
	var order []string // insertion order of byUUID keys (last write wins position of first insert)
	index := map[string]int{}
	for i, e := range entries {
		id := euuid(e)
		if _, ok := byUUID[id]; !ok {
			order = append(order, id)
		}
		byUUID[id] = e
		index[id] = i
	}
	parents := map[string]bool{}
	for _, e := range entries {
		if p := eparent(e); p != "" {
			parents[p] = true
		}
	}
	var leaves []tentry
	for _, t := range entries {
		if parents[euuid(t)] {
			continue
		}
		seen := map[string]bool{}
		for cur := t; cur != nil; {
			id := euuid(cur)
			if seen[id] {
				break
			}
			seen[id] = true
			if ty := etype(cur); ty == "user" || ty == "assistant" {
				leaves = append(leaves, cur)
				break
			}
			p := eparent(cur)
			if p == "" {
				break
			}
			cur = byUUID[p]
		}
	}
	if len(leaves) == 0 {
		return nil
	}
	var main []tentry
	for _, l := range leaves {
		if !truthy(l["isSidechain"]) && !truthy(l["teamName"]) && !truthy(l["isMeta"]) {
			main = append(main, l)
		}
	}
	pick := func(c []tentry) tentry {
		best, bi := c[0], index[euuid(c[0])]
		for _, x := range c[1:] {
			if xi := index[euuid(x)]; xi > bi {
				best, bi = x, xi
			}
		}
		return best
	}
	var leaf tentry
	if len(main) > 0 {
		leaf = pick(main)
	} else {
		leaf = pick(leaves)
	}
	var chain []tentry
	seen := map[string]bool{}
	for cur := leaf; cur != nil; {
		id := euuid(cur)
		if seen[id] {
			break
		}
		seen[id] = true
		chain = append(chain, cur)
		p := eparent(cur)
		if p == "" {
			break
		}
		cur = byUUID[p]
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return recoverOrphanedParallelToolResults(byUUID, order, chain, seen)
}

func assistantMessageID(e tentry) string {
	if etype(e) != "assistant" {
		return ""
	}
	m, _ := e["message"].(map[string]any)
	id, _ := m["id"].(string)
	return id
}

func contentBlockIDs(e tentry, blockType, idField string) []string {
	m, _ := e["message"].(map[string]any)
	content, _ := m["content"].([]any)
	var ids []string
	for _, b := range content {
		if bm, ok := b.(map[string]any); ok && bm["type"] == blockType {
			if id, ok := bm[idField].(string); ok {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func isToolResultEntry(e tentry) bool {
	if etype(e) != "user" || eparent(e) == "" {
		return false
	}
	m, _ := e["message"].(map[string]any)
	content, _ := m["content"].([]any)
	for _, b := range content {
		if bm, ok := b.(map[string]any); ok && bm["type"] == "tool_result" {
			return true
		}
	}
	return false
}

func sameWriter(a, b tentry) bool {
	return truthy(a["isSidechain"]) == truthy(b["isSidechain"]) && jsonRepr(a["agentId"]) == jsonRepr(b["agentId"])
}

func timestampKey(e tentry) string { s, _ := e["timestamp"].(string); return s }

// recoverOrphanedParallelToolResults puts back the tool calls and results of
// a turn that ran tools in parallel, which the parentUuid walk leaves off the
// chain (see the Python SDK for the full explanation).
func recoverOrphanedParallelToolResults(byUUID map[string]tentry, order []string, chain []tentry, seen map[string]bool) []tentry {
	var chainAssistants []tentry
	for _, e := range chain {
		if etype(e) == "assistant" {
			chainAssistants = append(chainAssistants, e)
		}
	}
	if len(chainAssistants) == 0 {
		return chain
	}
	anchor := map[string]tentry{}
	for _, e := range chainAssistants {
		if id := assistantMessageID(e); id != "" {
			anchor[id] = e
		}
	}
	if len(anchor) == 0 {
		return chain
	}
	siblings := map[string][]tentry{}
	type owner struct{ e tentry }
	callOwner := map[string]*owner{} // nil value = ambiguous
	var toolResults []tentry
	for _, id := range order {
		e := byUUID[id]
		if mid := assistantMessageID(e); mid != "" {
			siblings[mid] = append(siblings[mid], e)
			for _, call := range contentBlockIDs(e, "tool_use", "id") {
				o, exists := callOwner[call]
				if !exists {
					callOwner[call] = &owner{e}
					continue
				}
				if o != nil && assistantMessageID(o.e) == mid {
					callOwner[call] = &owner{e}
				} else {
					callOwner[call] = nil
				}
			}
		} else if isToolResultEntry(e) {
			toolResults = append(toolResults, e)
		}
	}
	resultsBy := map[string][]tentry{}
	for _, r := range toolResults {
		resultsBy[eparent(r)] = append(resultsBy[eparent(r)], r)
		if src, ok := r["sourceToolAssistantUUID"].(string); ok {
			if se := byUUID[src]; se != nil && sameWriter(r, se) {
				resultsBy[src] = append(resultsBy[src], r)
			}
		}
		for _, call := range contentBlockIDs(r, "tool_result", "tool_use_id") {
			if o := callOwner[call]; o != nil && sameWriter(r, o.e) {
				resultsBy[euuid(o.e)] = append(resultsBy[euuid(o.e)], r)
			}
		}
	}
	var answeredOnChain map[string]bool
	var filePos map[string]int
	processed := map[string]bool{}
	inserts := map[string][]tentry{}
	for _, a := range chainAssistants {
		mid := assistantMessageID(a)
		if mid == "" || processed[mid] {
			continue
		}
		processed[mid] = true
		group := siblings[mid]
		if group == nil {
			group = []tentry{a}
		}
		members := map[string]bool{}
		for _, m := range group {
			members[euuid(m)] = true
		}
		var orphSiblings, orphResults, strays []tentry
		for _, m := range group {
			if !seen[euuid(m)] {
				orphSiblings = append(orphSiblings, m)
			}
		}
		collected := map[string]bool{}
		for _, m := range group {
			for _, r := range resultsBy[euuid(m)] {
				id := euuid(r)
				if seen[id] || collected[id] {
					continue
				}
				collected[id] = true
				if members[eparent(r)] {
					orphResults = append(orphResults, r)
				} else {
					strays = append(strays, r)
				}
			}
		}
		if len(strays) > 0 {
			if answeredOnChain == nil {
				answeredOnChain = map[string]bool{}
				for _, e := range chain {
					for _, c := range contentBlockIDs(e, "tool_result", "tool_use_id") {
						answeredOnChain[c] = true
					}
				}
				filePos = map[string]int{}
				for i, id := range order {
					filePos[id] = i
				}
			}
			answered := map[string]bool{}
			for k := range answeredOnChain {
				answered[k] = true
			}
			for _, r := range orphResults {
				for _, c := range contentBlockIDs(r, "tool_result", "tool_use_id") {
					answered[c] = true
				}
			}
			sort.SliceStable(strays, func(i, j int) bool { return filePos[euuid(strays[i])] < filePos[euuid(strays[j])] })
			for _, r := range strays {
				calls := contentBlockIDs(r, "tool_result", "tool_use_id")
				open := false
				for _, c := range calls {
					if o := callOwner[c]; !answered[c] && o != nil && members[euuid(o.e)] {
						open = true
						break
					}
				}
				if !open {
					continue
				}
				for _, c := range calls {
					answered[c] = true
				}
				orphResults = append(orphResults, r)
			}
		}
		if len(orphSiblings) == 0 && len(orphResults) == 0 {
			continue
		}
		sort.SliceStable(orphSiblings, func(i, j int) bool { return timestampKey(orphSiblings[i]) < timestampKey(orphSiblings[j]) })
		sort.SliceStable(orphResults, func(i, j int) bool { return timestampKey(orphResults[i]) < timestampKey(orphResults[j]) })
		recovered := append(orphSiblings, orphResults...)
		for _, e := range recovered {
			seen[euuid(e)] = true
		}
		inserts[euuid(anchor[mid])] = recovered
	}
	if len(inserts) == 0 {
		return chain
	}
	var out []tentry
	for _, e := range chain {
		out = append(out, e)
		out = append(out, inserts[euuid(e)]...)
	}
	return out
}

func isVisibleMessage(e tentry) bool {
	t := etype(e)
	if t != "user" && t != "assistant" {
		return false
	}
	return !truthy(e["isMeta"]) && !truthy(e["isSidechain"]) && !truthy(e["teamName"])
}

func toSessionMessage(e tentry, parentToolUseID, parentAgentID string) SessionMessage {
	t := "assistant"
	if etype(e) == "user" {
		t = "user"
	}
	sid, _ := e["sessionId"].(string)
	return SessionMessage{Type: t, UUID: euuid(e), SessionID: sid, Message: e["message"], ParentToolUseID: parentToolUseID, ParentAgentID: parentAgentID}
}

func pageMessages(msgs []SessionMessage, limit, offset int) []SessionMessage {
	if msgs == nil {
		msgs = []SessionMessage{}
	}
	if offset < 0 {
		offset = 0
	}
	if offset > len(msgs) {
		offset = len(msgs)
	}
	if limit > 0 {
		end := min(offset+limit, len(msgs))
		return msgs[offset:end]
	}
	return msgs[offset:]
}

func entriesToSessionMessages(entries []tentry, limit, offset int) []SessionMessage {
	var msgs []SessionMessage
	for _, e := range buildConversationChain(entries) {
		if isVisibleMessage(e) {
			msgs = append(msgs, toSessionMessage(e, "", ""))
		}
	}
	return pageMessages(msgs, limit, offset)
}

// GetSessionMessages reads a session's user and assistant messages in
// order. A turn that ran tools in parallel is returned whole. directory is
// the project path ("" searches every project); limit 0 means all.
func GetSessionMessages(sessionID, directory string, limit, offset int) []SessionMessage {
	if !validUUID(sessionID) {
		return []SessionMessage{}
	}
	content := readSessionFile(sessionID, directory)
	if content == "" {
		return []SessionMessage{}
	}
	return entriesToSessionMessages(parseTranscriptEntries(content), limit, offset)
}

func resolveSubagentsDir(sessionID, directory string) string {
	p := resolveSessionFilePath(sessionID, directory)
	if p == "" {
		return ""
	}
	return filepath.Join(strings.TrimSuffix(p, ".jsonl"), "subagents")
}

type agentFile struct{ id, path string }

func collectAgentFiles(base string) []agentFile {
	var out []agentFile
	var walk func(string)
	walk = func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			name := e.Name()
			p := filepath.Join(dir, name)
			if e.Type().IsRegular() && strings.HasPrefix(name, "agent-") && strings.HasSuffix(name, ".jsonl") {
				out = append(out, agentFile{strings.TrimSuffix(strings.TrimPrefix(name, "agent-"), ".jsonl"), p})
			} else if e.IsDir() {
				walk(p)
			}
		}
	}
	walk(base)
	return out
}

// ListSubagents lists the IDs of a session's subagents.
func ListSubagents(sessionID, directory string) []string {
	out := []string{}
	if !validUUID(sessionID) {
		return out
	}
	dir := resolveSubagentsDir(sessionID, directory)
	if dir == "" {
		return out
	}
	for _, f := range collectAgentFiles(dir) {
		out = append(out, f.id)
	}
	return out
}

func buildSubagentChain(entries []tentry) []tentry {
	if len(entries) == 0 {
		return nil
	}
	byUUID := map[string]tentry{}
	for _, e := range entries {
		byUUID[euuid(e)] = e
	}
	var leaf tentry
	for i := len(entries) - 1; i >= 0; i-- {
		if t := etype(entries[i]); t == "user" || t == "assistant" {
			leaf = entries[i]
			break
		}
	}
	if leaf == nil {
		return nil
	}
	var chain []tentry
	seen := map[string]bool{}
	for cur := leaf; cur != nil; {
		id := euuid(cur)
		if seen[id] {
			break
		}
		seen[id] = true
		chain = append(chain, cur)
		p := eparent(cur)
		if p == "" {
			break
		}
		cur = byUUID[p]
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}

func agentMetadataSidecarPath(transcript string) string {
	return strings.TrimSuffix(transcript, ".jsonl") + ".meta.json"
}

func readAgentMetadataSidecar(transcript string) map[string]any {
	b, err := os.ReadFile(agentMetadataSidecarPath(transcript))
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return m
}

func parentIDsFromAgentMetadata(meta map[string]any) (string, string) {
	if meta == nil {
		return "", ""
	}
	t, _ := meta["toolUseId"].(string)
	p, _ := meta["parentAgentId"].(string)
	return t, p
}

func entriesToSubagentMessages(entries []tentry, limit, offset int, parentToolUseID, parentAgentID string) []SessionMessage {
	var msgs []SessionMessage
	for _, e := range buildSubagentChain(entries) {
		if t := etype(e); t == "user" || t == "assistant" {
			msgs = append(msgs, toSessionMessage(e, parentToolUseID, parentAgentID))
		}
	}
	return pageMessages(msgs, limit, offset)
}

// GetSubagentMessages reads a subagent's messages. Each carries the Agent
// tool call that spawned it (ParentToolUseID), from the transcript's
// .meta.json sidecar when present.
func GetSubagentMessages(sessionID, agentID, directory string, limit, offset int) []SessionMessage {
	if !validUUID(sessionID) || agentID == "" {
		return []SessionMessage{}
	}
	dir := resolveSubagentsDir(sessionID, directory)
	if dir == "" {
		return []SessionMessage{}
	}
	var match string
	for _, f := range collectAgentFiles(dir) {
		if f.id == agentID {
			match = f.path
			break
		}
	}
	if match == "" {
		return []SessionMessage{}
	}
	b, err := os.ReadFile(match)
	if err != nil || len(b) == 0 {
		return []SessionMessage{}
	}
	tool, parent := parentIDsFromAgentMetadata(readAgentMetadataSidecar(match))
	return entriesToSubagentMessages(parseTranscriptEntries(string(b)), limit, offset, tool, parent)
}

// entriesToJSONL serialises store entries as JSONL with "type" first, the
// byte shape the CLI writes (the lite parser looks for {"type":"tag" at the
// start of a line).
func entriesToJSONL(entries []map[string]any) string {
	var buf bytes.Buffer
	for _, e := range entries {
		buf.WriteString(marshalTypeFirst(e))
		buf.WriteByte('\n')
	}
	return buf.String()
}

func marshalTypeFirst(e map[string]any) string {
	t, ok := e["type"]
	if !ok {
		return compactJSON(e)
	}
	rest := make(map[string]any, len(e))
	for k, v := range e {
		if k != "type" {
			rest[k] = v
		}
	}
	tb, _ := json.Marshal(t)
	r := compactJSON(rest)
	if r == "{}" {
		return `{"type":` + string(tb) + `}`
	}
	return `{"type":` + string(tb) + "," + r[1:]
}

func compactJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimRight(buf.String(), "\n")
}

func mtimeFromJSONLTail(jsonl string) int64 {
	trimmed := strings.TrimRightFunc(jsonl, unicode.IsSpace)
	last := trimmed[strings.LastIndexByte(trimmed, '\n')+1:]
	var obj map[string]any
	if json.Unmarshal([]byte(last), &obj) == nil {
		if ts, ok := obj["timestamp"].(string); ok {
			if t, ok := parseISOTime(ts); ok {
				return t.UnixMilli()
			}
		}
	}
	return time.Now().UnixMilli()
}
