package llmstat

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

type pbField struct {
	wireType uint64
	varint   uint64
	bytes    []byte
}

type pbMap map[int][]pbField

func pbParse(buf []byte) pbMap {
	if len(buf) == 0 {
		return nil
	}
	out := make(pbMap)
	i := 0
	for i < len(buf) {
		key, n := binary.Uvarint(buf[i:])
		if n <= 0 {
			break
		}
		i += n
		fieldNum := int(key >> 3)
		wireType := key & 7
		switch wireType {
		case 0:
			v, vn := binary.Uvarint(buf[i:])
			if vn <= 0 {
				return out
			}
			i += vn
			out[fieldNum] = append(out[fieldNum], pbField{wireType: 0, varint: v})
		case 1:
			if i+8 > len(buf) {
				return out
			}
			i += 8
		case 2:
			ln, lnN := binary.Uvarint(buf[i:])
			if lnN <= 0 {
				return out
			}
			i += lnN
			if ln > uint64(len(buf)-i) {
				return out
			}
			end := i + int(ln)
			out[fieldNum] = append(out[fieldNum], pbField{wireType: 2, bytes: buf[i:end]})
			i = end
		case 5:
			if i+4 > len(buf) {
				return out
			}
			i += 4
		default:
			return out
		}
	}
	return out
}

func (m pbMap) firstBytes(field int) []byte {
	for _, f := range m[field] {
		if f.wireType == 2 {
			return f.bytes
		}
	}
	return nil
}

func (m pbMap) firstString(field int) string {
	b := m.firstBytes(field)
	if len(b) == 0 {
		return ""
	}
	return string(b)
}

func (m pbMap) firstInt64(field int) int64 {
	for _, f := range m[field] {
		if f.wireType == 0 {
			return int64(f.varint)
		}
	}
	return 0
}

func pbTimestampMS(buf []byte) int64 {
	if len(buf) == 0 {
		return 0
	}
	m := pbParse(buf)
	sec := m.firstInt64(1)
	if sec <= 0 {
		return 0
	}
	nanos := m.firstInt64(2)
	return sec*1000 + nanos/1_000_000
}

func pbDurationMS(buf []byte) int64 {
	if len(buf) == 0 {
		return 0
	}
	m := pbParse(buf)
	sec := m.firstInt64(1)
	nanos := m.firstInt64(2)
	if sec < 0 || nanos < 0 {
		return 0
	}
	return sec*1000 + nanos/1_000_000
}

type agyStepInfo struct {
	idx        int
	tsMS       int64
	firstTokMS int64
	doneMS     int64
}

type agyErrStep struct {
	idx     int
	tsMS    int64
	message string
}

func (s *Store) ingestAntigravityLocked(ctx context.Context, result *IngestResult) error {
	info, err := os.Stat(s.agyDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", s.agyDir)
	}
	entries, err := os.ReadDir(s.agyDir)
	if err != nil {
		return err
	}

	var activeKeys []string
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".db") {
			continue
		}
		result.ScannedFiles++
		cursorKey := "agy:" + entry.Name()
		activeKeys = append(activeKeys, cursorKey)
		fullPath := filepath.Join(s.agyDir, entry.Name())
		parsed, inserted, err := s.ingestAgyFile(ctx, fullPath, cursorKey, entry.Name())
		if err != nil {
			logf("ingest.agy_file_error path=%s err=%v", fullPath, err)
			continue
		}
		if parsed {
			result.ParsedFiles++
		}
		result.Inserted += inserted
	}
	if err := s.dropStaleCursorsWithPrefix(ctx, activeKeys, true); err != nil {
		logf("ingest.agy_cursor_cleanup_error err=%v", err)
	}
	return nil
}

func openAgyDBReadOnly(ctx context.Context, path string) (*sql.DB, error) {
	slashPath := filepath.ToSlash(path)
	uris := []string{
		fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(2000)", slashPath),
		fmt.Sprintf("file:%s?immutable=1", slashPath),
	}
	var lastErr error
	for _, uri := range uris {
		db, err := sql.Open("sqlite", uri)
		if err != nil {
			lastErr = err
			continue
		}
		db.SetMaxOpenConns(1)
		var one int
		if err := db.QueryRowContext(ctx, `SELECT 1 FROM gen_metadata LIMIT 1`).Scan(&one); err != nil && !errors.Is(err, sql.ErrNoRows) {
			_ = db.Close()
			lastErr = err
			continue
		}
		return db, nil
	}
	return nil, lastErr
}

