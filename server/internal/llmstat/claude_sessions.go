package llmstat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	agentCClaude          = "cclaude"
	providerCClaude       = "cclaude"
	apiAnthropicMessages  = "anthropic-messages"
	sourceCClaude         = "cclaude"
	cclaudeCursorPrefix   = "cclaude:"
	claudeSessionsEnvKey  = "MINDFS_CLAUDE_SESSIONS_SCRIPT"
	cclaudeNodeEnvKey     = "MINDFS_CCLAUDE_NODE"
	claudeSessionsTimeout = 2 * time.Minute

	// claudeSessionsAutoInterval spaces background syncs; one sync runs a
	// single bridge query that reads requests newer than the cursor.
	claudeSessionsAutoInterval = 10 * time.Minute
	// claudeSessionsOverlap rescans the last day on every sync so a request
	// still settling during the previous pass gets its final counters.
	claudeSessionsOverlap = 24 * time.Hour
)

// ClaudeSessionRow is one API request reported by cclaude-usage.mjs.
type ClaudeSessionRow struct {
	RowID              int64   `json:"row_id,omitempty"`
	SessionID          string  `json:"session_id"`
	SessionTitle       string  `json:"session_title,omitempty"`
	RequestID          string  `json:"request_id"`
	TimestampMS        int64   `json:"ts_ms"`
	CompletedMS        int64   `json:"completed_ms,omitempty"`
	DurationMS         int64   `json:"duration_ms,omitempty"`
	TTFTMS             int64   `json:"ttft_ms,omitempty"`
	Model              string  `json:"model"`
	StopReason         string  `json:"stop_reason"`
	Cwd                string  `json:"cwd"`
	Sidechain          bool    `json:"sidechain"`
	InputTokens        int64   `json:"input_tokens"`
	OutputTokens       int64   `json:"output_tokens"`
	CacheReadTokens    int64   `json:"cache_read_tokens"`
	CacheWriteTokens   int64   `json:"cache_write_tokens"`
	CacheWrite5mTokens int64   `json:"cache_write_5m_tokens"`
	CacheWrite1hTokens int64   `json:"cache_write_1h_tokens"`
	ReasoningTokens    int64   `json:"reasoning_tokens"`
	CostUSD            float64 `json:"cost_usd,omitempty"`
}

// ClaudeSessionInfo is the per-session metadata reported by cclaude-usage.mjs.
type ClaudeSessionInfo struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	Cwd       string `json:"cwd"`
}

// ClaudeSessionsCapture is one cclaude-usage.mjs --sessions result.
type ClaudeSessionsCapture struct {
	CapturedAtMS int64               `json:"captured_at_ms"`
	SinceMS      int64               `json:"since_ms"`
	Rows         []ClaudeSessionRow  `json:"rows"`
	Sessions     []ClaudeSessionInfo `json:"sessions"`
	Quota        *ClaudeQuotaCapture `json:"quota,omitempty"`
}

// ClaudeSessionsResult reports one cclaude sync.
type ClaudeSessionsResult struct {
	SinceMS  int64 `json:"since_ms"`
	Rows     int   `json:"rows"`
	Upserted int64 `json:"upserted"`
}

// DefaultClaudeSessionsScript resolves cclaude-usage.mjs if present on disk.
func DefaultClaudeSessionsScript() string {
	return defaultQuotaScript(claudeSessionsEnvKey, "cclaude-usage.mjs", "cclaude-usage")
}

// SetClaudeSessionsScript overrides the script used to list cclaude requests.
func (s *Store) SetClaudeSessionsScript(path string) {
	if s == nil {
		return
	}
	s.quotaMu.Lock()
	s.claudeSessionsScript = strings.TrimSpace(path)
	s.quotaMu.Unlock()
}

