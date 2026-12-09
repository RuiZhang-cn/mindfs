package llmstat

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	agentOMP         = "omp"
	stopReasonError  = "error"
	sourceMessage    = "message"
	sourceModelUsage = "model_usage"
	maxLineBytes     = 8 << 20
	ingestBatchSize  = 200
	secretPatternTxt = `(?i)(sk-[a-z0-9_\-]{8,}|bearer\s+[a-z0-9._\-]{8,})`
	maxErrorRunes    = 600
	headBytes        = int64(4096)
)

var secretPattern = regexp.MustCompile(secretPatternTxt)

var timeoutPattern = regexp.MustCompile(`(?i)(timed? ?out|timeout|deadline exceeded|etimedout)`)

type rawEntry struct {
	Type          string          `json:"type"`
	ID            string          `json:"id"`
	Timestamp     json.RawMessage `json:"timestamp"`
	CWD           string          `json:"cwd"`
	ParentSession string          `json:"parentSession"`
	Title         string          `json:"title"`
	Message       *rawMessage     `json:"message"`
	Purpose       string          `json:"purpose"`
	API           string          `json:"api"`
	Provider      string          `json:"provider"`
	Model         string          `json:"model"`
	Usage         *rawUsage       `json:"usage"`
	StopReason    string          `json:"stopReason"`
	TokensBefore  int64           `json:"tokensBefore"`
	TokensAfter   int64           `json:"tokensAfter"`
	Method        string          `json:"method"`
}

// lineRecord is what one JSONL entry contributes: session metadata, a model
// call, a compaction, or nothing.
type lineRecord struct {
	hasMeta         bool
	folder          string
	agentSessionID  string
	parentSessionID string
	sessionTitle    string
	request         *Request
	compaction      *Compaction
}

type rawMessage struct {
	Role         string    `json:"role"`
	API          string    `json:"api"`
	Provider     string    `json:"provider"`
	Model        string    `json:"model"`
	Usage        *rawUsage `json:"usage"`
	StopReason   string    `json:"stopReason"`
	Timestamp    int64     `json:"timestamp"`
	CompletedAt  int64     `json:"completedAt"`
	Duration     float64   `json:"duration"`
	TTFT         float64   `json:"ttft"`
	ErrorMessage string    `json:"errorMessage"`
	CredentialID int64     `json:"credentialId"`
}

type rawUsage struct {
	Input           int64   `json:"input"`
	Output          int64   `json:"output"`
	CacheRead       int64   `json:"cacheRead"`
	CacheWrite      int64   `json:"cacheWrite"`
	ReasoningTokens int64   `json:"reasoningTokens"`
	Cost            rawCost `json:"cost"`
}

type rawCost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
	Total      float64 `json:"total"`
}

type ingestCursor struct {
	size            int64
	mtime           int64
	offset          int64
	folder          string
	agentSessionID  string
	parentSessionID string
	sessionTitle    string
	fingerprint     string
	fingerprintLen  int64
	hasRow          bool
}

// Ingest scans every OMP session file and Antigravity conversation DB and
// appends records that are new since the previous pass. It blocks while another
// pass holds the lock.
func (s *Store) Ingest(ctx context.Context) (IngestResult, error) {
	if s == nil || s.db == nil {
		return IngestResult{}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ingestLocked(ctx)
}

// TryIngest runs one pass only when no other ingest is running. The bool
// reports whether this call did the work, so a manual refresh can answer
// "already in progress" instead of queueing behind a full backfill.
func (s *Store) TryIngest(ctx context.Context) (IngestResult, bool, error) {
	if s == nil || s.db == nil {
		return IngestResult{}, false, nil
	}
	if !s.mu.TryLock() {
		return IngestResult{}, false, nil
	}
	defer s.mu.Unlock()
	result, err := s.ingestLocked(ctx)
	return result, true, err
}

func (s *Store) ingestLocked(ctx context.Context) (IngestResult, error) {
	var result IngestResult
	if s.sessionsDir == "" && s.agyDir == "" {
		// Nothing to scan, but retention still has to run.
		pruned, err := s.prune(ctx)
		result.Pruned = pruned
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}

	if s.sessionsDir != "" {
		paths, err := listSessionFiles(s.sessionsDir)
		if err != nil {
			return result, err
		}
		result.ScannedFiles += len(paths)

		for _, filePath := range paths {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			parsed, inserted, bad, err := s.ingestFile(ctx, filePath)
			if err != nil {
				logf("ingest.file_error path=%s err=%v", filePath, err)
				continue
			}
			if parsed {
				result.ParsedFiles++
			}
			result.Inserted += inserted
			result.BadLines += bad
		}
		if err := s.dropStaleCursorsWithPrefix(ctx, paths, false); err != nil {
			logf("ingest.cursor_cleanup_error err=%v", err)
		}
	}

	if s.agyDir != "" {
		if err := s.ingestAntigravityLocked(ctx, &result); err != nil {
			logf("ingest.agy_error err=%v", err)
		}
	}

	pruned, err := s.prune(ctx)
	if err != nil {
		logf("ingest.prune_error err=%v", err)
	}
	result.Pruned = pruned
	return result, nil
}

// listSessionFiles returns every session transcript, treating a missing root as
// empty so retention and stale-cursor cleanup still run.
func listSessionFiles(dir string) ([]string, error) {
	info, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	var out []string
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if strings.EqualFold(filepath.Ext(path), ".jsonl") {
			out = append(out, path)
		}
		return nil
	})
	return out, err
}

