package llmstat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const (
	tableClaudeQuota   = "claude_quota_snapshots"
	tableCCRemoteQuota = "cc_remote_quota_snapshots"
)

// claudeQuotaAutoInterval spaces background captures. One capture queries
// cclaude's usage summary over the bridge, so a quarter hour keeps the
// five-hour window trend readable at negligible cost.
const claudeQuotaAutoInterval = 15 * time.Minute

// ClaudeQuotaWindow is one Claude subscription limit window. Utilization is the
// percentage already used, as reported by the usage API.
type ClaudeQuotaWindow struct {
	Key         string  `json:"key"`
	Utilization float64 `json:"utilization"`
	ResetsAtMS  int64   `json:"resets_at_ms,omitempty"`
}

// ClaudeQuotaCapture is one capture-script result.
type ClaudeQuotaCapture struct {
	CapturedAtMS int64               `json:"captured_at_ms"`
	Plan         string              `json:"plan"`
	Tier         string              `json:"tier"`
	Windows      []ClaudeQuotaWindow `json:"windows"`
}

// ClaudeQuotaPoint is one snapshot on the utilization trend.
type ClaudeQuotaPoint struct {
	Timestamp int64    `json:"timestamp"`
	FiveHour  *float64 `json:"five_hour,omitempty"`
	SevenDay  *float64 `json:"seven_day,omitempty"`
}

// ClaudeQuotaResponse is served by GET /api/llm-usage/claude-quota.
type ClaudeQuotaResponse struct {
	CanRefresh bool                `json:"can_refresh"`
	InProgress bool                `json:"in_progress"`
	LastError  string              `json:"last_error,omitempty"`
	CapturedAt int64               `json:"captured_at"`
	Plan       string              `json:"plan"`
	Tier       string              `json:"tier"`
	Latest     []ClaudeQuotaWindow `json:"latest"`
	History    []ClaudeQuotaPoint  `json:"history"`
}

// TryRefreshClaudeQuota starts one background capture unless one is running.
func (s *Store) TryRefreshClaudeQuota() (started bool, available bool) {
	if s == nil || s.db == nil {
		return false, false
	}
	s.quotaMu.Lock()
	runner := s.claudeQuotaRunner
	script := s.claudeQuotaScript
	if runner == nil && script == "" {
		s.quotaMu.Unlock()
		return false, false
	}
	if s.claudeQuotaRunning {
		s.quotaMu.Unlock()
		return false, true
	}
	s.claudeQuotaRunning = true
	s.claudeQuotaLastErr = ""
	s.claudeQuotaLastAttempt = s.now().UTC().UnixMilli()
	bg := s.bgCtx
	if bg == nil {
		bg = context.Background()
	}
	s.quotaMu.Unlock()

	go func() {
		runCtx, cancel := context.WithTimeout(bg, 90*time.Second)
		defer cancel()
		if runner == nil {
			runner = func(ctx context.Context) (ClaudeQuotaCapture, error) { return runClaudeQuotaScript(ctx, script) }
		}
		err := s.refreshClaudeQuotaOnce(runCtx, runner)
		s.quotaMu.Lock()
		s.claudeQuotaRunning = false
		if err != nil {
			s.claudeQuotaLastErr = sanitizeErrorText(err.Error())
			logf("claude_quota.refresh_error err=%v", err)
		}
		s.quotaMu.Unlock()
	}()
	return true, true
}

func (s *Store) refreshClaudeQuotaOnce(ctx context.Context, runner func(context.Context) (ClaudeQuotaCapture, error)) error {
	capture, err := runner(ctx)
	if err != nil {
		return err
	}
	if len(capture.Windows) == 0 {
		return errors.New("claude quota capture returned no windows")
	}
	if capture.CapturedAtMS <= 0 {
		capture.CapturedAtMS = s.now().UTC().UnixMilli()
	}
	return s.InsertClaudeQuotaSnapshot(ctx, capture)
}

func runClaudeQuotaScript(ctx context.Context, script string) (ClaudeQuotaCapture, error) {
	out, err := runNodeUsageScript(ctx, script, "--quota", "--json")
	if err != nil {
		return ClaudeQuotaCapture{}, err
	}
	var capture ClaudeQuotaCapture
	if err := json.Unmarshal(out, &capture); err != nil {
		return ClaudeQuotaCapture{}, fmt.Errorf("decode %s output: %w", filepath.Base(script), err)
	}
	return capture, nil
}

// InsertClaudeQuotaSnapshot stores one capture, one row per window.
func (s *Store) InsertClaudeQuotaSnapshot(ctx context.Context, capture ClaudeQuotaCapture) error {
	if s == nil {
		return nil
	}
	return insertQuotaSnapshotRows(ctx, s.db, tableClaudeQuota, capture)
}

func validateQuotaTable(table string) (string, error) {
	switch table {
	case tableClaudeQuota, tableCCRemoteQuota:
		return table, nil
	default:
		return "", fmt.Errorf("invalid quota table: %q", table)
	}
}