// SyncClaudeSessions pulls cclaude requests newer than the cursor (latest
// stored cclaude request minus claudeSessionsOverlap) and upserts them. The
// bool is false when no source is configured or another sync is running.
func (s *Store) SyncClaudeSessions(ctx context.Context) (ClaudeSessionsResult, bool, error) {
	if s == nil || s.db == nil {
		return ClaudeSessionsResult{}, false, nil
	}
	s.quotaMu.Lock()
	runner := s.claudeSessionsRunner
	script := s.claudeSessionsScript
	if (runner == nil && script == "") || s.claudeSessionsRunning {
		s.quotaMu.Unlock()
		return ClaudeSessionsResult{}, false, nil
	}
	s.claudeSessionsRunning = true
	s.claudeSessionsLastAttempt = s.now().UTC().UnixMilli()
	s.quotaMu.Unlock()

	result, err := s.syncClaudeSessionsOnce(ctx, runner, script)

	s.quotaMu.Lock()
	s.claudeSessionsRunning = false
	s.claudeSessionsLastErr = ""
	if err != nil {
		s.claudeSessionsLastErr = sanitizeErrorText(err.Error())
	}
	s.quotaMu.Unlock()
	if err != nil {
		logf("claude_sessions.sync_error err=%v", err)
	}
	return result, true, err
}

