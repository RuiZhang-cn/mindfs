package gitview

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	VcsKindGit = "git"
	VcsKindSvn = "svn"
)

// ErrNotSvnWorkingCopy is returned by SVN-only operations on a directory that
// is not inside an SVN working copy.
var ErrNotSvnWorkingCopy = errors.New("not an svn working copy")

// SvnRunner executes one svn subcommand in dir and returns its stdout.
type SvnRunner func(ctx context.Context, dir string, args ...string) ([]byte, error)

var (
	svnRunnerMu sync.RWMutex
	svnRunner   SvnRunner = defaultSvnRunner

	// Probe misses reuse the git miss TTL so plain directories do not respawn
	// svn on every directory refresh.
	svnProbeMisses sync.Map // dir -> time.Time (miss expiry)
	// Probe hits are cached briefly: status, history and /api/dirs all probe.
	svnProbeHits sync.Map // dir -> svnProbeHit
)

const svnProbeHitTTL = 30 * time.Second

type svnProbeHit struct {
	ctx    svnContext
	expiry time.Time
}

// SetSvnRunnerForTest swaps the svn process runner and clears probe caches.
// It returns a function restoring the previous runner. Intended for tests only.
func SetSvnRunnerForTest(fn SvnRunner) func() {
	svnRunnerMu.Lock()
	prev := svnRunner
	svnRunner = fn
	svnRunnerMu.Unlock()
	resetSvnProbeCache()
	return func() {
		svnRunnerMu.Lock()
		svnRunner = prev
		svnRunnerMu.Unlock()
		resetSvnProbeCache()
	}
}

// MarkNotGitRepoForTest records dir as a git probe miss so tests of the SVN
// path do not depend on the host git. It returns a cleanup function.
func MarkNotGitRepoForTest(dir string) func() {
	key := normalizeProbeRoot(dir)
	gitProbeMisses.Store(key, time.Now().Add(time.Hour))
	return func() { gitProbeMisses.Delete(key) }
}

func resetSvnProbeCache() {
	svnProbeMisses.Range(func(key, _ any) bool { svnProbeMisses.Delete(key); return true })
	svnProbeHits.Range(func(key, _ any) bool { svnProbeHits.Delete(key); return true })
	subRepoProbeCache.Range(func(key, _ any) bool { subRepoProbeCache.Delete(key); return true })
}

func runSvn(ctx context.Context, dir string, args ...string) ([]byte, error) {
	svnRunnerMu.RLock()
	fn := svnRunner
	svnRunnerMu.RUnlock()
	return fn(ctx, dir, args...)
}

func defaultSvnRunner(ctx context.Context, dir string, args ...string) ([]byte, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, "svn", args...)
	cmd.Dir = dir
	configureGitCommand(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, formatGitError(err, stderr.Bytes())
	}
	return stdout.Bytes(), nil
}

type svnContext struct {
	wcRoot   string
	rootPath string
	relURL   string // repository-relative URL of rootPath, e.g. ^/trunk
}

func isSvnNotWorkingCopyError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "e155007") || strings.Contains(msg, "not a working copy") ||
		strings.Contains(msg, "e155010") || strings.Contains(msg, "executable file not found")
}

func normalizeProbeRoot(rootPath string) string {
	rootPath = filepath.Clean(strings.TrimSpace(rootPath))
	if resolved, err := filepath.EvalSymlinks(rootPath); err == nil {
		rootPath = filepath.Clean(resolved)
	}
	return rootPath
}

func decodeSvnRelativeURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.Contains(trimmed, "%") {
		return trimmed
	}
	decoded, err := url.PathUnescape(trimmed)
	if err != nil || !utf8.ValidString(decoded) {
		return trimmed
	}
	return decoded
}

