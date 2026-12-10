package llmstat

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	// ModelHealthWindow is the lookback span for model/provider health signals.
	ModelHealthWindow = 3 * time.Hour
	// ModelHealthMinSamples is the minimum call count before rate-based warnings fire.
	ModelHealthMinSamples = 3
	// ModelHealthDegradedRate marks a model/provider degraded at >=25% errors/timeouts.
	ModelHealthDegradedRate = 0.25
	// ModelHealthFailingRate marks a model/provider failing at >=50% errors/timeouts.
	ModelHealthFailingRate = 0.50
	// ModelHealthConsecutiveFail marks a model/provider failing after 2 consecutive recent failures.
	ModelHealthConsecutiveFail = 2
	// ModelHealthQuotaLowPct marks subscription quota low at <=15% remaining.
	ModelHealthQuotaLowPct = 15.0

	HealthStatusHealthy  = "healthy"
	HealthStatusDegraded = "degraded"
	HealthStatusFailing  = "failing"
	HealthStatusQuotaLow = "quota_low"
)

// ModelHealthEntry summarizes recent failure health (and optional quota state)
// for a single provider or provider/model pair.
type ModelHealthEntry struct {
	Provider            string   `json:"provider"`
	Model               string   `json:"model,omitempty"`
	Key                 string   `json:"key"`
	Status              string   `json:"status"`
	Requests            int64    `json:"requests"`
	Errors              int64    `json:"errors"`
	Timeouts            int64    `json:"timeouts"`
	ErrorRate           float64  `json:"error_rate"`
	TimeoutRate         float64  `json:"timeout_rate"`
	ConsecutiveFailures int      `json:"consecutive_failures"`
	RemainingPct        *float64 `json:"remaining_pct,omitempty"`
	QuotaLow            bool     `json:"quota_low,omitempty"`
	QuotaWindow         string   `json:"quota_window,omitempty"`
	LastError           string   `json:"last_error,omitempty"`
	LastSeenAt          int64    `json:"last_seen_at,omitempty"`
}

// QuotaHealthEntry summarizes the latest captured remaining quota for a
// subscription provider or Antigravity model family.
type QuotaHealthEntry struct {
	Provider     string  `json:"provider"`
	Group        string  `json:"group,omitempty"`
	Label        string  `json:"label,omitempty"`
	Models       string  `json:"models,omitempty"`
	Status       string  `json:"status"`
	QuotaLow     bool    `json:"quota_low"`
	RemainingPct float64 `json:"remaining_pct"`
	Window       string  `json:"window,omitempty"`
	CapturedAt   int64   `json:"captured_at"`
	ResetsAtMS   int64   `json:"resets_at_ms,omitempty"`
}

// ModelHealthResponse is served by GET /api/llm-usage/model-health.
type ModelHealthResponse struct {
	WindowHours int                         `json:"window_hours"`
	From        int64                       `json:"from"`
	To          int64                       `json:"to"`
	GeneratedAt int64                       `json:"generated_at"`
	Providers   map[string]ModelHealthEntry `json:"providers"`
	Models      map[string]ModelHealthEntry `json:"models"`
	Quotas      map[string]QuotaHealthEntry `json:"quotas"`
	QuotaGroups []QuotaHealthEntry          `json:"quota_groups"`
}

type healthAcc struct {
	provider            string
	model               string
	key                 string
	requests            int64
	errors              int64
	timeouts            int64
	consecutiveFailures int
	streakClosed        bool
	lastError           string
	lastSeenAt          int64
}

func (a *healthAcc) addNewestFirst(ts int64, isError, isTimeout bool, errMsg string) {
	a.requests++
	if ts > a.lastSeenAt {
		a.lastSeenAt = ts
	}
	failed := isError || isTimeout
	if failed {
		a.errors++
		if isTimeout {
			a.timeouts++
		}
		if a.lastError == "" && errMsg != "" {
			a.lastError = errMsg
		}
		if !a.streakClosed {
			a.consecutiveFailures++
		}
	} else {
		a.streakClosed = true
	}
}