func (s *Store) syncClaudeSessionsOnce(ctx context.Context, runner func(context.Context, int64) (ClaudeSessionsCapture, error), script string) (ClaudeSessionsResult, error) {
	since, err := s.claudeSessionsCursor(ctx)
	if err != nil {
		return ClaudeSessionsResult{}, err
	}
	if runner == nil {
		runner = func(ctx context.Context, since int64) (ClaudeSessionsCapture, error) {
			return runClaudeSessionsScript(ctx, script, since)
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, claudeSessionsTimeout)
	defer cancel()
	capture, err := runner(runCtx, since)
	if err != nil {
		return ClaudeSessionsResult{SinceMS: since}, err
	}
	upserted, err := s.InsertClaudeSessions(ctx, capture, LoadPriceTable(s.pricesFile))
	if err != nil {
		return ClaudeSessionsResult{SinceMS: since, Rows: len(capture.Rows), Upserted: upserted}, err
	}
	if capture.Quota != nil && len(capture.Quota.Windows) > 0 {
		q := *capture.Quota
		if q.CapturedAtMS <= 0 {
			q.CapturedAtMS = s.now().UTC().UnixMilli()
		}
		if qErr := s.InsertClaudeQuotaSnapshot(ctx, q); qErr != nil {
			logf("claude_quota.sync_insert_error err=%v", qErr)
		}
	}
	return ClaudeSessionsResult{SinceMS: since, Rows: len(capture.Rows), Upserted: upserted}, nil
}

// claudeSessionsCursor starts one overlap before the newest stored cclaude
// request; an empty store backfills the whole retention window.
func (s *Store) claudeSessionsCursor(ctx context.Context) (int64, error) {
	var latest int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(ts_ms), 0) FROM llm_requests WHERE agent = ?`, agentCClaude).Scan(&latest); err != nil {
		return 0, err
	}
	if latest <= 0 {
		return s.now().Add(-retentionDays * 24 * time.Hour).UnixMilli(), nil
	}
	return latest - claudeSessionsOverlap.Milliseconds(), nil
}

func findCClaudeNodeExecutable() (string, error) {
	if hinted := strings.TrimSpace(os.Getenv(cclaudeNodeEnvKey)); hinted != "" {
		if _, err := os.Stat(hinted); err == nil {
			return hinted, nil
		}
	}
	var candidates []string
	if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
		candidates = append(candidates, filepath.Join(localAppData, "Programs", "CC Cloud", "resources", "cclaude", "node.exe"))
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		candidates = append(candidates, filepath.Join(home, "AppData", "Local", "Programs", "CC Cloud", "resources", "cclaude", "node.exe"))
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	if resolved, err := exec.LookPath("node"); err == nil {
		return resolved, nil
	}
	return "", errors.New("cclaude node executable not found")
}

func runNodeUsageScript(ctx context.Context, script string, args ...string) ([]byte, error) {
	nodeBin, err := findCClaudeNodeExecutable()
	if err != nil {
		return nil, err
	}
	cmdArgs := make([]string, 0, 1+len(args))
	cmdArgs = append(cmdArgs, script)
	cmdArgs = append(cmdArgs, args...)
	cmd := exec.CommandContext(ctx, nodeBin, cmdArgs...)
	configureAgyQuotaCommand(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errText := strings.TrimSpace(stderr.String())
		if errText == "" {
			errText = err.Error()
		}
		return nil, fmt.Errorf("%s failed: %s", filepath.Base(script), errText)
	}
	return stdout.Bytes(), nil
}

func runClaudeSessionsScript(ctx context.Context, script string, sinceMS int64) (ClaudeSessionsCapture, error) {
	out, err := runNodeUsageScript(ctx, script, "--sessions", "--with-quota", "--json", "--since-ms", strconv.FormatInt(sinceMS, 10))
	if err != nil {
		return ClaudeSessionsCapture{}, err
	}
	var capture ClaudeSessionsCapture
	if err := json.Unmarshal(out, &capture); err != nil {
		return ClaudeSessionsCapture{}, fmt.Errorf("decode %s output: %w", filepath.Base(script), err)
	}
	return capture, nil
}

// upsertClaudeRequestSQL refreshes counters and prices on conflict: a request
// seen mid-stream, or a price table edit, settles on the next sync.
const upsertClaudeRequestSQL = `
INSERT INTO llm_requests (
	id, session_file, folder, source, agent, agent_session_id, ts_ms, completed_ms, provider, model, api,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
	cost_input, cost_output, cost_cache_read, cost_cache_write, cost_total,
	ttft_ms, duration_ms, stop_reason, error_message, timed_out, credential_id
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', 0, 0)
ON CONFLICT(id) DO UPDATE SET
	folder = excluded.folder,
	ts_ms = excluded.ts_ms,
	completed_ms = excluded.completed_ms,
	model = excluded.model,
	input_tokens = excluded.input_tokens,
	output_tokens = excluded.output_tokens,
	cache_read_tokens = excluded.cache_read_tokens,
	cache_write_tokens = excluded.cache_write_tokens,
	reasoning_tokens = excluded.reasoning_tokens,
	cost_input = excluded.cost_input,
	cost_output = excluded.cost_output,
	cost_cache_read = excluded.cost_cache_read,
	cost_cache_write = excluded.cost_cache_write,
	cost_total = excluded.cost_total,
	ttft_ms = excluded.ttft_ms,
	duration_ms = excluded.duration_ms,
	stop_reason = excluded.stop_reason`

// upsertClaudeSessionSQL keeps one pseudo cursor row per cclaude session so
// the sessions view can show its title and folder like any ingested file.
const upsertClaudeSessionSQL = `
INSERT INTO llm_ingest_files (path, folder, agent_session_id, session_title, last_scan_ms)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(path) DO UPDATE SET
	folder = CASE WHEN excluded.folder <> '' THEN excluded.folder ELSE llm_ingest_files.folder END,
	session_title = CASE WHEN excluded.session_title <> '' THEN excluded.session_title ELSE llm_ingest_files.session_title END,
	last_scan_ms = excluded.last_scan_ms`

// InsertClaudeSessions stores one capture with API-equivalent prices from table.
func (s *Store) InsertClaudeSessions(ctx context.Context, capture ClaudeSessionsCapture, table PriceTable) (int64, error) {
	if s == nil || s.db == nil {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var upserted int64
	sessionInfos := make(map[string]ClaudeSessionInfo, len(capture.Sessions))
	for _, info := range capture.Sessions {
		sid := strings.TrimSpace(info.SessionID)
		if sid == "" {
			continue
		}
		sessionInfos[sid] = ClaudeSessionInfo{
			SessionID: sid,
			Title:     strings.TrimSpace(info.Title),
			Cwd:       strings.TrimSpace(info.Cwd),
		}
	}
	for _, row := range capture.Rows {
		req, ok := claudeRowRequest(row, table)
		if !ok {
			continue
		}
		if req.AgentSessionID != "" {
			info := sessionInfos[req.AgentSessionID]
			info.SessionID = req.AgentSessionID
			if info.Title == "" {
				info.Title = strings.TrimSpace(row.SessionTitle)
			}
			if info.Cwd == "" {
				info.Cwd = strings.TrimSpace(row.Cwd)
			}
			sessionInfos[req.AgentSessionID] = info
		}
		res, err := tx.ExecContext(ctx, upsertClaudeRequestSQL,
			req.ID, req.SessionFile, req.Folder, req.Source, req.Agent, req.AgentSessionID,
			req.Timestamp, req.CompletedAt, req.Provider, req.Model, req.API,
			req.InputTokens, req.OutputTokens, req.CacheReadTokens, req.CacheWriteTokens, req.ReasoningTokens,
			req.CostInput, req.CostOutput, req.CostCacheRead, req.CostCacheWrite, req.CostTotal,
			req.TTFTMs, req.DurationMs, req.StopReason)
		if err != nil {
			return upserted, err
		}
		n, _ := res.RowsAffected()
		upserted += n
	}
	scanMS := s.now().UTC().UnixMilli()
	for _, info := range sessionInfos {
		if _, err := tx.ExecContext(ctx, upsertClaudeSessionSQL,
			cclaudeCursorPrefix+info.SessionID, info.Cwd, info.SessionID, info.Title, scanMS); err != nil {
			return upserted, err
		}
	}
	return upserted, tx.Commit()
}

func claudeRowRequest(row ClaudeSessionRow, table PriceTable) (Request, bool) {
	rid := strings.TrimSpace(row.RequestID)
	if rid == "" && row.RowID > 0 {
		rid = strconv.FormatInt(row.RowID, 10)
	}
	if rid == "" || row.TimestampMS <= 0 {
		return Request{}, false
	}
	sid := strings.TrimSpace(row.SessionID)
	id := cclaudeCursorPrefix + rid
	if row.RowID <= 0 && sid != "" {
		id = cclaudeCursorPrefix + sid + ":" + rid
	}
	sessionFile := cclaudeCursorPrefix + sid
	if sid == "" {
		sessionFile = cclaudeCursorPrefix + "row:" + rid
	}
	durationMS := row.DurationMS
	if durationMS <= 0 && row.CompletedMS > row.TimestampMS {
		durationMS = row.CompletedMS - row.TimestampMS
	}
	if durationMS < 0 {
		durationMS = 0
	}
	ttftMS := max(int64(0), row.TTFTMS)
	stopReason := strings.TrimSpace(row.StopReason)
	if stopReason == "" {
		stopReason = "end_turn"
	}

	req := Request{
		ID:               id,
		SessionFile:      sessionFile,
		Folder:           strings.TrimSpace(row.Cwd),
		Source:           sourceCClaude,
		Agent:            agentCClaude,
		AgentSessionID:   sid,
		Timestamp:        row.TimestampMS,
		CompletedAt:      row.CompletedMS,
		Provider:         providerCClaude,
		Model:            strings.TrimSpace(row.Model),
		API:              apiAnthropicMessages,
		InputTokens:      row.InputTokens,
		OutputTokens:     row.OutputTokens,
		CacheReadTokens:  row.CacheReadTokens,
		CacheWriteTokens: row.CacheWriteTokens,
		ReasoningTokens:  row.ReasoningTokens,
		TTFTMs:           ttftMS,
		DurationMs:       durationMS,
		StopReason:       stopReason,
	}
	table.ApplyAPIEquivalentCost(&req, row.CacheWrite5mTokens, row.CacheWrite1hTokens)
	if row.CostUSD > 0 {
		req.CostTotal = row.CostUSD
		req.CostCacheWrite = max(0.0, row.CostUSD-req.CostInput-req.CostOutput-req.CostCacheRead)
	}
	return req, true
}

// maybeAutoSyncClaudeSessions starts a background sync when the last attempt
// is older than claudeSessionsAutoInterval, so a bridge outage is retried
// at that pace and a slow query never delays local ingest.
func (s *Store) maybeAutoSyncClaudeSessions(ctx context.Context) {
	if s == nil || s.db == nil {
		return
	}
	s.quotaMu.Lock()
	hasSource := s.claudeSessionsRunner != nil || s.claudeSessionsScript != ""
	lastAttempt := s.claudeSessionsLastAttempt
	s.quotaMu.Unlock()
	if !hasSource {
		return
	}
	if lastAttempt > 0 && s.now().UTC().UnixMilli()-lastAttempt < claudeSessionsAutoInterval.Milliseconds() {
		return
	}
	go func() { _, _, _ = s.SyncClaudeSessions(ctx) }()
}