// loadSvnContext probes rootPath with `svn info`. It never reads .svn itself.
func loadSvnContext(ctx context.Context, rootPath string) (svnContext, bool) {
	rootPath = normalizeProbeRoot(rootPath)
	if rootPath == "" || rootPath == "." {
		return svnContext{}, false
	}
	now := time.Now()
	if value, ok := svnProbeHits.Load(rootPath); ok {
		if hit, ok := value.(svnProbeHit); ok && now.Before(hit.expiry) {
			return hit.ctx, true
		}
		svnProbeHits.Delete(rootPath)
	}
	if value, ok := svnProbeMisses.Load(rootPath); ok {
		if until, ok := value.(time.Time); ok && now.Before(until) {
			return svnContext{}, false
		}
		svnProbeMisses.Delete(rootPath)
	}
	if info, err := os.Stat(rootPath); err != nil || !info.IsDir() {
		return svnContext{}, false
	}
	out, err := runSvn(ctx, rootPath, "info", "--show-item", "wc-root", "--non-interactive")
	wcRoot := strings.TrimSpace(string(out))
	if err != nil || wcRoot == "" {
		if err == nil || isSvnNotWorkingCopyError(err) {
			svnProbeMisses.Store(rootPath, now.Add(gitProbeMissTTL))
		} else {
			log.Printf("[svn] probe.error dir=%q err=%v", rootPath, err)
		}
		return svnContext{}, false
	}
	relURL := ""
	if rel, err := runSvn(ctx, rootPath, "info", "--show-item", "relative-url", "--non-interactive"); err == nil {
		relURL = decodeSvnRelativeURL(string(rel))
	}
	result := svnContext{wcRoot: filepath.Clean(wcRoot), rootPath: rootPath, relURL: relURL}
	svnProbeHits.Store(rootPath, svnProbeHit{ctx: result, expiry: now.Add(svnProbeHitTTL)})
	return result, true
}

// HasSvnWorkingCopy reports whether rootPath is inside an SVN working copy.
func HasSvnWorkingCopy(ctx context.Context, rootPath string) bool {
	_, ok := loadSvnContext(ctx, rootPath)
	return ok
}

// DetectVCS returns VcsKindGit, VcsKindSvn or "" for rootPath.
func DetectVCS(ctx context.Context, rootPath string) string {
	if ok, err := HasRepo(ctx, rootPath); err == nil && ok {
		return VcsKindGit
	}
	if HasSvnWorkingCopy(ctx, rootPath) {
		return VcsKindSvn
	}
	return ""
}

// gitUnavailable reports whether a git failure means "try SVN instead".
func gitUnavailable(err error) bool {
	return err != nil && (errors.Is(err, exec.ErrNotFound) || isNotRepoError(err))
}

// ---- status ----

type svnStatusXML struct {
	Targets     []svnStatusGroup `xml:"target"`
	Changelists []svnStatusGroup `xml:"changelist"`
}

type svnStatusGroup struct {
	Entries []svnStatusEntry `xml:"entry"`
}

type svnStatusEntry struct {
	Path     string `xml:"path,attr"`
	WCStatus struct {
		Item           string `xml:"item,attr"`
		Props          string `xml:"props,attr"`
		TreeConflicted string `xml:"tree-conflicted,attr"`
	} `xml:"wc-status"`
}

type svnStatusRecord struct {
	Path   string
	Status string
}

func parseSvnStatusXML(data []byte) ([]svnStatusRecord, error) {
	var doc svnStatusXML
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("invalid svn status xml: %w", err)
	}
	records := make([]svnStatusRecord, 0)
	seen := map[string]struct{}{}
	groups := append(append([]svnStatusGroup{}, doc.Targets...), doc.Changelists...)
	for _, group := range groups {
		for _, entry := range group.Entries {
			path := strings.TrimSuffix(filepath.ToSlash(strings.TrimSpace(entry.Path)), "/")
			if path == "" || path == "." {
				continue
			}
			code := svnStatusCode(entry.WCStatus.Item, entry.WCStatus.Props, entry.WCStatus.TreeConflicted == "true")
			if code == "" {
				continue
			}
			if _, ok := seen[path]; ok {
				continue
			}
			seen[path] = struct{}{}
			records = append(records, svnStatusRecord{Path: path, Status: code})
		}
	}
	return records, nil
}

