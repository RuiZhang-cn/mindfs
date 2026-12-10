package llmstat

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestModelHealthAggregation(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "llm-usage.db"), filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	insertReq := func(id, agent, source, provider, model string, ago time.Duration, stopReason string, timedOut bool, errMsg string) {
		t.Helper()
		ts := now.Add(-ago).UnixMilli()
		_, execErr := store.db.Exec(`
INSERT INTO llm_requests (
	id, session_file, source, agent, ts_ms, provider, model, stop_reason, error_message, timed_out
) VALUES (?, 's.jsonl', ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, source, agent, ts, provider, model, stopReason, errMsg, boolToInt(timedOut))
		if execErr != nil {
			t.Fatal(execErr)
		}
	}

	// 1. Degraded: 4 calls, 1 error (25%), latest call succeeded.
	insertReq("d1", "omp", "message", "p_degraded", "m1", 50*time.Minute, "error", false, "502 bad gateway")
	insertReq("d2", "omp", "message", "p_degraded", "m1", 40*time.Minute, "stop", false, "")
	insertReq("d3", "omp", "message", "p_degraded", "m1", 30*time.Minute, "stop", false, "")
	insertReq("d4", "omp", "message", "p_degraded", "m1", 20*time.Minute, "stop", false, "")

	// 2. Timeout degraded: 3 calls, 1 timeout (33.3%), latest succeeded.
	insertReq("t1", "omp", "message", "p_timeout", "m_to", 45*time.Minute, "error", true, "request timed out")
	insertReq("t2", "omp", "message", "p_timeout", "m_to", 35*time.Minute, "stop", false, "")
	insertReq("t3", "omp", "message", "p_timeout", "m_to", 25*time.Minute, "stop", false, "")

	// 3. Consecutive failures (failing): 3 older ok + latest 2 failed.
	insertReq("s1", "omp", "message", "p_streak", "m_streak", 90*time.Minute, "stop", false, "")
	insertReq("s2", "omp", "message", "p_streak", "m_streak", 80*time.Minute, "stop", false, "")
	insertReq("s3", "omp", "message", "p_streak", "m_streak", 70*time.Minute, "stop", false, "")
	insertReq("s4", "omp", "message", "p_streak", "m_streak", 10*time.Minute, "error", false, "503 unavailable")
	insertReq("s5", "omp", "message", "p_streak", "m_streak", 5*time.Minute, "error", true, "timeout")

	// 4. Small sample consecutive failures: 2/2 failed => failing even with <3 samples.
	insertReq("ss1", "omp", "message", "p_small", "m2", 15*time.Minute, "error", false, "429 rate limit")
	insertReq("ss2", "omp", "message", "p_small", "m2", 5*time.Minute, "error", false, "429 rate limit")

	// 5. Small sample single error (not consecutive, <3 samples) => stays healthy.
	insertReq("f1", "omp", "message", "p_few", "m_few", 25*time.Minute, "error", false, "transient")
	insertReq("f2", "omp", "message", "p_few", "m_few", 10*time.Minute, "stop", false, "")

	// 6. Older than 3h failures must not affect the 3h window.
	insertReq("old1", "omp", "message", "p_old", "m_old", 4*time.Hour, "error", false, "old fail")
	insertReq("old2", "omp", "message", "p_old", "m_old", 3*time.Hour+5*time.Minute, "error", false, "old fail")
	insertReq("old3", "omp", "message", "p_old", "m_old", 10*time.Minute, "stop", false, "")

	// 7. Codex rows must be excluded.
	insertReq("cx1", "codex", "message", "codex", "gpt-5", 10*time.Minute, "error", false, "ignored")
	insertReq("cx2", "codex", "message", "codex", "gpt-5", 5*time.Minute, "error", false, "ignored")

	// 8. Latest cclaude quota snapshot: five_hour 88% used => 12% remaining (quota_low).
	if err := store.InsertClaudeQuotaSnapshot(context.Background(), ClaudeQuotaCapture{
		CapturedAtMS: now.Add(-5 * time.Minute).UnixMilli(),
		Plan:         "max",
		Tier:         "default_claude_max_20x",
		Windows: []ClaudeQuotaWindow{
			{Key: "five_hour", Utilization: 88, ResetsAtMS: now.Add(2 * time.Hour).UnixMilli()},
			{Key: "seven_day", Utilization: 40, ResetsAtMS: now.Add(48 * time.Hour).UnixMilli()},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 9. Latest antigravity quota snapshot: gemini 10.5% weekly remaining (quota_low), claude_gpt 80% (healthy).
	if err := store.InsertAgyQuotaSnapshot(context.Background(), now.Add(-10*time.Minute).UnixMilli(), []AgyQuotaGroup{
		{
			Key:               "gemini",
			Label:             "GEMINI MODELS",
			Models:            "Gemini 4 Neon",
			WeeklyRemaining:   10.5,
			FiveHourRemaining: 50.0,
		},
		{
			Key:               "claude_gpt",
			Label:             "CLAUDE / GPT",
			Models:            "Claude / GPT",
			WeeklyRemaining:   80.0,
			FiveHourRemaining: 90.0,
		},
	}); err != nil {
		t.Fatal(err)
	}

	health, err := store.ModelHealth(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if health.WindowHours != 3 {
		t.Fatalf("WindowHours = %d, want 3", health.WindowHours)
	}

	// Verify degraded model
	deg := health.Models["p_degraded/m1"]
	if deg.Status != HealthStatusDegraded || deg.Requests != 4 || deg.Errors != 1 || math.Abs(deg.ErrorRate-0.25) > 1e-6 {
		t.Fatalf("unexpected degraded entry: %+v", deg)
	}

	// Verify timeout degraded model
	toEntry := health.Models["p_timeout/m_to"]
	if toEntry.Status != HealthStatusDegraded || toEntry.Timeouts != 1 || math.Abs(toEntry.TimeoutRate-1.0/3.0) > 1e-6 {
		t.Fatalf("unexpected timeout entry: %+v", toEntry)
	}

	// Verify consecutive failures => failing
	streak := health.Models["p_streak/m_streak"]
	if streak.Status != HealthStatusFailing || streak.ConsecutiveFailures != 2 || streak.Requests != 5 {
		t.Fatalf("unexpected streak entry: %+v", streak)
	}

	// Verify 2/2 consecutive failures => failing
	small := health.Models["p_small/m2"]
	if small.Status != HealthStatusFailing || small.ConsecutiveFailures != 2 || small.ErrorRate != 1.0 {
		t.Fatalf("unexpected small streak entry: %+v", small)
	}

	// Verify <3 samples with non-consecutive failure => healthy
	few := health.Models["p_few/m_few"]
	if few.Status != HealthStatusHealthy {
		t.Fatalf("expected p_few/m_few healthy, got %+v", few)
	}

	// Verify >3h failures ignored
	old := health.Models["p_old/m_old"]
	if old.Status != HealthStatusHealthy || old.Requests != 1 || old.Errors != 0 {
		t.Fatalf("expected p_old/m_old healthy with 1 recent req, got %+v", old)
	}

	// Verify codex excluded
	if _, exists := health.Providers["codex"]; exists {
		t.Fatalf("codex provider must be excluded from model health")
	}

	// Verify cclaude quota_low
	cq, ok := health.Quotas[providerCClaude]
	if !ok || !cq.QuotaLow || cq.Status != HealthStatusQuotaLow || math.Abs(cq.RemainingPct-12.0) > 1e-6 || cq.Window != "five_hour" {
		t.Fatalf("unexpected cclaude quota health: ok=%v %+v", ok, cq)
	}
	cp := health.Providers[providerCClaude]
	if cp.Status != HealthStatusQuotaLow || !cp.QuotaLow || cp.RemainingPct == nil || math.Abs(*cp.RemainingPct-12.0) > 1e-6 {
		t.Fatalf("unexpected cclaude provider health: %+v", cp)
	}

	// Verify antigravity quota_low and per-group detail
	aq, ok := health.Quotas[providerAntigravity]
	if !ok || !aq.QuotaLow || aq.Status != HealthStatusQuotaLow || math.Abs(aq.RemainingPct-10.5) > 1e-6 || aq.Window != "weekly" {
		t.Fatalf("unexpected antigravity quota health: ok=%v %+v", ok, aq)
	}
	var sawGeminiLow, sawClaudeHealthy bool
	for _, g := range health.QuotaGroups {
		if g.Provider == providerAntigravity && g.Group == "gemini" && g.QuotaLow && math.Abs(g.RemainingPct-10.5) < 1e-6 {
			sawGeminiLow = true
		}
		if g.Provider == providerAntigravity && g.Group == "claude_gpt" && !g.QuotaLow && g.Status == HealthStatusHealthy {
			sawClaudeHealthy = true
		}
	}
	if !sawGeminiLow || !sawClaudeHealthy {
		t.Fatalf("unexpected quota groups: %+v", health.QuotaGroups)
	}
}

func TestApplyCompactionThresholdPreservesYAMLAndComments(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yml")
	orig := `# Top header comment for OMP config
theme: dark # inline theme comment

# Compaction section comment
compaction:
  enabled: true
  reserveTokens: 20000 # keep reserve
  modelThresholds:
    # Existing model comment
    "a/m1": f300000 # keep m1 inline comment
    "b/*": "80%"

# Trailing unrelated section
editor:
  tabSize: 2
`
	if err := os.WriteFile(cfgPath, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Insert new model threshold
	res, err := ApplyCompactionThreshold(cfgPath, "nexav/deepseek-v4.1-flash", "f321000")
	if err != nil {
		t.Fatalf("ApplyCompactionThreshold insert: %v", err)
	}
	if !res.OK || !res.BackedUp || res.Model != "nexav/deepseek-v4.1-flash" || res.Threshold != "f321000" || res.Previous != "" {
		t.Fatalf("unexpected insert result: %+v", res)
	}

	// Backup file must match original verbatim
	bakBytes, err := os.ReadFile(cfgPath + ".bak")
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if string(bakBytes) != orig {
		t.Fatalf("backup content mismatch:\ngot:\n%s\nwant:\n%s", string(bakBytes), orig)
	}

	// Verify comments and unrelated sections remain intact
	updatedBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	updated := string(updatedBytes)
	for _, mustKeep := range []string{
		"# Top header comment for OMP config",
		"theme: dark # inline theme comment",
		"# Compaction section comment",
		"reserveTokens: 20000 # keep reserve",
		"# Existing model comment",
		"# keep m1 inline comment",
		"# Trailing unrelated section",
		"tabSize: 2",
	} {
		if !strings.Contains(updated, mustKeep) {
			t.Fatalf("expected updated YAML to preserve %q, got:\n%s", mustKeep, updated)
		}
	}

	// Verify LoadCompactionPolicy parses the newly inserted value
	policy, err := LoadCompactionPolicy(cfgPath, filepath.Join(dir, "missing-models.yml"))
	if err != nil {
		t.Fatal(err)
	}
	gotEntry, ok := policy.ModelThresholds["nexav/deepseek-v4.1-flash"]
	if !ok || !gotEntry.Fixed || gotEntry.Tokens != 321_000 {
		t.Fatalf("parsed entry = %+v (ok=%v), want fixed 321000", gotEntry, ok)
	}

	// 2. Update existing model threshold and preserve its inline comment
	res2, err := ApplyCompactionThreshold(cfgPath, "a/m1", "f250000")
	if err != nil {
		t.Fatalf("ApplyCompactionThreshold update: %v", err)
	}
	if res2.Previous != "f300000" || res2.Threshold != "f250000" || !res2.BackedUp {
		t.Fatalf("unexpected update result: %+v", res2)
	}
	updated2Bytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updated2Bytes), "# keep m1 inline comment") {
		t.Fatalf("inline comment on updated entry lost:\n%s", string(updated2Bytes))
	}
	policy2, err := LoadCompactionPolicy(cfgPath, filepath.Join(dir, "missing-models.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if e := policy2.ModelThresholds["a/m1"]; !e.Fixed || e.Tokens != 250_000 {
		t.Fatalf("updated a/m1 = %+v, want fixed 250000", e)
	}

	// 3. Support integer token base and percentage formats
	if _, err := ApplyCompactionThreshold(cfgPath, "c/m2", "400000"); err != nil {
		t.Fatalf("apply int threshold: %v", err)
	}
	if _, err := ApplyCompactionThreshold(cfgPath, "d/m3", "75%"); err != nil {
		t.Fatalf("apply percent threshold: %v", err)
	}
	policy3, err := LoadCompactionPolicy(cfgPath, filepath.Join(dir, "missing-models.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if e := policy3.ModelThresholds["c/m2"]; e.Fixed || e.Tokens != 400_000 {
		t.Fatalf("c/m2 = %+v, want token base 400000", e)
	}
	if e := policy3.ModelThresholds["d/m3"]; e.Percent != 75 {
		t.Fatalf("d/m3 = %+v, want 75%%", e)
	}

	// 4. File without compaction section
	noCompPath := filepath.Join(dir, "no-comp.yml")
	if err := os.WriteFile(noCompPath, []byte("# custom\ntheme: light\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyCompactionThreshold(noCompPath, "p/m", "f180000"); err != nil {
		t.Fatalf("apply to file without compaction section: %v", err)
	}
	rawNoComp, err := os.ReadFile(noCompPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawNoComp), "# custom") || !strings.Contains(string(rawNoComp), "theme: light") {
		t.Fatalf("lost existing content:\n%s", string(rawNoComp))
	}

	// 5. Missing file creates new config without backup
	freshPath := filepath.Join(dir, "nested", "config.yml")
	freshRes, err := ApplyCompactionThreshold(freshPath, "p/m", "f120000")
	if err != nil {
		t.Fatalf("apply to fresh file: %v", err)
	}
	if freshRes.BackedUp {
		t.Fatalf("fresh file must report BackedUp=false")
	}

	// 6. Invalid inputs rejected
	for _, badModel := range []string{"", "no-slash", "/model", "provider/", "codex/gpt-5", "a/b\nc"} {
		if _, err := ApplyCompactionThreshold(cfgPath, badModel, "f100000"); !errors.Is(err, ErrInvalidCompactionModel) {
			t.Fatalf("badModel=%q err=%v, want ErrInvalidCompactionModel", badModel, err)
		}
	}
	for _, badThreshold := range []string{"", "f0", "0", "101%", "0%", "-50", "invalid", "f999999999999"} {
		if _, err := ApplyCompactionThreshold(cfgPath, "a/m1", badThreshold); !errors.Is(err, ErrInvalidCompactionThreshold) {
			t.Fatalf("badThreshold=%q err=%v, want ErrInvalidCompactionThreshold", badThreshold, err)
		}
	}
}
