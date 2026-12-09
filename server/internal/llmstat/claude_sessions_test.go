package llmstat

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestClaudeSessionsSyncPricingAndCostExclusion(t *testing.T) {
	ctx := context.Background()
	store, _ := newTestStore(t)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	ts := now.Add(-2 * time.Hour).UnixMilli()

	// One paid OMP request: the only money that belongs in `cost`.
	if _, err := store.insertBatch(ctx, []Request{{
		ID: "omp-1", SessionFile: "--C--work--/a.jsonl", Agent: agentOMP, Source: sourceModelUsage,
		Timestamp: ts, Provider: "deepseek", Model: "deepseek-flash", API: "openai-completions",
		InputTokens: 100, OutputTokens: 10, CostTotal: 1.5, CostInput: 1, CostOutput: 0.5, StopReason: "stop",
	}}); err != nil {
		t.Fatal(err)
	}

	capture := ClaudeSessionsCapture{
		Rows: []ClaudeSessionRow{
			{RowID: 101, SessionID: "s1", RequestID: "101", TimestampMS: ts, DurationMS: 4000, TTFTMS: 320, Model: "claude-opus-5-5",
				StopReason: "end_turn", Cwd: `C:\xiangmu\MindFS-OMP`,
				InputTokens: 1_000_000, OutputTokens: 100_000, CacheReadTokens: 2_000_000,
				CacheWriteTokens: 300_000, CacheWrite1hTokens: 300_000},
			{RowID: 102, SessionID: "s1", RequestID: "102", TimestampMS: ts + 5000, DurationMS: 2500, Model: "claude-sonnet-4-5",
				StopReason: "tool_use", Cwd: `C:\xiangmu\MindFS-OMP`,
				InputTokens: 1_000_000, CacheWriteTokens: 1_000_000, CostUSD: 6.75},
		},
		Sessions: []ClaudeSessionInfo{{SessionID: "s1", Title: "PONG reply test", Cwd: `C:\xiangmu\MindFS-OMP`}},
		Quota: &ClaudeQuotaCapture{
			CapturedAtMS: now.UnixMilli(),
			Plan:         "CC Cloud",
			Tier:         "budget",
			Windows: []ClaudeQuotaWindow{
				{Key: "five_hour", Utilization: 72, ResetsAtMS: now.Add(time.Hour).UnixMilli()},
				{Key: "seven_day", Utilization: 9},
			},
		},
	}
	var sinces []int64
	store.claudeSessionsRunner = func(_ context.Context, since int64) (ClaudeSessionsCapture, error) {
		sinces = append(sinces, since)
		return capture, nil
	}
	if _, ran, err := store.SyncClaudeSessions(ctx); err != nil || !ran {
		t.Fatalf("first sync ran=%v err=%v", ran, err)
	}

	// A later sync re-reports row 101 with its final counters: still one row, updated.
	capture.Rows[0].OutputTokens = 200_000
	if _, ran, err := store.SyncClaudeSessions(ctx); err != nil || !ran {
		t.Fatalf("second sync ran=%v err=%v", ran, err)
	}
	if want := now.Add(-retentionDays * 24 * time.Hour).UnixMilli(); sinces[0] != want {
		t.Fatalf("empty-store cursor = %d, want retention start %d", sinces[0], want)
	}
	if want := ts + 5000 - claudeSessionsOverlap.Milliseconds(); sinces[1] != want {
		t.Fatalf("cursor = %d, want newest minus one day %d", sinces[1], want)
	}

	var count int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM llm_requests WHERE agent = 'cclaude'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("cclaude rows = %d, want 2 after re-sync", count)
	}

	// Row 101 uses PriceTable fallback (opus-5-5: 1M in x4 + 0.2M out x20 + 2M read x0.2 + 0.3M 1h write x8).
	opus := 4.0 + 4.0 + 0.4 + 2.4
	// Row 102 uses CostUSD from cclaude directly.
	sonnet := 6.75
	reqs, _, err := store.Requests(ctx, RequestQuery{Filter: Filter{From: now.Add(-24 * time.Hour), To: now}})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range reqs {
		if r.ID != "cclaude:101" {
			continue
		}
		if !r.Subscription || r.Unpriced || !near(r.CostTotal, opus) || r.Folder != `C:\xiangmu\MindFS-OMP` || r.DurationMs != 4000 || r.TTFTMs != 320 {
			t.Fatalf("row 101 = %+v", r)
		}
	}

	ov, err := store.Overview(ctx, Filter{From: now.Add(-24 * time.Hour), To: now})
	if err != nil {
		t.Fatal(err)
	}
	if !near(ov.Overall.Cost, 1.5) || !near(ov.Overall.APIEquivCost, opus+sonnet) {
		t.Fatalf("overall cost=%v api_equiv=%v, want 1.5 / %v", ov.Overall.Cost, ov.Overall.APIEquivCost, opus+sonnet)
	}
	var cc *GroupStat
	for i := range ov.ByProvider {
		if ov.ByProvider[i].Provider == providerCClaude {
			cc = &ov.ByProvider[i]
		}
	}
	if cc == nil || !cc.Subscription || cc.Cost != 0 || cc.SubscriptionUsage == nil {
		t.Fatalf("cclaude group = %+v", cc)
	}
	u := cc.SubscriptionUsage
	if u.Plan != "CC Cloud" || u.MonthlyPriceUSD != 0 || u.FiveHourPct == nil || *u.FiveHourPct != 72 ||
		u.SevenDayPct == nil || *u.SevenDayPct != 9 || u.SevenDayResetsAtMS != nil ||
		u.APIEquivMonthToDateUSD == nil || !near(*u.APIEquivMonthToDateUSD, opus+sonnet) ||
		u.ValueMultiple != nil {
		t.Fatalf("subscription usage = %+v", u)
	}
	var bucketCost, bucketEquiv float64
	for _, b := range ov.TimeSeries {
		bucketCost += b.Cost
		bucketEquiv += b.APIEquivCost
	}
	if !near(bucketCost, 1.5) || !near(bucketEquiv, opus+sonnet) {
		t.Fatalf("time series cost=%v api_equiv=%v", bucketCost, bucketEquiv)
	}

	list, err := store.Sessions(ctx, SessionQuery{Filter: Filter{From: now.Add(-24 * time.Hour), To: now}, IncludeExternal: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, s := range list.Sessions {
		if s.SessionName != "PONG reply test" {
			continue
		}
		found = true
		if !s.SubscriptionOnly || s.Stat.Cost != 0 || !near(s.Stat.APIEquivCost, opus+sonnet) || s.Folder != `C:\xiangmu\MindFS-OMP` ||
			len(s.Agents) != 1 || s.Agents[0] != "cclaude" || s.SubscriptionFiveHourPct == nil || s.SubscriptionSevenDayPct == nil {
			t.Fatalf("cclaude session = %+v", s)
		}
	}
	if !found {
		t.Fatalf("cclaude session missing from %+v", list.Sessions)
	}
}

func TestPriceTableOverride(t *testing.T) {
	path := filepath.Join(t.TempDir(), "provider-prices.yml")
	if err := os.WriteFile(path, []byte("models:\n  - match: claude-opus-5.5\n    input: 2\n    output: 10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	table := LoadPriceTable(path)
	if p := table.PriceFor("claude-opus-5-5"); p.Input != 2 || p.Output != 10 || p.CacheRead != 0.2 || p.CacheWrite5m != 2.5 || p.CacheWrite1h != 4 {
		t.Fatalf("override price = %+v", p)
	}
	if p := table.PriceFor("claude-haiku-4-5-20251001"); p.Input != 1 {
		t.Fatalf("haiku-4.5 price = %+v", p)
	}
	if p := table.PriceFor("claude-future-9"); p != fallbackClaudePrice {
		t.Fatalf("unknown model price = %+v", p)
	}
}

func TestPurgeLegacyCCRemoteOnOpen(t *testing.T) {
	dir := t.TempDir()
	dbFile := filepath.Join(dir, "llm-usage.db")
	store, err := Open(dbFile, "")
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	nowMS := time.Now().UTC().UnixMilli()
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO llm_requests (id, session_file, source, agent, agent_session_id, ts_ms, provider, model, cost_total)
VALUES ('cc-remote:s1:r1', 'cc-remote:s1', 'cc-remote', 'cc-remote', 's1', ?, 'cc-remote', 'claude-opus-5-5', 1.25),
       ('omp-keep', 's.jsonl', 'message', 'omp', 's2', ?, 'deepseek', 'deepseek-flash', 0.05)`, nowMS, nowMS); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO llm_ingest_files (path, agent_session_id) VALUES ('cc-remote:s1', 's1'), ('s.jsonl', 's2')`); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertClaudeQuotaSnapshot(ctx, ClaudeQuotaCapture{
		CapturedAtMS: nowMS - 1000, Plan: "pro", Tier: "default_claude_ai",
		Windows: []ClaudeQuotaWindow{{Key: "five_hour", Utilization: 20}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertClaudeQuotaSnapshot(ctx, ClaudeQuotaCapture{
		CapturedAtMS: nowMS, Plan: "CC Cloud", Tier: "budget",
		Windows: []ClaudeQuotaWindow{{Key: "five_hour", Utilization: 12}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(dbFile, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	var legacyReqs, keptReqs, legacyCursors, legacyQuota, keptQuota int
	_ = reopened.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM llm_requests WHERE agent = 'cc-remote' OR provider = 'cc-remote'`).Scan(&legacyReqs)
	_ = reopened.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM llm_requests WHERE id = 'omp-keep'`).Scan(&keptReqs)
	_ = reopened.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM llm_ingest_files WHERE path LIKE 'cc-remote:%'`).Scan(&legacyCursors)
	_ = reopened.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM claude_quota_snapshots WHERE tier = 'default_claude_ai'`).Scan(&legacyQuota)
	_ = reopened.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM claude_quota_snapshots WHERE tier = 'budget'`).Scan(&keptQuota)
	if legacyReqs != 0 || legacyCursors != 0 || legacyQuota != 0 {
		t.Fatalf("legacy cc-remote leftovers: reqs=%d cursors=%d quota=%d", legacyReqs, legacyCursors, legacyQuota)
	}
	if keptReqs != 1 || keptQuota != 1 {
		t.Fatalf("non-legacy rows dropped: keptReqs=%d keptQuota=%d", keptReqs, keptQuota)
	}
}