func svnStatusCode(item, props string, treeConflicted bool) string {
	if treeConflicted {
		return "U"
	}
	switch item {
	case "modified", "replaced":
		return "M"
	case "added":
		return "A"
	case "deleted":
		return "D"
	case "missing":
		return "!"
	case "conflicted":
		return "U"
	}
	switch props {
	case "modified":
		return "M"
	case "conflicted":
		return "U"
	}
	return ""
}

func hasSvnMetaSegment(path string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == ".svn" {
			return true
		}
	}
	return false
}

func (s svnContext) statusItems(ctx context.Context) ([]StatusItem, error) {
	out, err := runSvn(ctx, s.rootPath, "status", "-q", "--xml", "--non-interactive")
	if err != nil {
		return nil, err
	}
	records, err := parseSvnStatusXML(out)
	if err != nil {
		return nil, err
	}
	needDiffStats := false
	for _, record := range records {
		if record.Status == "M" || record.Status == "D" || record.Status == "U" {
			needDiffStats = true
			break
		}
	}
	stats := map[string][2]int{}
	if needDiffStats {
		if diffOut, err := runSvn(ctx, s.rootPath, "diff", "--non-interactive", "--internal-diff"); err == nil {
			stats = svnDiffStatsByFile(normalizeSvnDiff(decodeGitDiffOutput(diffOut, "")))
		}
	}
	items := make([]StatusItem, 0, len(records))
	for _, record := range records {
		if shouldIgnoreStatusPath(record.Path) || hasSvnMetaSegment(record.Path) {
			continue
		}
		item := StatusItem{Path: record.Path, Status: record.Status, Staged: false}
		target := filepath.Join(s.rootPath, filepath.FromSlash(record.Path))
		switch record.Status {
		case "A":
			if info, err := os.Stat(target); err == nil && info.IsDir() {
				item.IsDir = true
			} else if lines, err := countFileLines(target); err == nil {
				item.Additions = lines
			}
		default:
			if stat, ok := stats[record.Path]; ok {
				item.Additions, item.Deletions = stat[0], stat[1]
			}
		}
		items = append(items, item)
	}
	return items, nil
}

func (s svnContext) inspectStatus(ctx context.Context) (StatusResult, error) {
	items, err := s.statusItems(ctx)
	if err != nil {
		return StatusResult{}, err
	}
	return StatusResult{
		Available:  true,
		VcsKind:    VcsKindSvn,
		Branch:     s.relURL,
		DirtyCount: len(items),
		Items:      items,
	}, nil
}

// ---- diff ----

// normalizeSvnDiff rewrites `svn diff` output into git-style headers so the web
// diff viewer can reuse its parser: "Index: X" + "====" becomes
// "diff --git a/X b/X" and property-change sections are dropped.
func normalizeSvnDiff(content string) string {
	if content == "" {
		return ""
	}
	lines := strings.Split(content, "\n")
	out := make([]string, 0, len(lines))
	afterIndex := false
	inProps := false
	for _, raw := range lines {
		header := strings.TrimRight(raw, "\r")
		if strings.HasPrefix(header, "Index: ") {
			path := filepath.ToSlash(strings.TrimSpace(strings.TrimPrefix(header, "Index: ")))
			out = append(out, "diff --git a/"+path+" b/"+path)
			afterIndex = true
			inProps = false
			continue
		}
		if afterIndex && len(header) >= 10 && strings.Trim(header, "=") == "" {
			afterIndex = false
			continue
		}
		afterIndex = false
		if strings.HasPrefix(header, "Property changes on: ") {
			inProps = true
			continue
		}
		if inProps {
			continue
		}
		if strings.HasPrefix(header, "--- ") || strings.HasPrefix(header, "+++ ") || strings.HasPrefix(header, "@@ ") {
			out = append(out, header)
			continue
		}
		out = append(out, raw)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

// svnDiffStatsByFile counts +/- hunk lines per file in a normalized diff.
func svnDiffStatsByFile(content string) map[string][2]int {
	result := map[string][2]int{}
	current := ""
	inHunk := false
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, "diff --git a/") {
			rest := strings.TrimPrefix(line, "diff --git a/")
			if idx := strings.LastIndex(rest, " b/"); idx >= 0 {
				rest = rest[:idx]
			}
			current = rest
			inHunk = false
			if _, ok := result[current]; !ok {
				result[current] = [2]int{}
			}
			continue
		}
		if current == "" {
			continue
		}
		if strings.HasPrefix(line, "@@ ") {
			inHunk = true
			continue
		}
		if !inHunk {
			continue
		}
		stat := result[current]
		if strings.HasPrefix(line, "+") {
			stat[0]++
		} else if strings.HasPrefix(line, "-") {
			stat[1]++
		}
		result[current] = stat
	}
	return result
}

