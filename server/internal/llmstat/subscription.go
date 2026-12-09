package llmstat

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// subscriptionValueWindow is the trailing span whose API-equivalent cost is
// compared against one monthly fee.
const subscriptionValueWindow = 30 * 24 * time.Hour

// SubscriptionUsage describes a flat-fee provider: how much of its rate limits
// is used and what its traffic would have cost at API list price. Percentages
// are the share already used (0-100); unknown values stay null.
type SubscriptionUsage struct {
	Plan                   string   `json:"plan"`
	MonthlyPriceUSD        float64  `json:"monthly_price_usd"`
	FiveHourPct            *float64 `json:"five_hour_pct"`
	SevenDayPct            *float64 `json:"seven_day_pct"`
	FiveHourResetsAtMS     *int64   `json:"five_hour_resets_at_ms"`
	SevenDayResetsAtMS     *int64   `json:"seven_day_resets_at_ms"`
	CapturedAtMS           *int64   `json:"captured_at_ms"`
	APIEquivMonthToDateUSD *float64 `json:"api_equiv_month_to_date_usd"`
	ValueMultiple          *float64 `json:"value_multiple"`
}

// SubscriptionUsage returns the usage card data for a subscription provider,
// or nil for any other provider.
func (s *Store) SubscriptionUsage(ctx context.Context, provider string) (*SubscriptionUsage, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	return s.subscriptionUsage(ctx, provider)
}

