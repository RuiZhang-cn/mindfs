package llmstat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	agyResetDayRe  = regexp.MustCompile(`(?i)(\d+)\s*d`)
	agyResetHourRe = regexp.MustCompile(`(?i)(\d+)\s*h`)
	agyResetMinRe  = regexp.MustCompile(`(?i)(\d+)\s*m`)
	agyResetSecRe  = regexp.MustCompile(`(?i)(\d+)\s*s`)
)

// AgyQuotaGroup represents one Antigravity model family's quota status.
type AgyQuotaGroup struct {
	Key               string  `json:"key"`
	Label             string  `json:"label"`
	Models            string  `json:"models"`
	WeeklyRemaining   float64 `json:"weekly_remaining"`
	WeeklyResetText   string  `json:"weekly_reset_text"`
	WeeklyResetAt     int64   `json:"weekly_reset_at_ms,omitempty"`
	FiveHourRemaining float64 `json:"five_hour_remaining"`
	FiveHourResetText string  `json:"five_hour_reset_text"`
	FiveHourResetAt   int64   `json:"five_hour_reset_at_ms,omitempty"`
}

// AgyQuotaPoint is one snapshot point on the quota remaining time series.
type AgyQuotaPoint struct {
	Timestamp         int64    `json:"timestamp"`
	GeminiWeekly      *float64 `json:"gemini_weekly,omitempty"`
	GeminiFiveHour    *float64 `json:"gemini_five_hour,omitempty"`
	ClaudeGPTWeekly   *float64 `json:"claude_gpt_weekly,omitempty"`
	ClaudeGPTFiveHour *float64 `json:"claude_gpt_five_hour,omitempty"`
}

// AgyQuotaSummary summarizes Antigravity traffic and quota change in the window.
type AgyQuotaSummary struct {
	Requests             int64    `json:"requests"`
	Errors               int64    `json:"errors"`
	Tokens               Tokens   `json:"tokens"`
	GeminiWeeklyDelta    *float64 `json:"gemini_weekly_delta,omitempty"`
	ClaudeGPTWeeklyDelta *float64 `json:"claude_gpt_weekly_delta,omitempty"`
}

// AgyQuotaResponse is served by GET /api/llm-usage/agy-quota.
type AgyQuotaResponse struct {
	From            int64           `json:"from"`
	To              int64           `json:"to"`
	Bucket          string          `json:"bucket"`
	MonthlyPriceUSD float64         `json:"monthly_price_usd"`
	CanRefresh      bool            `json:"can_refresh"`
	InProgress      bool            `json:"in_progress"`
	CapturedAt      int64           `json:"captured_at"`
	LastError       string          `json:"last_error,omitempty"`
	Latest          []AgyQuotaGroup `json:"latest"`
	History         []AgyQuotaPoint `json:"history"`
	TokenSeries     []BucketStat    `json:"token_series"`
	Summary         AgyQuotaSummary `json:"summary"`
}

type agyQuotaScriptOutput struct {
	CapturedAtMS int64 `json:"captured_at_ms"`
	Groups       []struct {
		Key               string   `json:"key"`
		Label             string   `json:"label"`
		Models            string   `json:"models"`
		WeeklyRemaining   *float64 `json:"weekly_remaining"`
		WeeklyResetText   string   `json:"weekly_reset_text"`
		FiveHourRemaining *float64 `json:"five_hour_remaining"`
		FiveHourResetText string   `json:"five_hour_reset_text"`
	} `json:"groups"`
}

// TryRefreshAgyQuota triggers one background Antigravity /usage capture if none
// is currently running and a script or test runner is configured.
func (s *Store) TryRefreshAgyQuota() (started bool, available bool) {
	if s == nil || s.db == nil {
		return false, false
	}
	s.quotaMu.Lock()
	runner := s.quotaRunner
	script := s.agyQuotaScript
	if runner == nil && script == "" {
		s.quotaMu.Unlock()
		return false, false
	}
	if s.quotaRunning {
		s.quotaMu.Unlock()
		return false, true
	}
	s.quotaRunning = true
	s.quotaLastErr = ""
	bg := s.bgCtx
	if bg == nil {
		bg = context.Background()
	}
	s.quotaMu.Unlock()

	go func() {
		runCtx, cancel := context.WithTimeout(bg, 90*time.Second)
		defer cancel()
		err := s.refreshAgyQuotaOnce(runCtx, runner, script)
		s.quotaMu.Lock()
		s.quotaRunning = false
		if err != nil {
			s.quotaLastErr = sanitizeErrorText(err.Error())
			logf("agy_quota.refresh_error err=%v", err)
		}
		s.quotaMu.Unlock()
	}()
	return true, true
}