func insertQuotaSnapshotRows(ctx context.Context, db *sql.DB, table string, capture ClaudeQuotaCapture) error {
	if db == nil || len(capture.Windows) == 0 {
		return nil
	}
	tbl, err := validateQuotaTable(table)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	plan := strings.TrimSpace(capture.Plan)
	tier := strings.TrimSpace(capture.Tier)
	stmt := `INSERT INTO ` + tbl + ` (ts_ms, window_key, utilization, resets_at_ms, plan, tier) VALUES (?, ?, ?, ?, ?, ?)`
	for _, w := range capture.Windows {
		key := strings.TrimSpace(w.Key)
		if key == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, stmt, capture.CapturedAtMS, key, w.Utilization, w.ResetsAtMS, plan, tier); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// maybeAutoRefreshClaudeQuota captures when neither a snapshot nor an attempt
// happened within claudeQuotaAutoInterval, so an unreachable host is retried at
// that pace instead of on every ingest tick.
func (s *Store) maybeAutoRefreshClaudeQuota(ctx context.Context) {
	if s == nil || s.db == nil {
		return
	}
	s.quotaMu.Lock()
	hasSource := s.claudeQuotaRunner != nil || s.claudeQuotaScript != ""
	running := s.claudeQuotaRunning
	lastAttempt := s.claudeQuotaLastAttempt
	s.quotaMu.Unlock()
	if !hasSource || running {
		return
	}
	var lastSnapMS int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(ts_ms), 0) FROM claude_quota_snapshots`).Scan(&lastSnapMS); err != nil {
		return
	}
	last := max(lastSnapMS, lastAttempt)
	if last > 0 && s.now().UTC().UnixMilli()-last < claudeQuotaAutoInterval.Milliseconds() {
		return
	}
	s.TryRefreshClaudeQuota()
}

// ClaudeQuota returns the latest snapshot and the utilization trend in the window.
func (s *Store) ClaudeQuota(ctx context.Context, f Filter) (ClaudeQuotaResponse, error) {
	from, to, err := s.effectiveRange(f)
	if err != nil {
		return ClaudeQuotaResponse{}, err
	}
	s.quotaMu.Lock()
	resp := ClaudeQuotaResponse{
		CanRefresh: s.claudeQuotaRunner != nil || s.claudeQuotaScript != "",
		InProgress: s.claudeQuotaRunning,
		LastError:  s.claudeQuotaLastErr,
		Latest:     []ClaudeQuotaWindow{},
		History:    []ClaudeQuotaPoint{},
	}
	s.quotaMu.Unlock()

	return loadQuotaResponse(ctx, s.db, tableClaudeQuota, resp, from, to)
}

func loadQuotaResponse(ctx context.Context, db *sql.DB, table string, resp ClaudeQuotaResponse, from, to time.Time) (ClaudeQuotaResponse, error) {
	tbl, err := validateQuotaTable(table)
	if err != nil {
		return ClaudeQuotaResponse{}, err
	}
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(ts_ms), 0) FROM `+tbl).Scan(&resp.CapturedAt); err != nil {
		return ClaudeQuotaResponse{}, err
	}
	if resp.CapturedAt > 0 {
		rows, err := db.QueryContext(ctx, `
SELECT window_key, utilization, resets_at_ms, plan, tier
FROM `+tbl+`
WHERE ts_ms = ?
ORDER BY CASE window_key WHEN 'five_hour' THEN 0 WHEN 'seven_day' THEN 1 ELSE 2 END, window_key`, resp.CapturedAt)
		if err != nil {
			return ClaudeQuotaResponse{}, err
		}
		for rows.Next() {
			var w ClaudeQuotaWindow
			if err := rows.Scan(&w.Key, &w.Utilization, &w.ResetsAtMS, &resp.Plan, &resp.Tier); err != nil {
				rows.Close()
				return ClaudeQuotaResponse{}, err
			}
			resp.Latest = append(resp.Latest, w)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return ClaudeQuotaResponse{}, err
		}
	}

	hist, err := db.QueryContext(ctx, `
SELECT ts_ms, window_key, utilization
FROM `+tbl+`
WHERE ts_ms >= ? AND ts_ms < ? AND window_key IN ('five_hour', 'seven_day')
ORDER BY ts_ms ASC`, from.UnixMilli(), to.UnixMilli())
	if err != nil {
		return ClaudeQuotaResponse{}, err
	}
	defer hist.Close()
	for hist.Next() {
		var (
			ts   int64
			key  string
			util float64
		)
		if err := hist.Scan(&ts, &key, &util); err != nil {
			return ClaudeQuotaResponse{}, err
		}
		if n := len(resp.History); n == 0 || resp.History[n-1].Timestamp != ts {
			resp.History = append(resp.History, ClaudeQuotaPoint{Timestamp: ts})
		}
		pt := &resp.History[len(resp.History)-1]
		if key == "five_hour" {
			pt.FiveHour = &util
		} else {
			pt.SevenDay = &util
		}
	}
	return resp, hist.Err()
}