func (a *healthAcc) finish() ModelHealthEntry {
	entry := ModelHealthEntry{
		Provider:            a.provider,
		Model:               a.model,
		Key:                 a.key,
		Status:              HealthStatusHealthy,
		Requests:            a.requests,
		Errors:              a.errors,
		Timeouts:            a.timeouts,
		ConsecutiveFailures: a.consecutiveFailures,
		LastError:           a.lastError,
		LastSeenAt:          a.lastSeenAt,
	}
	if a.requests > 0 {
		entry.ErrorRate = float64(a.errors) / float64(a.requests)
		entry.TimeoutRate = float64(a.timeouts) / float64(a.requests)
	}
	entry.Status = classifyHealthStatus(entry.Requests, entry.ErrorRate, entry.ConsecutiveFailures)
	return entry
}

func classifyHealthStatus(requests int64, errorRate float64, consecutiveFailures int) string {
	if consecutiveFailures >= ModelHealthConsecutiveFail {
		return HealthStatusFailing
	}
	if requests >= ModelHealthMinSamples {
		if errorRate >= ModelHealthFailingRate {
			return HealthStatusFailing
		}
		if errorRate >= ModelHealthDegradedRate {
			return HealthStatusDegraded
		}
	}
	return HealthStatusHealthy
}

// ModelHealth aggregates recent 3-hour OMP provider/model error health along
// with the latest cclaude and antigravity quota snapshots.
func (s *Store) ModelHealth(ctx context.Context) (ModelHealthResponse, error) {
	now := s.now().UTC()
	from := now.Add(-ModelHealthWindow)
	resp := ModelHealthResponse{
		WindowHours: int(ModelHealthWindow / time.Hour),
		From:        from.UnixMilli(),
		To:          now.UnixMilli(),
		GeneratedAt: now.UnixMilli(),
		Providers:   map[string]ModelHealthEntry{},
		Models:      map[string]ModelHealthEntry{},
		Quotas:      map[string]QuotaHealthEntry{},
		QuotaGroups: []QuotaHealthEntry{},
	}
	if s == nil || s.db == nil {
		return resp, nil
	}

	rows, err := s.db.QueryContext(ctx, `
SELECT provider, model, ts_ms, stop_reason, timed_out, error_message
FROM llm_requests
WHERE ts_ms >= ? AND ts_ms <= ?
  AND provider <> ''
  AND LOWER(agent) <> 'codex'
  AND LOWER(provider) <> 'codex'
  AND (LOWER(agent) = 'omp' OR source IN ('message', 'model_usage'))
ORDER BY ts_ms DESC, id DESC`, from.UnixMilli(), now.UnixMilli())
	if err != nil {
		return ModelHealthResponse{}, err
	}
	defer rows.Close()

	providerAccs := map[string]*healthAcc{}
	modelAccs := map[string]*healthAcc{}

	for rows.Next() {
		var (
			provider   string
			model      string
			tsMS       int64
			stopReason string
			timedOutIn int
			errMsg     string
		)
		if err := rows.Scan(&provider, &model, &tsMS, &stopReason, &timedOutIn, &errMsg); err != nil {
			return ModelHealthResponse{}, err
		}
		provider = strings.TrimSpace(provider)
		model = strings.TrimSpace(model)
		if provider == "" {
			continue
		}
		isErr := stopReason == stopReasonError
		isTimeout := timedOutIn != 0
		errMsg = strings.TrimSpace(errMsg)

		pAcc := providerAccs[provider]
		if pAcc == nil {
			pAcc = &healthAcc{provider: provider, key: provider}
			providerAccs[provider] = pAcc
		}
		pAcc.addNewestFirst(tsMS, isErr, isTimeout, errMsg)

		if model != "" {
			modelKey := provider + "/" + model
			mAcc := modelAccs[modelKey]
			if mAcc == nil {
				mAcc = &healthAcc{provider: provider, model: model, key: modelKey}
				modelAccs[modelKey] = mAcc
			}
			mAcc.addNewestFirst(tsMS, isErr, isTimeout, errMsg)
		}
	}
	if err := rows.Err(); err != nil {
		return ModelHealthResponse{}, err
	}

	for key, acc := range providerAccs {
		resp.Providers[key] = acc.finish()
	}
	for key, acc := range modelAccs {
		resp.Models[key] = acc.finish()
	}

	if q, ok, err := s.latestClaudeQuotaHealth(ctx); err != nil {
		return ModelHealthResponse{}, err
	} else if ok {
		resp.Quotas[providerCClaude] = q
		resp.QuotaGroups = append(resp.QuotaGroups, q)
		mergeProviderQuotaHealth(resp.Providers, providerCClaude, q)
	}

	if q, ok, err := s.latestCCRemoteQuotaHealth(ctx); err != nil {
		return ModelHealthResponse{}, err
	} else if ok {
		resp.Quotas[providerCCRemote] = q
		resp.QuotaGroups = append(resp.QuotaGroups, q)
		mergeProviderQuotaHealth(resp.Providers, providerCCRemote, q)
	}

	agyGroups, agyOverall, ok, err := s.latestAgyQuotaHealth(ctx)
	if err != nil {
		return ModelHealthResponse{}, err
	}
	if ok {
		resp.Quotas[providerAntigravity] = agyOverall
		resp.QuotaGroups = append(resp.QuotaGroups, agyGroups...)
		mergeProviderQuotaHealth(resp.Providers, providerAntigravity, agyOverall)
	}

	sort.Slice(resp.QuotaGroups, func(i, j int) bool {
		if resp.QuotaGroups[i].Provider != resp.QuotaGroups[j].Provider {
			return resp.QuotaGroups[i].Provider < resp.QuotaGroups[j].Provider
		}
		return resp.QuotaGroups[i].Group < resp.QuotaGroups[j].Group
	})

	return resp, nil
}