func (s *Store) subscriptionUsage(ctx context.Context, provider string) (*SubscriptionUsage, error) {
	var (
		usage *SubscriptionUsage
		err   error
	)
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case providerCClaude:
		usage, err = s.claudeSubscriptionUsage(ctx)
	case providerAntigravity:
		usage, err = s.agySubscriptionUsage(ctx)
	default:
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if override := providerMonthlyCostOverride(s.metaFile, provider); override > 0 {
		usage.MonthlyPriceUSD = override
	}

	since := s.now().Add(-subscriptionValueWindow).UnixMilli()
	var equiv float64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(cost_total), 0) FROM llm_requests WHERE provider = ? AND ts_ms >= ?`,
		provider, since).Scan(&equiv); err != nil {
		return nil, err
	}
	// Antigravity rows carry no token prices, so a zero there means unknown.
	if equiv > 0 || !strings.EqualFold(provider, providerAntigravity) {
		usage.APIEquivMonthToDateUSD = &equiv
		if usage.MonthlyPriceUSD > 0 {
			multiple := equiv / usage.MonthlyPriceUSD
			usage.ValueMultiple = &multiple
		}
	}
	return usage, nil
}

// claudeSubscriptionUsage reads the latest claude_quota_snapshots capture.
func (s *Store) claudeSubscriptionUsage(ctx context.Context) (*SubscriptionUsage, error) {
	usage := &SubscriptionUsage{}
	var captured int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(ts_ms), 0) FROM claude_quota_snapshots`).Scan(&captured); err != nil {
		return nil, err
	}
	if captured <= 0 {
		return usage, nil
	}
	usage.CapturedAtMS = &captured
	rows, err := s.db.QueryContext(ctx,
		`SELECT window_key, utilization, resets_at_ms, plan, tier FROM claude_quota_snapshots WHERE ts_ms = ?`, captured)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var plan, tier string
	for rows.Next() {
		var (
			key    string
			util   float64
			resets int64
		)
		if err := rows.Scan(&key, &util, &resets, &plan, &tier); err != nil {
			return nil, err
		}
		pct, at := util, nullableMS(resets)
		switch key {
		case "five_hour":
			usage.FiveHourPct, usage.FiveHourResetsAtMS = &pct, at
		case "seven_day":
			usage.SevenDayPct, usage.SevenDayResetsAtMS = &pct, at
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	usage.Plan, usage.MonthlyPriceUSD = claudePlan(plan, tier)
	return usage, nil
}

// SubscriptionRate converts cclaude API-equivalent USD into rate-limit
// percentage points, calibrated from the latest quota capture: the window's
// used percentage divided by the API-equivalent cost recorded inside that
// window. A nil rate means the window had no recorded traffic to calibrate on.
type SubscriptionRate struct {
	FiveHourPctPerUSD *float64
	SevenDayPctPerUSD *float64
}

func (s *Store) claudeSubscriptionRate(ctx context.Context) (SubscriptionRate, error) {
	var rate SubscriptionRate
	usage, err := s.claudeSubscriptionUsage(ctx)
	if err != nil || usage.CapturedAtMS == nil {
		return rate, err
	}
	captured := *usage.CapturedAtMS
	calibrate := func(pct *float64, resetsAt *int64, span time.Duration) (*float64, error) {
		if pct == nil || *pct <= 0 {
			return nil, nil
		}
		start := captured - span.Milliseconds()
		if resetsAt != nil && *resetsAt > 0 {
			start = *resetsAt - span.Milliseconds()
		}
		var equiv float64
		if err := s.db.QueryRowContext(ctx,
			`SELECT COALESCE(SUM(cost_total), 0) FROM llm_requests WHERE provider = ? AND ts_ms >= ? AND ts_ms <= ?`,
			providerCClaude, start, captured).Scan(&equiv); err != nil {
			return nil, err
		}
		if equiv <= 0 {
			return nil, nil
		}
		r := *pct / equiv
		return &r, nil
	}
	if rate.FiveHourPctPerUSD, err = calibrate(usage.FiveHourPct, usage.FiveHourResetsAtMS, 5*time.Hour); err != nil {
		return rate, err
	}
	rate.SevenDayPctPerUSD, err = calibrate(usage.SevenDayPct, usage.SevenDayResetsAtMS, 7*24*time.Hour)
	return rate, err
}

// claudePlan names the plan and its list monthly price from the OAuth
// subscriptionType and rateLimitTier (e.g. "max" + "default_claude_max_20x")
// or CC Cloud budget tier.
func claudePlan(plan, tier string) (string, float64) {
	plan = strings.ToLower(strings.TrimSpace(plan))
	tier = strings.ToLower(strings.TrimSpace(tier))
	switch {
	case plan == "cc cloud" || plan == "cclaude" || tier == "budget":
		return "CC Cloud", 0
	case plan == "max" && strings.Contains(tier, "20x"):
		return "max20x", 200
	case plan == "max":
		return "max5x", 100
	case plan == "pro":
		return "pro", 20
	default:
		return plan, 0
	}
}

// agySubscriptionUsage reads the latest Antigravity quota capture and reports
// its most exhausted model group, which is the limit that blocks first.
func (s *Store) agySubscriptionUsage(ctx context.Context) (*SubscriptionUsage, error) {
	usage := &SubscriptionUsage{Plan: "antigravity", MonthlyPriceUSD: antigravityMonthlyUSD}
	var captured int64
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(ts_ms), 0) FROM agy_quota_snapshots WHERE error_message = ''`).Scan(&captured)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if captured <= 0 {
		return usage, nil
	}
	usage.CapturedAtMS = &captured
	rows, err := s.db.QueryContext(ctx, `
SELECT weekly_remaining, weekly_reset_at_ms, five_hour_remaining, five_hour_reset_at_ms
FROM agy_quota_snapshots WHERE ts_ms = ? AND error_message = ''`, captured)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			weekly, fiveHour           float64
			weeklyReset, fiveHourReset int64
		)
		if err := rows.Scan(&weekly, &weeklyReset, &fiveHour, &fiveHourReset); err != nil {
			return nil, err
		}
		if used := 100 - weekly; usage.SevenDayPct == nil || used > *usage.SevenDayPct {
			usage.SevenDayPct, usage.SevenDayResetsAtMS = &used, nullableMS(weeklyReset)
		}
		if used := 100 - fiveHour; usage.FiveHourPct == nil || used > *usage.FiveHourPct {
			usage.FiveHourPct, usage.FiveHourResetsAtMS = &used, nullableMS(fiveHourReset)
		}
	}
	return usage, rows.Err()
}

func nullableMS(ms int64) *int64 {
	if ms <= 0 {
		return nil
	}
	return &ms
}