func (s *Store) refreshAgyQuotaOnce(
	ctx context.Context,
	runner func(context.Context) ([]AgyQuotaGroup, int64, error),
	script string,
) error {
	var (
		groups       []AgyQuotaGroup
		capturedAtMS int64
		err          error
	)
	if runner != nil {
		groups, capturedAtMS, err = runner(ctx)
	} else {
		groups, capturedAtMS, err = runAgyQuotaScript(ctx, script)
	}
	if err != nil {
		return err
	}
	if len(groups) == 0 {
		return errors.New("agy quota capture returned no groups")
	}
	if capturedAtMS <= 0 {
		capturedAtMS = s.now().UTC().UnixMilli()
	}
	return s.InsertAgyQuotaSnapshot(ctx, capturedAtMS, groups)
}

func runAgyQuotaScript(ctx context.Context, script string) ([]AgyQuotaGroup, int64, error) {
	out, err := runQuotaScript(ctx, script)
	if err != nil {
		return nil, 0, err
	}
	var parsed agyQuotaScriptOutput
	if err := json.Unmarshal(out, &parsed); err != nil {
		return nil, 0, fmt.Errorf("decode agy-quota.py output: %w", err)
	}
	groups := make([]AgyQuotaGroup, 0, len(parsed.Groups))
	for _, g := range parsed.Groups {
		if g.WeeklyRemaining == nil || g.FiveHourRemaining == nil {
			continue
		}
		groups = append(groups, AgyQuotaGroup{
			Key:               strings.TrimSpace(g.Key),
			Label:             strings.TrimSpace(g.Label),
			Models:            strings.TrimSpace(g.Models),
			WeeklyRemaining:   *g.WeeklyRemaining,
			WeeklyResetText:   strings.TrimSpace(g.WeeklyResetText),
			FiveHourRemaining: *g.FiveHourRemaining,
			FiveHourResetText: strings.TrimSpace(g.FiveHourResetText),
		})
	}
	return groups, parsed.CapturedAtMS, nil
}

// runQuotaScript runs one quota capture script with `--json` and returns its
// stdout. A failing script reports its stderr, which names the cause.
func runQuotaScript(ctx context.Context, script string) ([]byte, error) {
	pythonBin, err := findPythonExecutable()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, pythonBin, script, "--json")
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

func findPythonExecutable() (string, error) {
	for _, candidate := range []string{"python", "python3"} {
		if resolved, err := exec.LookPath(candidate); err == nil {
			return resolved, nil
		}
	}
	return "", errors.New("python executable not found")
}