func mergeProviderQuotaHealth(providers map[string]ModelHealthEntry, provider string, quota QuotaHealthEntry) {
	entry, exists := providers[provider]
	if !exists {
		entry = ModelHealthEntry{
			Provider: provider,
			Key:      provider,
			Status:   HealthStatusHealthy,
		}
	}
	rem := quota.RemainingPct
	entry.RemainingPct = &rem
	entry.QuotaLow = quota.QuotaLow
	entry.QuotaWindow = quota.Window
	if quota.QuotaLow && entry.Status == HealthStatusHealthy {
		entry.Status = HealthStatusQuotaLow
	}
	providers[provider] = entry
}

func (s *Store) latestClaudeQuotaHealth(ctx context.Context) (QuotaHealthEntry, bool, error) {
	return s.latestClaudeTableQuotaHealth(ctx, tableClaudeQuota, providerCClaude, "cclaude")
}

func (s *Store) latestCCRemoteQuotaHealth(ctx context.Context) (QuotaHealthEntry, bool, error) {
	return s.latestClaudeTableQuotaHealth(ctx, tableCCRemoteQuota, providerCCRemote, "cc-remote")
}

func (s *Store) latestClaudeTableQuotaHealth(ctx context.Context, table, provider, label string) (QuotaHealthEntry, bool, error) {
	tbl, err := validateQuotaTable(table)
	if err != nil {
		return QuotaHealthEntry{}, false, err
	}
	var captured int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(ts_ms), 0) FROM `+tbl).Scan(&captured); err != nil {
		return QuotaHealthEntry{}, false, err
	}
	if captured <= 0 {
		return QuotaHealthEntry{}, false, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT window_key, utilization, resets_at_ms
FROM `+tbl+`
WHERE ts_ms = ?`, captured)
	if err != nil {
		return QuotaHealthEntry{}, false, err
	}
	defer rows.Close()

	var (
		found  bool
		best   QuotaHealthEntry
		minRem = math.MaxFloat64
	)
	for rows.Next() {
		var (
			windowKey string
			util      float64
			resetsAt  int64
		)
		if err := rows.Scan(&windowKey, &util, &resetsAt); err != nil {
			return QuotaHealthEntry{}, false, err
		}
		rem := clampPercent(100 - util)
		if !found || rem < minRem {
			found = true
			minRem = rem
			low := rem <= ModelHealthQuotaLowPct
			status := HealthStatusHealthy
			if low {
				status = HealthStatusQuotaLow
			}
			best = QuotaHealthEntry{
				Provider:     provider,
				Label:        label,
				Status:       status,
				QuotaLow:     low,
				RemainingPct: rem,
				Window:       strings.TrimSpace(windowKey),
				CapturedAt:   captured,
				ResetsAtMS:   resetsAt,
			}
		}
	}
	if err := rows.Err(); err != nil {
		return QuotaHealthEntry{}, false, err
	}
	return best, found, nil
}