func (s *Store) ingestAgyFile(ctx context.Context, fullPath, cursorKey, fileName string) (bool, int64, error) {
	info, err := os.Stat(fullPath)
	if err != nil {
		return false, 0, err
	}
	size := info.Size()
	mtimeMS := info.ModTime().UTC().UnixMilli()
	cursor, err := s.loadCursor(ctx, cursorKey)
	if err != nil {
		return false, 0, err
	}
	if cursor.hasRow && cursor.size == size && cursor.mtime == mtimeMS {
		return false, 0, nil
	}

	agyDB, err := openAgyDBReadOnly(ctx, fullPath)
	if err != nil {
		return false, 0, err
	}
	defer agyDB.Close()

	convID := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	folder := readAgyFolder(ctx, agyDB)
	stepByBot, stepTSByIdx, errSteps, err := readAgySteps(ctx, agyDB)
	if err != nil {
		return false, 0, err
	}
	reqs, err := readAgyRequests(ctx, agyDB, convID, folder, mtimeMS, stepByBot, stepTSByIdx, errSteps)
	if err != nil {
		return false, 0, err
	}

	var inserted int64
	for i := 0; i < len(reqs); i += ingestBatchSize {
		end := min(i+ingestBatchSize, len(reqs))
		n, err := s.insertBatch(ctx, reqs[i:end])
		inserted += n
		if err != nil {
			return false, inserted, err
		}
	}

	_, err = s.db.ExecContext(ctx, `
INSERT INTO llm_ingest_files (path, size, mtime_ms, offset, folder, agent_session_id, parent_session_id, session_title, fingerprint, fingerprint_len, last_scan_ms)
VALUES (?, ?, ?, 0, ?, ?, '', '', '', 0, ?)
ON CONFLICT(path) DO UPDATE SET
	size = excluded.size,
	mtime_ms = excluded.mtime_ms,
	folder = excluded.folder,
	agent_session_id = excluded.agent_session_id,
	last_scan_ms = excluded.last_scan_ms`,
		cursorKey, size, mtimeMS, folder, convID, s.now().UTC().UnixMilli())
	if err != nil {
		return false, inserted, err
	}
	return true, inserted, nil
}

func readAgyFolder(ctx context.Context, db *sql.DB) string {
	var blob []byte
	err := db.QueryRowContext(ctx, `SELECT data FROM trajectory_metadata_blob WHERE id = 'main' LIMIT 1`).Scan(&blob)
	if err != nil || len(blob) == 0 {
		return ""
	}
	m := pbParse(blob)
	var candidates []string
	for _, f := range m[7] {
		if f.wireType == 2 && len(f.bytes) > 0 {
			candidates = append(candidates, string(f.bytes))
		}
	}
	if len(candidates) == 0 {
		for _, f := range m[1] {
			if f.wireType == 2 && len(f.bytes) > 0 {
				if uri := pbParse(f.bytes).firstString(1); uri != "" {
					candidates = append(candidates, uri)
				}
			}
		}
	}
	fallback := ""
	for _, raw := range candidates {
		converted := agyURIToPath(raw)
		if converted == "" {
			continue
		}
		if fallback == "" {
			fallback = converted
		}
		if !strings.Contains(strings.ToLower(converted), "mindfs-agent-probe") {
			return converted
		}
	}
	return fallback
}

func agyURIToPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	trimmed = strings.TrimPrefix(trimmed, "file://")
	if len(trimmed) >= 3 && trimmed[0] == '/' && trimmed[2] == ':' {
		trimmed = trimmed[1:]
	}
	if strings.Contains(trimmed, ":") && strings.Contains(trimmed, "/") {
		return filepath.FromSlash(trimmed)
	}
	return trimmed
}