func (s *Store) loadCursor(ctx context.Context, rel string) (ingestCursor, error) {
	cursor := ingestCursor{}
	err := s.db.QueryRowContext(ctx,
		`SELECT size, mtime_ms, offset, folder, agent_session_id, parent_session_id, session_title, fingerprint, fingerprint_len FROM llm_ingest_files WHERE path = ?`, rel).
		Scan(&cursor.size, &cursor.mtime, &cursor.offset, &cursor.folder, &cursor.agentSessionID, &cursor.parentSessionID, &cursor.sessionTitle, &cursor.fingerprint, &cursor.fingerprintLen)
	if err == nil {
		cursor.hasRow = true
		return cursor, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return cursor, nil
	}
	return cursor, err
}

// ingestFile reads the bytes appended since the stored offset.
func (s *Store) ingestFile(ctx context.Context, filePath string) (bool, int64, int64, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return false, 0, 0, err
	}
	rel, err := filepath.Rel(s.sessionsDir, filePath)
	if err != nil {
		rel = filePath
	}
	rel = filepath.ToSlash(rel)

	cursor, err := s.loadCursor(ctx, rel)
	if err != nil {
		return false, 0, 0, err
	}
	size := info.Size()
	mtimeMS := info.ModTime().UTC().UnixMilli()
	if cursor.hasRow && size == cursor.size && mtimeMS == cursor.mtime {
		return false, 0, 0, nil
	}

	file, err := os.Open(filePath)
	if err != nil {
		return false, 0, 0, err
	}
	defer file.Close()

	fingerprint, fingerprintLen, err := fileFingerprint(file, size)
	if err != nil {
		return false, 0, 0, err
	}
	// The hash covers the whole file below headBytes and its head above that.
	// Comparing it only when both passes hashed the same span keeps an append
	// from looking like a rewrite, while a same-length rewrite of a small file
	// (a fresh session's first turns) is still caught.
	rewritten := cursor.hasRow && cursor.fingerprint != "" &&
		cursor.fingerprintLen == fingerprintLen && cursor.fingerprint != fingerprint
	offset := cursor.offset
	if !cursor.hasRow || size < offset || rewritten || !startsAtLineBoundary(file, offset) {
		// Shrunk, rewritten, or truncated at a non-boundary byte: start over so a
		// half line never becomes the first record of the next pass.
		offset = 0
		cursor.folder = ""
		cursor.agentSessionID = ""
		cursor.parentSessionID = ""
		cursor.sessionTitle = ""
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return false, 0, 0, err
	}

	relParts := strings.Split(rel, "/")
	isSubagentFile := len(relParts) > 2
	subagentParentID := ""
	if isSubagentFile {
		subagentParentID = extractSessionUUIDFromName(relParts[1])
	}
	fallbackAgentSessionID := extractSessionUUIDFromName(rel)

	reader := bufio.NewReaderSize(io.LimitReader(file, size-offset), 1<<20)
	consumed := offset
	folder := cursor.folder
	agentSessionID := cursor.agentSessionID
	parentSessionID := cursor.parentSessionID
	sessionTitle := cursor.sessionTitle
	var inserted, bad int64
	batch := make([]Request, 0, ingestBatchSize)
	var compactions []Compaction

	effectiveSessionID := func() string {
		if isSubagentFile && subagentParentID != "" {
			return subagentParentID
		}
		if agentSessionID != "" {
			return agentSessionID
		}
		return fallbackAgentSessionID
	}

	flush := func() error {
		if len(compactions) > 0 {
			if err := s.insertCompactions(ctx, compactions); err != nil {
				return err
			}
			compactions = compactions[:0]
		}
		if len(batch) == 0 {
			return nil
		}
		n, err := s.insertBatch(ctx, batch)
		inserted += n
		batch = batch[:0]
		return err
	}

	for {
		payload, complete, overlong, read, readErr := readLine(reader, maxLineBytes)
		if complete {
			consumed += read
			if overlong {
				bad++
			} else if len(payload) > 0 {
				record, err := parseLine(payload, rel, folder)
				switch {
				case err != nil:
					bad++
				case record.hasMeta:
					if record.folder != "" {
						folder = record.folder
					}
					if record.agentSessionID != "" && !(isSubagentFile && subagentParentID != "") {
						agentSessionID = record.agentSessionID
					}
					if record.parentSessionID != "" && !isSubagentFile {
						parentSessionID = record.parentSessionID
					}
					if record.sessionTitle != "" {
						sessionTitle = record.sessionTitle
					}
				case record.compaction != nil:
					compactions = append(compactions, *record.compaction)
				case record.request != nil:
					req := *record.request
					req.Agent = agentOMP
					req.AgentSessionID = effectiveSessionID()
					batch = append(batch, req)
					if len(batch) >= ingestBatchSize {
						if err := flush(); err != nil {
							return false, inserted, bad, err
						}
					}
				}
			}
		}
		if readErr != nil || !complete {
			// A trailing line without a newline is still being written; leave
			// every byte of it for the next pass.
			break
		}
	}
	if err := flush(); err != nil {
		return false, inserted, bad, err
	}

	savedSessionID := effectiveSessionID()
	if isSubagentFile && subagentParentID != "" {
		parentSessionID = ""
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO llm_ingest_files (path, size, mtime_ms, offset, folder, agent_session_id, parent_session_id, session_title, fingerprint, fingerprint_len, last_scan_ms)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(path) DO UPDATE SET
	size = excluded.size,
	mtime_ms = excluded.mtime_ms,
	offset = excluded.offset,
	folder = excluded.folder,
	agent_session_id = excluded.agent_session_id,
	parent_session_id = excluded.parent_session_id,
	session_title = excluded.session_title,
	fingerprint = excluded.fingerprint,
	fingerprint_len = excluded.fingerprint_len,
	last_scan_ms = excluded.last_scan_ms`,
		rel, size, mtimeMS, consumed, folder, savedSessionID, parentSessionID, sessionTitle, fingerprint, fingerprintLen, s.now().UTC().UnixMilli())
	if err != nil {
		return false, inserted, bad, err
	}
	return true, inserted, bad, nil
}

// fileFingerprint hashes the head of the file. Comparing it across passes
// catches a rewrite that kept the previous length, which a size check cannot.
func fileFingerprint(file *os.File, size int64) (string, int64, error) {
	head := headBytes
	if size < head {
		head = size
	}
	if head <= 0 {
		return "empty", 0, nil
	}
	buf := make([]byte, head)
	if _, err := file.ReadAt(buf, 0); err != nil && !errors.Is(err, io.EOF) {
		return "", 0, err
	}
	sum := fnv.New64a()
	if _, err := sum.Write(buf); err != nil {
		return "", 0, err
	}
	return strconv.FormatUint(sum.Sum64(), 16), head, nil
}

// startsAtLineBoundary reports whether offset is a record boundary. Checking the
// byte before the offset catches a file rewritten in place to a length that is
// not shorter than the previous one.
func startsAtLineBoundary(file *os.File, offset int64) bool {
	if offset <= 0 {
		return true
	}
	buf := make([]byte, 1)
	n, _ := file.ReadAt(buf, offset-1)
	if n != 1 {
		return false
	}
	return buf[0] == '\n'
}

// readLine returns one line without its terminator. Payload accumulates up to
// limit bytes; a longer line is flagged through overlong and its remainder is
// drained and discarded, so the caller counts it as bad instead of parsing a
// truncated record.
func readLine(reader *bufio.Reader, limit int) ([]byte, bool, bool, int64, error) {
	var (
		out      []byte
		consumed int64
		overflow bool
	)
	for {
		chunk, err := reader.ReadSlice('\n')
		consumed += int64(len(chunk))
		complete := len(chunk) > 0 && chunk[len(chunk)-1] == '\n'
		body := chunk
		if complete {
			body = chunk[:len(chunk)-1]
		}
		if !overflow {
			if len(out)+len(body) > limit {
				overflow = true
				out = nil
			} else {
				out = append(out, body...)
			}
		}
		if complete {
			if overflow {
				return nil, true, true, consumed, nil
			}
			return trimCR(out), true, false, consumed, nil
		}
		if err != nil {
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			return nil, false, false, consumed, err
		}
	}
}

func trimCR(line []byte) []byte {
	if len(line) > 0 && line[len(line)-1] == '\r' {
		return line[:len(line)-1]
	}
	return line
}

// dropStaleCursorsWithPrefix forgets files that no longer exist for either OMP
// cursors or Antigravity (`agy:`) cursors without deleting the other source.
// cclaude session rows (`cclaude:`) are not files and are never touched.
func (s *Store) dropStaleCursorsWithPrefix(ctx context.Context, paths []string, isAgy bool) error {
	if len(paths) == 0 {
		return nil
	}
	keep := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		if isAgy {
			keep[p] = struct{}{}
			continue
		}
		rel, err := filepath.Rel(s.sessionsDir, p)
		if err != nil {
			rel = p
		}
		keep[filepath.ToSlash(rel)] = struct{}{}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT path FROM llm_ingest_files`)
	if err != nil {
		return err
	}
	var stale []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return err
		}
		if strings.HasPrefix(p, cclaudeCursorPrefix) || strings.HasPrefix(p, "agy:") != isAgy {
			continue
		}
		if _, ok := keep[p]; !ok {
			stale = append(stale, p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, p := range stale {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM llm_ingest_files WHERE path = ?`, p); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) insertBatch(ctx context.Context, batch []Request) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var inserted int64
	for _, req := range batch {
		res, err := tx.ExecContext(ctx, insertRequestSQL,
			req.ID, req.SessionFile, req.Folder, req.Source, req.Agent, req.AgentSessionID,
			req.Timestamp, req.CompletedAt,
			req.Provider, req.Model, req.API,
			req.InputTokens, req.OutputTokens, req.CacheReadTokens, req.CacheWriteTokens, req.ReasoningTokens,
			req.CostInput, req.CostOutput, req.CostCacheRead, req.CostCacheWrite, req.CostTotal,
			req.TTFTMs, req.DurationMs, req.StopReason, req.ErrorMessage, boolToInt(req.TimedOut), req.CredentialID)
		if err != nil {
			return inserted, err
		}
		n, _ := res.RowsAffected()
		inserted += n
	}
	if err := tx.Commit(); err != nil {
		return inserted, err
	}
	return inserted, nil
}

func (s *Store) insertCompactions(ctx context.Context, batch []Compaction) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, item := range batch {
		if _, err := tx.ExecContext(ctx, insertCompactionSQL,
			item.ID, item.SessionFile, item.Timestamp, item.TokensBefore, item.TokensAfter, item.Method); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// extractSessionUUIDFromName pulls an OMP session UUID from either a raw ID,
// a filename like "2026-11-19T10-07-20-501Z_01a1f346-....jsonl", or a
// directory slug like "2026-11-19T10-07-20-501Z_01a1f346-...".
func extractSessionUUIDFromName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	normalized := strings.ReplaceAll(trimmed, "\\", "/")
	base := path.Base(normalized)
	base = strings.TrimSuffix(base, ".jsonl")
	base = strings.TrimSuffix(base, ".JSONL")
	if idx := strings.LastIndexByte(base, '_'); idx >= 0 && idx+1 < len(base) {
		return strings.TrimSpace(base[idx+1:])
	}
	if len(base) == 36 && strings.Count(base, "-") == 4 {
		return base
	}
	return ""
}

// parseLine turns one JSONL entry into a record. A session header carries the
// cwd, id, and optional parentSession that later entries inherit.
func parseLine(payload []byte, sessionFile, folder string) (lineRecord, error) {
	var entry rawEntry
	if err := json.Unmarshal(payload, &entry); err != nil {
		return lineRecord{}, err
	}
	switch entry.Type {
	case "title":
		if title := strings.TrimSpace(entry.Title); title != "" {
			return lineRecord{hasMeta: true, sessionTitle: title}, nil
		}
		return lineRecord{}, nil
	case "session":
		rec := lineRecord{
			hasMeta:         true,
			folder:          strings.TrimSpace(entry.CWD),
			agentSessionID:  strings.TrimSpace(entry.ID),
			parentSessionID: extractSessionUUIDFromName(entry.ParentSession),
			sessionTitle:    strings.TrimSpace(entry.Title),
		}
		if rec.folder != "" || rec.agentSessionID != "" || rec.parentSessionID != "" || rec.sessionTitle != "" {
			return rec, nil
		}
		return lineRecord{}, nil
	case "compaction":
		if entry.TokensBefore <= 0 {
			return lineRecord{}, nil
		}
		ts := entryTimestampMilli(entry.Timestamp)
		return lineRecord{compaction: &Compaction{
			ID:           recordID(entry.ID, sessionFile, ts),
			SessionFile:  sessionFile,
			Timestamp:    ts,
			TokensBefore: entry.TokensBefore,
			TokensAfter:  entry.TokensAfter,
			Method:       strings.TrimSpace(entry.Method),
		}}, nil
	case "message":
		if entry.Message == nil || entry.Message.Role != "assistant" {
			return lineRecord{}, nil
		}
		msg := entry.Message
		if msg.Provider == "" && msg.Model == "" {
			return lineRecord{}, nil
		}
		ts := msg.Timestamp
		if ts == 0 {
			ts = entryTimestampMilli(entry.Timestamp)
		}
		req := Request{
			ID:           recordID(entry.ID, "", ts),
			SessionFile:  sessionFile,
			Folder:       folder,
			Source:       sourceMessage,
			Timestamp:    ts,
			CompletedAt:  msg.CompletedAt,
			Provider:     strings.TrimSpace(msg.Provider),
			Model:        strings.TrimSpace(msg.Model),
			API:          strings.TrimSpace(msg.API),
			StopReason:   strings.TrimSpace(msg.StopReason),
			TTFTMs:       int64(msg.TTFT + 0.5),
			DurationMs:   int64(msg.Duration + 0.5),
			CredentialID: msg.CredentialID,
		}
		applyUsage(&req, msg.Usage)
		if req.StopReason == stopReasonError {
			req.ErrorMessage = sanitizeErrorText(msg.ErrorMessage)
			req.TimedOut = timeoutPattern.MatchString(req.ErrorMessage)
		}
		return lineRecord{request: &req}, nil
	case "model_usage":
		if entry.Provider == "" && entry.Model == "" {
			return lineRecord{}, nil
		}
		ts := entryTimestampMilli(entry.Timestamp)
		req := Request{
			ID:          recordID(entry.ID, sessionFile, ts),
			SessionFile: sessionFile,
			Folder:      folder,
			Source:      sourceModelUsage,
			Timestamp:   ts,
			Provider:    strings.TrimSpace(entry.Provider),
			Model:       strings.TrimSpace(entry.Model),
			API:         strings.TrimSpace(entry.API),
			StopReason:  strings.TrimSpace(entry.StopReason),
		}
		applyUsage(&req, entry.Usage)
		return lineRecord{request: &req}, nil
	default:
		return lineRecord{}, nil
	}
}

func applyUsage(req *Request, usage *rawUsage) {
	if usage == nil {
		return
	}
	req.InputTokens = usage.Input
	req.OutputTokens = usage.Output
	req.CacheReadTokens = usage.CacheRead
	req.CacheWriteTokens = usage.CacheWrite
	req.ReasoningTokens = usage.ReasoningTokens
	req.CostInput = usage.Cost.Input
	req.CostOutput = usage.Cost.Output
	req.CostCacheRead = usage.Cost.CacheRead
	req.CostCacheWrite = usage.Cost.CacheWrite
	req.CostTotal = usage.Cost.Total
	// A failed call or flat-rate subscription has no per-call price; counting
	// it as unpriced would inflate the "model price missing" signal.
	req.Subscription = IsSubscriptionProvider(req.Provider)
	req.Unpriced = computeUnpriced(req.StopReason, req.Provider, req.CostTotal, req.InputTokens, req.OutputTokens)
}

// recordID keys a record by OMP's own entry id, which survives a session fork
// copying entries into a second file. The timestamp disambiguates the short
// random ids seen on model_usage rows.
func recordID(entryID, fallbackFile string, ts int64) string {
	id := strings.TrimSpace(entryID)
	if id == "" {
		id = "ts" + strconv.FormatInt(ts, 10)
		if fallbackFile != "" {
			return fallbackFile + ":" + id
		}
	}
	return id + ":" + strconv.FormatInt(ts, 10)
}

func entryTimestampMilli(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var num int64
	if err := json.Unmarshal(raw, &num); err == nil {
		return num
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if parsed, err := time.Parse(layout, text); err == nil {
				return parsed.UTC().UnixMilli()
			}
		}
	}
	return 0
}

// sanitizeErrorText redacts credentials first and only then truncates, so a key
// straddling the limit cannot survive as a visible prefix.
func sanitizeErrorText(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	trimmed = secretPattern.ReplaceAllString(trimmed, "***")
	runes := []rune(trimmed)
	if len(runes) > maxErrorRunes {
		trimmed = string(runes[:maxErrorRunes])
	}
	return trimmed
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