func diffStats(content string) (int, int) {
	adds, dels := 0, 0
	for _, stat := range svnDiffStatsByFile(content) {
		adds += stat[0]
		dels += stat[1]
	}
	return adds, dels
}

// extractSvnDiffSection returns the normalized diff section for one file.
func extractSvnDiffSection(content, relPath string) string {
	header := "diff --git a/" + relPath + " b/" + relPath
	lines := strings.Split(content, "\n")
	start := -1
	for i, line := range lines {
		if line == header {
			start = i
			break
		}
	}
	if start < 0 {
		return ""
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "diff --git a/") {
			end = i
			break
		}
	}
	return strings.TrimRight(strings.Join(lines[start:end], "\n"), "\n")
}

// buildNewFileUnifiedDiff renders an untracked file as an all-added unified diff.
func buildNewFileUnifiedDiff(relPath string, data []byte) (string, int) {
	header := "diff --git a/" + relPath + " b/" + relPath + "\nnew file\n--- /dev/null\n+++ b/" + relPath
	if len(data) == 0 {
		return header, 0
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return header + "\nBinary file " + relPath + " differs", 0
	}
	text := string(data)
	if !utf8.ValidString(text) {
		text = decodeGitDiffOutput(data, filepath.Ext(relPath))
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	noNewline := !strings.HasSuffix(text, "\n")
	text = strings.TrimSuffix(text, "\n")
	lines := strings.Split(text, "\n")
	var b strings.Builder
	b.WriteString(header)
	fmt.Fprintf(&b, "\n@@ -0,0 +1,%d @@", len(lines))
	for _, line := range lines {
		b.WriteString("\n+")
		b.WriteString(line)
	}
	if noNewline {
		b.WriteString("\n\\ No newline at end of file")
	}
	return b.String(), len(lines)
}

const svnUntrackedDiffMaxBytes = 5 << 20

func (s svnContext) readDiff(ctx context.Context, relPath string) (DiffResult, error) {
	items, err := s.statusItems(ctx)
	if err != nil {
		return DiffResult{}, err
	}
	relPath = strings.TrimSuffix(filepath.ToSlash(strings.TrimSpace(relPath)), "/")
	var matched *StatusItem
	for i := range items {
		if items[i].Path == relPath {
			matched = &items[i]
			break
		}
	}
	if matched == nil {
		return DiffResult{}, errors.New("svn diff not found for path")
	}
	result := DiffResult{Path: matched.Path, Status: matched.Status, VcsKind: VcsKindSvn}
	if matched.IsDir {
		return result, nil
	}
	target := filepath.Join(s.rootPath, filepath.FromSlash(matched.Path))
	out, err := runSvn(ctx, s.rootPath, "diff", "--non-interactive", "--internal-diff", "--", filepath.FromSlash(matched.Path))
	content := ""
	if err == nil {
		content = normalizeSvnDiff(decodeGitDiffOutput(out, filepath.Ext(matched.Path)))
	}
	if matched.Status == "A" && (err != nil || strings.TrimSpace(content) == "") {
		info, statErr := os.Stat(target)
		if statErr != nil {
			if err != nil {
				return DiffResult{}, err
			}
			return DiffResult{}, statErr
		}
		if info.Size() > svnUntrackedDiffMaxBytes {
			result.Content = "diff --git a/" + matched.Path + " b/" + matched.Path + "\nnew file\nFile too large to display"
			return result, nil
		}
		data, readErr := os.ReadFile(target)
		if readErr != nil {
			return DiffResult{}, readErr
		}
		newContent, adds := buildNewFileUnifiedDiff(matched.Path, data)
		result.Content = newContent
		result.Additions = adds
		return result, nil
	}
	if err != nil {
		if matched.Status == "!" {
			return result, nil
		}
		return DiffResult{}, err
	}
	result.Content = content
	result.Additions, result.Deletions = diffStats(content)
	return result, nil
}

// ---- history ----

type svnLogXML struct {
	Entries []svnLogEntry `xml:"logentry"`
}

type svnLogEntry struct {
	Revision string `xml:"revision,attr"`
	Date     string `xml:"date"`
	Msg      string `xml:"msg"`
	Paths    []struct {
		Action   string `xml:"action,attr"`
		Kind     string `xml:"kind,attr"`
		CopyFrom string `xml:"copyfrom-path,attr"`
		Path     string `xml:",chardata"`
	} `xml:"paths>path"`
}

func parseSvnLogXML(data []byte) ([]svnLogEntry, error) {
	var doc svnLogXML
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("invalid svn log xml: %w", err)
	}
	return doc.Entries, nil
}