func readAgySteps(ctx context.Context, db *sql.DB) (map[string]agyStepInfo, map[int]int64, []agyErrStep, error) {
	stepByBot := make(map[string]agyStepInfo)
	stepTSByIdx := make(map[int]int64)
	var errSteps []agyErrStep

	rows, err := db.QueryContext(ctx, `SELECT idx, step_type, metadata, step_payload FROM steps`)
	if err != nil {
		return stepByBot, stepTSByIdx, nil, nil
	}
	defer rows.Close()

	for rows.Next() {
		var (
			idx      int
			stepType int
			metaBlob []byte
			payload  []byte
		)
		if err := rows.Scan(&idx, &stepType, &metaBlob, &payload); err != nil {
			return nil, nil, nil, err
		}
		meta := pbParse(metaBlob)
		tsMS := pbTimestampMS(meta.firstBytes(1))
		firstTokMS := pbTimestampMS(meta.firstBytes(6))
		doneMS := pbTimestampMS(meta.firstBytes(7))
		if doneMS == 0 {
			doneMS = pbTimestampMS(meta.firstBytes(8))
		}
		if tsMS > 0 {
			stepTSByIdx[idx] = tsMS
		}
		if u9 := meta.firstBytes(9); len(u9) > 0 {
			if botID := strings.TrimSpace(pbParse(u9).firstString(7)); botID != "" {
				stepByBot[botID] = agyStepInfo{
					idx:        idx,
					tsMS:       tsMS,
					firstTokMS: firstTokMS,
					doneMS:     doneMS,
				}
			}
		}
		if stepType == 17 {
			if msg := extractAgyStepError(payload); msg != "" {
				errSteps = append(errSteps, agyErrStep{
					idx:     idx,
					tsMS:    tsMS,
					message: msg,
				})
			}
		}
	}
	return stepByBot, stepTSByIdx, errSteps, rows.Err()
}

func extractAgyStepError(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	top := pbParse(payload)
	f24 := top.firstBytes(24)
	if len(f24) == 0 {
		return ""
	}
	sub := pbParse(f24)
	if f3 := sub.firstBytes(3); len(f3) > 0 {
		texts := collectReadableProtoStrings(f3, 0)
		if len(texts) > 0 {
			return strings.Join(texts, ": ")
		}
	}
	texts := collectReadableProtoStrings(f24, 0)
	return strings.Join(texts, ": ")
}

func collectReadableProtoStrings(buf []byte, depth int) []string {
	if len(buf) == 0 || depth > 3 {
		return nil
	}
	var out []string
	m := pbParse(buf)
	for field := 1; field <= 12; field++ {
		for _, item := range m[field] {
			if item.wireType != 2 || len(item.bytes) == 0 {
				continue
			}
			if looksLikeReadableErrorText(item.bytes) {
				text := strings.TrimSpace(string(item.bytes))
				if !looksLikeUUID(text) {
					out = append(out, text)
				}
				continue
			}
			if nested := collectReadableProtoStrings(item.bytes, depth+1); len(nested) > 0 {
				out = append(out, nested...)
			}
		}
	}
	return out
}

func looksLikeReadableErrorText(b []byte) bool {
	if len(b) < 6 || !utf8.Valid(b) {
		return false
	}
	hasSpace := false
	for _, r := range string(b) {
		if r < 32 && r != '\n' && r != '\r' && r != '\t' {
			return false
		}
		if r == ' ' {
			hasSpace = true
		}
	}
	return hasSpace
}

func looksLikeUUID(s string) bool {
	return len(s) >= 36 && strings.Count(s, "-") >= 4 && !strings.Contains(s, " ")
}