func (s *Store) latestAgyQuotaHealth(ctx context.Context) ([]QuotaHealthEntry, QuotaHealthEntry, bool, error) {
	var captured int64
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(ts_ms), 0) FROM agy_quota_snapshots WHERE error_message = ''`).Scan(&captured)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, QuotaHealthEntry{}, false, err
	}
	if captured <= 0 {
		return nil, QuotaHealthEntry{}, false, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT group_key, group_label, models_text,
       weekly_remaining, weekly_reset_at_ms,
       five_hour_remaining, five_hour_reset_at_ms
FROM agy_quota_snapshots
WHERE ts_ms = ? AND error_message = ''
ORDER BY CASE group_key WHEN 'gemini' THEN 0 WHEN 'claude_gpt' THEN 1 ELSE 2 END, group_key ASC`, captured)
	if err != nil {
		return nil, QuotaHealthEntry{}, false, err
	}
	defer rows.Close()

	var (
		groups  []QuotaHealthEntry
		overall QuotaHealthEntry
		found   bool
		minRem  = math.MaxFloat64
	)
	for rows.Next() {
		var (
			groupKey      string
			groupLabel    string
			modelsText    string
			weeklyRem     float64
			weeklyReset   int64
			fiveHourRem   float64
			fiveHourReset int64
		)
		if err := rows.Scan(&groupKey, &groupLabel, &modelsText, &weeklyRem, &weeklyReset, &fiveHourRem, &fiveHourReset); err != nil {
			return nil, QuotaHealthEntry{}, false, err
		}
		wRem := clampPercent(weeklyRem)
		fRem := clampPercent(fiveHourRem)
		rem := fRem
		win := "five_hour"
		resetAt := fiveHourReset
		if wRem < fRem {
			rem = wRem
			win = "weekly"
			resetAt = weeklyReset
		}
		low := rem <= ModelHealthQuotaLowPct
		status := HealthStatusHealthy
		if low {
			status = HealthStatusQuotaLow
		}
		entry := QuotaHealthEntry{
			Provider:     providerAntigravity,
			Group:        strings.TrimSpace(groupKey),
			Label:        strings.TrimSpace(groupLabel),
			Models:       strings.TrimSpace(modelsText),
			Status:       status,
			QuotaLow:     low,
			RemainingPct: rem,
			Window:       win,
			CapturedAt:   captured,
			ResetsAtMS:   resetAt,
		}
		groups = append(groups, entry)
		if !found || rem < minRem {
			found = true
			minRem = rem
			overall = entry
			overall.Group = ""
			overall.Label = "Antigravity"
		}
	}
	if err := rows.Err(); err != nil {
		return nil, QuotaHealthEntry{}, false, err
	}
	return groups, overall, found, nil
}

func clampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return math.Round(v*10) / 10
}