func svnLogEntryToHistoryItem(entry svnLogEntry) (HistoryItem, bool) {
	rev := strings.TrimSpace(entry.Revision)
	if rev == "" {
		return HistoryItem{}, false
	}
	message := ""
	for _, line := range strings.Split(strings.ReplaceAll(entry.Msg, "\r\n", "\n"), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			message = trimmed
			break
		}
	}
	commitTime := strings.TrimSpace(entry.Date)
	if parsed, err := time.Parse(time.RFC3339Nano, commitTime); err == nil {
		commitTime = parsed.UTC().Format(time.RFC3339)
	}
	// Author is intentionally not mapped: never expose committer identities.
	return HistoryItem{Hash: "r" + rev, Message: message, CommitTime: commitTime, Remote: true}, true
}

func parseSvnRevision(value string) (int, bool) {
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(strings.TrimPrefix(value, "r"), "R")
	rev, err := strconv.Atoi(value)
	if err != nil || rev <= 0 {
		return 0, false
	}
	return rev, true
}

func (s svnContext) listHistory(ctx context.Context, limit int, beforeCommit, afterCommit string) (HistoryResult, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	beforeCommit = strings.TrimSpace(beforeCommit)
	afterCommit = strings.TrimSpace(afterCommit)
	args := []string{"log", "--xml", "-l", strconv.Itoa(limit + 1), "-v", "--non-interactive"}
	afterRev := 0
	if beforeCommit != "" {
		rev, ok := parseSvnRevision(beforeCommit)
		if !ok {
			return HistoryResult{Available: true, VcsKind: VcsKindSvn, Items: []HistoryItem{}, CommitMissing: true}, nil
		}
		if rev <= 1 {
			return HistoryResult{Available: true, VcsKind: VcsKindSvn, Items: []HistoryItem{}}, nil
		}
		args = append(args, "-r", fmt.Sprintf("%d:1", rev-1))
	} else if afterCommit != "" {
		rev, ok := parseSvnRevision(afterCommit)
		if !ok {
			return HistoryResult{Available: true, VcsKind: VcsKindSvn, Items: []HistoryItem{}, CommitMissing: true}, nil
		}
		afterRev = rev
	}
	out, err := runSvn(ctx, s.rootPath, args...)
	if err != nil {
		return HistoryResult{}, err
	}
	entries, err := parseSvnLogXML(out)
	if err != nil {
		return HistoryResult{}, err
	}
	items := make([]HistoryItem, 0, len(entries))
	for _, entry := range entries {
		if afterRev > 0 {
			if rev, ok := parseSvnRevision(entry.Revision); !ok || rev <= afterRev {
				continue
			}
		}
		if item, ok := svnLogEntryToHistoryItem(entry); ok {
			items = append(items, item)
		}
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	return HistoryResult{Available: true, VcsKind: VcsKindSvn, Items: items, HasMore: hasMore}, nil
}

// repoPathPrefix returns the repository path of rootPath ("/trunk/sub").
func (s svnContext) repoPathPrefix() string {
	rel := strings.TrimSpace(s.relURL)
	rel = strings.TrimPrefix(rel, "^")
	rel = "/" + strings.Trim(rel, "/")
	return rel
}

func (s svnContext) fromRepoPath(repoPath string) string {
	repoPath = "/" + strings.Trim(filepath.ToSlash(strings.TrimSpace(repoPath)), "/")
	prefix := s.repoPathPrefix()
	if prefix == "/" {
		return strings.TrimPrefix(repoPath, "/")
	}
	if repoPath == prefix {
		return ""
	}
	if !strings.HasPrefix(repoPath, prefix+"/") {
		return ""
	}
	return strings.TrimPrefix(repoPath, prefix+"/")
}

func (s svnContext) commitDiff(ctx context.Context, rev int) (string, error) {
	out, err := runSvn(ctx, s.rootPath, "diff", "-c", strconv.Itoa(rev), "--non-interactive", "--internal-diff")
	if err != nil {
		return "", err
	}
	return normalizeSvnDiff(decodeGitDiffOutput(out, "")), nil
}

func (s svnContext) commitEntry(ctx context.Context, rev int) (svnLogEntry, error) {
	out, err := runSvn(ctx, s.rootPath, "log", "--xml", "-v", "-r", strconv.Itoa(rev), "--non-interactive")
	if err != nil {
		return svnLogEntry{}, err
	}
	entries, err := parseSvnLogXML(out)
	if err != nil {
		return svnLogEntry{}, err
	}
	if len(entries) == 0 {
		return svnLogEntry{}, errors.New("commit not found")
	}
	return entries[0], nil
}

func svnActionStatus(action string) string {
	switch strings.ToUpper(strings.TrimSpace(action)) {
	case "A":
		return "A"
	case "D":
		return "D"
	default:
		return "M"
	}
}

func (s svnContext) commitFiles(ctx context.Context, commit string) (CommitFilesResult, error) {
	rev, ok := parseSvnRevision(commit)
	if !ok {
		return CommitFilesResult{}, errors.New("commit not found")
	}
	entry, err := s.commitEntry(ctx, rev)
	if err != nil {
		return CommitFilesResult{}, err
	}
	stats := map[string][2]int{}
	if content, err := s.commitDiff(ctx, rev); err == nil {
		stats = svnDiffStatsByFile(content)
	}
	items := make([]StatusItem, 0, len(entry.Paths))
	for _, changed := range entry.Paths {
		if changed.Kind == "dir" {
			continue
		}
		path := s.fromRepoPath(changed.Path)
		if path == "" {
			continue
		}
		item := StatusItem{Path: path, Status: svnActionStatus(changed.Action)}
		if changed.CopyFrom != "" {
			item.OldPath = s.fromRepoPath(changed.CopyFrom)
		}
		if stat, ok := stats[path]; ok {
			item.Additions, item.Deletions = stat[0], stat[1]
		}
		items = append(items, item)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	return CommitFilesResult{Commit: "r" + strconv.Itoa(rev), VcsKind: VcsKindSvn, Items: items}, nil
}

func (s svnContext) readCommitDiff(ctx context.Context, commit, relPath string) (DiffResult, error) {
	rev, ok := parseSvnRevision(commit)
	if !ok {
		return DiffResult{}, errors.New("commit not found")
	}
	path := strings.TrimSuffix(filepath.ToSlash(strings.TrimSpace(relPath)), "/")
	if path == "" {
		return DiffResult{}, errors.New("path required")
	}
	files, err := s.commitFiles(ctx, commit)
	if err != nil {
		return DiffResult{}, err
	}
	var matched *StatusItem
	for i := range files.Items {
		if files.Items[i].Path == path {
			matched = &files.Items[i]
			break
		}
	}
	if matched == nil {
		return DiffResult{}, errors.New("svn commit diff not found for path")
	}
	content, err := s.commitDiff(ctx, rev)
	if err != nil {
		return DiffResult{}, err
	}
	section := extractSvnDiffSection(content, path)
	adds, dels := diffStats(section)
	return DiffResult{
		Path:      path,
		OldPath:   matched.OldPath,
		Status:    matched.Status,
		Additions: adds,
		Deletions: dels,
		Content:   section,
		VcsKind:   VcsKindSvn,
	}, nil
}