func readAgyRequests(
	ctx context.Context,
	db *sql.DB,
	convID, folder string,
	mtimeMS int64,
	stepByBot map[string]agyStepInfo,
	stepTSByIdx map[int]int64,
	errSteps []agyErrStep,
) ([]Request, error) {
	rows, err := db.QueryContext(ctx, `SELECT idx, data FROM gen_metadata WHERE data IS NOT NULL ORDER BY idx ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	errStepIdxSet := make(map[int]bool, len(errSteps))
	for _, es := range errSteps {
		errStepIdxSet[es.idx] = true
	}
	consumedErrSteps := make(map[int]bool)

	var (
		out       []Request
		lastModel string
	)
	for rows.Next() {
		var (
			idx  int
			blob []byte
		)
		if err := rows.Scan(&idx, &blob); err != nil {
			return nil, err
		}
		top := pbParse(blob)
		inner := pbParse(top.firstBytes(1))
		if inner == nil {
			continue
		}

		model := strings.TrimSpace(inner.firstString(19))
		if model == "" {
			model = strings.TrimSpace(inner.firstString(21))
		}
		if model != "" {
			lastModel = model
		}
		ttftMS := pbDurationMS(inner.firstBytes(11))
		streamMS := pbDurationMS(inner.firstBytes(12))
		durationMS := ttftMS + streamMS

		lastStepIdx := -1
		for _, kvField := range inner[20] {
			if kvField.wireType != 2 {
				continue
			}
			kv := pbParse(kvField.bytes)
			if kv.firstString(1) == "last_step_index" {
				if parsed, err := strconv.Atoi(strings.TrimSpace(kv.firstString(2))); err == nil {
					lastStepIdx = parsed
				}
			}
		}

		errMsg := ""
		if errBlob := inner.firstBytes(17); len(errBlob) > 0 {
			errMsg = strings.TrimSpace(pbParse(errBlob).firstString(3))
		}

		if errMsg != "" {
			tsMS := mtimeMS
			if lastStepIdx >= 0 {
				if ts := stepTSByIdx[lastStepIdx+1]; ts > 0 {
					tsMS = ts
				} else if ts := stepTSByIdx[lastStepIdx]; ts > 0 {
					tsMS = ts
				}
				if errStepIdxSet[lastStepIdx+1] {
					consumedErrSteps[lastStepIdx+1] = true
				}
				if errStepIdxSet[lastStepIdx] {
					consumedErrSteps[lastStepIdx] = true
				}
			}
			cleanErr := sanitizeErrorText(errMsg)
			out = append(out, Request{
				ID:             fmt.Sprintf("agy:%s:gen:%d", convID, idx),
				SessionFile:    "agy/" + convID + ".db",
				Folder:         folder,
				Source:         sourceAntigravity,
				Agent:          providerAntigravity,
				AgentSessionID: convID,
				Timestamp:      tsMS,
				Provider:       providerAntigravity,
				Model:          model,
				TTFTMs:         ttftMS,
				DurationMs:     durationMS,
				StopReason:     stopReasonError,
				ErrorMessage:   cleanErr,
				TimedOut:       timeoutPattern.MatchString(cleanErr),
				Subscription:   true,
			})
			continue
		}

		u := pbParse(inner.firstBytes(4))
		if u == nil {
			continue
		}
		inTok := u.firstInt64(2)
		outTok := u.firstInt64(3)
		cacheRead := u.firstInt64(5)
		reasonTok := u.firstInt64(9)
		botID := strings.TrimSpace(u.firstString(7))
		if inTok == 0 && outTok == 0 && cacheRead == 0 && botID == "" {
			continue
		}

		id := fmt.Sprintf("agy:%s:gen:%d", convID, idx)
		if botID != "" {
			id = fmt.Sprintf("agy:%s:%s", convID, botID)
		}
		stepInfo, hasStep := stepByBot[botID]
		tsMS := mtimeMS
		completedMS := int64(0)
		if hasStep {
			if stepInfo.tsMS > 0 {
				tsMS = stepInfo.tsMS
			}
			completedMS = stepInfo.doneMS
			if durationMS == 0 && completedMS > tsMS && tsMS > 0 {
				durationMS = completedMS - tsMS
			}
			if ttftMS == 0 && stepInfo.firstTokMS > tsMS && tsMS > 0 {
				ttftMS = stepInfo.firstTokMS - tsMS
			}
		} else if lastStepIdx >= 0 {
			if ts := stepTSByIdx[lastStepIdx]; ts > 0 {
				tsMS = ts
			}
		}

		out = append(out, Request{
			ID:              id,
			SessionFile:     "agy/" + convID + ".db",
			Folder:          folder,
			Source:          sourceAntigravity,
			Agent:           providerAntigravity,
			AgentSessionID:  convID,
			Timestamp:       tsMS,
			CompletedAt:     completedMS,
			Provider:        providerAntigravity,
			Model:           model,
			InputTokens:     inTok,
			OutputTokens:    outTok,
			CacheReadTokens: cacheRead,
			ReasoningTokens: reasonTok,
			TTFTMs:          ttftMS,
			DurationMs:      durationMS,
			StopReason:      "stop",
			Subscription:    true,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	fallbackModel := lastModel
	if fallbackModel == "" {
		fallbackModel = providerAntigravity
	}
	for _, es := range errSteps {
		if consumedErrSteps[es.idx] {
			continue
		}
		tsMS := es.tsMS
		if tsMS <= 0 {
			tsMS = mtimeMS
		}
		cleanErr := sanitizeErrorText(es.message)
		out = append(out, Request{
			ID:             fmt.Sprintf("agy:%s:errstep:%d", convID, es.idx),
			SessionFile:    "agy/" + convID + ".db",
			Folder:         folder,
			Source:         sourceAntigravity,
			Agent:          providerAntigravity,
			AgentSessionID: convID,
			Timestamp:      tsMS,
			Provider:       providerAntigravity,
			Model:          fallbackModel,
			StopReason:     stopReasonError,
			ErrorMessage:   cleanErr,
			TimedOut:       timeoutPattern.MatchString(cleanErr),
			Subscription:   true,
		})
	}
	return out, nil
}