// InsertAgyQuotaSnapshot stores one captured batch of quota groups.
func (s *Store) InsertAgyQuotaSnapshot(ctx context.Context, capturedAtMS int64, groups []AgyQuotaGroup) error {
	if s == nil || s.db == nil || len(groups) == 0 {
		return nil
	}
	if capturedAtMS <= 0 {
		capturedAtMS = s.now().UTC().UnixMilli()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, g := range groups {
		key := strings.TrimSpace(g.Key)
		if key == "" {
			continue
		}
		weeklyResetAt := g.WeeklyResetAt
		if weeklyResetAt <= 0 {
			weeklyResetAt = parseAgyResetAt(capturedAtMS, g.WeeklyResetText)
		}
		fiveHourResetAt := g.FiveHourResetAt
		if fiveHourResetAt <= 0 {
			fiveHourResetAt = parseAgyResetAt(capturedAtMS, g.FiveHourResetText)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO agy_quota_snapshots (
	ts_ms, group_key, group_label, models_text,
	weekly_remaining, weekly_reset_text, weekly_reset_at_ms,
	five_hour_remaining, five_hour_reset_text, five_hour_reset_at_ms
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			capturedAtMS, key, strings.TrimSpace(g.Label), strings.TrimSpace(g.Models),
			g.WeeklyRemaining, strings.TrimSpace(g.WeeklyResetText), weeklyResetAt,
			g.FiveHourRemaining, strings.TrimSpace(g.FiveHourResetText), fiveHourResetAt,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func parseAgyResetAt(baseMS int64, text string) int64 {
	if baseMS <= 0 {
		return 0
	}
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" || !strings.Contains(lower, "refresh") {
		return 0
	}
	var dur time.Duration
	if m := agyResetDayRe.FindStringSubmatch(lower); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil {
			dur += time.Duration(v) * 24 * time.Hour
		}
	}
	if m := agyResetHourRe.FindStringSubmatch(lower); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil {
			dur += time.Duration(v) * time.Hour
		}
	}
	if m := agyResetMinRe.FindStringSubmatch(lower); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil {
			dur += time.Duration(v) * time.Minute
		}
	}
	if m := agyResetSecRe.FindStringSubmatch(lower); len(m) == 2 {
		if v, err := strconv.Atoi(m[1]); err == nil {
			dur += time.Duration(v) * time.Second
		}
	}
	if dur <= 0 {
		return 0
	}
	return baseMS + dur.Milliseconds()
}

// AgyQuota returns the latest captured quota snapshot, quota history inside the
// window, and Antigravity's token time series.
func (s *Store) AgyQuota(ctx context.Context, f Filter) (AgyQuotaResponse, error) {
	from, to, err := s.effectiveRange(f)
	if err != nil {
		return AgyQuotaResponse{}, err
	}
	overview, err := s.Overview(ctx, Filter{
		From:            from,
		To:              to,
		Provider:        providerAntigravity,
		Bucket:          f.Bucket,
		TZOffsetMinutes: f.TZOffsetMinutes,
	})
	if err != nil {
		return AgyQuotaResponse{}, err
	}

	s.quotaMu.Lock()
	canRefresh := s.quotaRunner != nil || s.agyQuotaScript != ""
	inProgress := s.quotaRunning
	lastError := s.quotaLastErr
	s.quotaMu.Unlock()

	resp := AgyQuotaResponse{
		From:            from.UnixMilli(),
		To:              to.UnixMilli(),
		Bucket:          overview.Bucket,
		MonthlyPriceUSD: antigravityMonthlyUSD,
		CanRefresh:      canRefresh,
		InProgress:      inProgress,
		LastError:       lastError,
		Latest:          []AgyQuotaGroup{},
		History:         []AgyQuotaPoint{},
		TokenSeries:     overview.TimeSeries,
		Summary: AgyQuotaSummary{
			Requests: overview.Overall.Requests,
			Errors:   overview.Overall.Errors,
			Tokens:   overview.Overall.Tokens,
		},
	}

	var latestTS int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(ts_ms), 0) FROM agy_quota_snapshots`).Scan(&latestTS); err != nil {
		return AgyQuotaResponse{}, err
	}
	if latestTS > 0 {
		resp.CapturedAt = latestTS
		rows, err := s.db.QueryContext(ctx, `
SELECT group_key, group_label, models_text,
       weekly_remaining, weekly_reset_text, weekly_reset_at_ms,
       five_hour_remaining, five_hour_reset_text, five_hour_reset_at_ms
FROM agy_quota_snapshots
WHERE ts_ms = ?
ORDER BY CASE group_key WHEN 'gemini' THEN 0 WHEN 'claude_gpt' THEN 1 ELSE 2 END, group_key ASC`, latestTS)
		if err != nil {
			return AgyQuotaResponse{}, err
		}
		for rows.Next() {
			var g AgyQuotaGroup
			if err := rows.Scan(
				&g.Key, &g.Label, &g.Models,
				&g.WeeklyRemaining, &g.WeeklyResetText, &g.WeeklyResetAt,
				&g.FiveHourRemaining, &g.FiveHourResetText, &g.FiveHourResetAt,
			); err != nil {
				rows.Close()
				return AgyQuotaResponse{}, err
			}
			resp.Latest = append(resp.Latest, g)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return AgyQuotaResponse{}, err
		}
		rows.Close()
	}

	histRows, err := s.db.QueryContext(ctx, `
SELECT ts_ms, group_key, weekly_remaining, five_hour_remaining
FROM agy_quota_snapshots
WHERE ts_ms >= ? AND ts_ms < ?
ORDER BY ts_ms ASC`, from.UnixMilli(), to.UnixMilli())
	if err != nil {
		return AgyQuotaResponse{}, err
	}
	defer histRows.Close()

	byTS := make(map[int64]*AgyQuotaPoint)
	var timestamps []int64
	for histRows.Next() {
		var (
			tsMS, weekly, fiveHour = int64(0), float64(0), float64(0)
			groupKey               string
		)
		if err := histRows.Scan(&tsMS, &groupKey, &weekly, &fiveHour); err != nil {
			return AgyQuotaResponse{}, err
		}
		pt := byTS[tsMS]
		if pt == nil {
			pt = &AgyQuotaPoint{Timestamp: tsMS}
			byTS[tsMS] = pt
			timestamps = append(timestamps, tsMS)
		}
		wCopy := weekly
		fCopy := fiveHour
		switch groupKey {
		case "gemini":
			pt.GeminiWeekly = &wCopy
			pt.GeminiFiveHour = &fCopy
		case "claude_gpt":
			pt.ClaudeGPTWeekly = &wCopy
			pt.ClaudeGPTFiveHour = &fCopy
		}
	}
	if err := histRows.Err(); err != nil {
		return AgyQuotaResponse{}, err
	}
	sort.Slice(timestamps, func(i, j int) bool { return timestamps[i] < timestamps[j] })
	for _, ts := range timestamps {
		resp.History = append(resp.History, *byTS[ts])
	}
	resp.Summary.GeminiWeeklyDelta = quotaDelta(resp.History, func(p AgyQuotaPoint) *float64 { return p.GeminiWeekly })
	resp.Summary.ClaudeGPTWeeklyDelta = quotaDelta(resp.History, func(p AgyQuotaPoint) *float64 { return p.ClaudeGPTWeekly })

	return resp, nil
}

func quotaDelta(points []AgyQuotaPoint, pick func(AgyQuotaPoint) *float64) *float64 {
	var first, last *float64
	count := 0
	for _, pt := range points {
		val := pick(pt)
		if val == nil {
			continue
		}
		if first == nil {
			first = val
		}
		last = val
		count++
	}
	if count < 2 || first == nil || last == nil {
		return nil
	}
	delta := *last - *first
	return &delta
}
