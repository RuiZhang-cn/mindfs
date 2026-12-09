package llmstat

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCompactionPolicyTriggerMatchesOMP(t *testing.T) {
	policy := CompactionPolicy{
		Enabled:          true,
		ThresholdPercent: -1,
		ThresholdTokens:  -1,
		ModelThresholds: map[string]ModelThreshold{
			"base/*":         {Tokens: 400_000},
			"fixed/*":        {Tokens: 500_000, Fixed: true},
			"fixed/too-big":  {Tokens: 2_000_000, Fixed: true},
			"pct/*":          {Percent: 80},
			"nested/*":       {Tokens: 100_000, Fixed: true},
			"nested/model-*": {Tokens: 200_000, Fixed: true},
		},
	}
	cases := []struct {
		provider, model string
		window, want    int64
	}{
		// 400K base less max(15%, 16384) instead of 850K on the real window.
		{"base", "m", 1_000_000, 340_000},
		{"fixed", "m", 1_000_000, 500_000},
		// A fixed trigger past the window falls back to the window's budget.
		{"fixed", "too-big", 1_000_000, 850_000},
		{"pct", "m", 400_000, 320_000},
		// The longest prefix wins.
		{"nested", "model-x", 1_000_000, 200_000},
		{"nested", "other", 1_000_000, 100_000},
		// No entry: the reserve policy on the real window.
		{"plain", "m", 200_000, 170_000},
		// A defaulted reserve that would eat a tiny window falls back to 15%.
		{"plain", "tiny", 16_000, 13_600},
		// Unknown window: a token base still decides, nothing else can.
		{"base", "m", 0, 340_000},
		{"plain", "m", 0, 0},
	}
	for _, tc := range cases {
		if got := policy.Trigger(tc.provider, tc.model, tc.window); got != tc.want {
			t.Errorf("Trigger(%s/%s, %d) = %d, want %d", tc.provider, tc.model, tc.window, got, tc.want)
		}
	}

	percent := policy
	percent.ThresholdPercent = 80
	// A token base rescales the global percentage: 80% of 400K.
	if got := percent.Trigger("base", "m", 1_000_000); got != 320_000 {
		t.Errorf("percent on base = %d, want 320000", got)
	}
	disabled := policy
	disabled.Enabled = false
	if got := disabled.Trigger("base", "m", 1_000_000); got != 0 {
		t.Errorf("disabled trigger = %d, want 0", got)
	}
}

func TestLoadCompactionPolicyReadsOMPFiles(t *testing.T) {
	dir := t.TempDir()
	configFile := filepath.Join(dir, "config.yml")
	modelsFile := filepath.Join(dir, "models.yml")
	writeFile(t, configFile, `compaction:
  reserveTokens: 20000
  modelThresholds:
    a/*: f300000
    b/*: 150000
    c/*: "80%"
    bad/*: nonsense
`)
	writeFile(t, modelsFile, `providers:
  a:
    models:
      - id: m1
        contextWindow: 1000000
`)
	policy, err := LoadCompactionPolicy(configFile, modelsFile)
	if err != nil {
		t.Fatal(err)
	}
	if policy.ReserveTokens == nil || *policy.ReserveTokens != 20_000 {
		t.Fatalf("reserve = %v, want 20000", policy.ReserveTokens)
	}
	if got := policy.Windows["a/m1"]; got != 1_000_000 {
		t.Fatalf("window = %d, want 1000000", got)
	}
	if entry := policy.ModelThresholds["a/*"]; !entry.Fixed || entry.Tokens != 300_000 || entry.Text != "f300000" {
		t.Fatalf("a/* = %+v", entry)
	}
	if entry := policy.ModelThresholds["b/*"]; entry.Fixed || entry.Tokens != 150_000 {
		t.Fatalf("b/* = %+v", entry)
	}
	if entry := policy.ModelThresholds["c/*"]; entry.Percent != 80 {
		t.Fatalf("c/* = %+v", entry)
	}
	if _, ok := policy.ModelThresholds["bad/*"]; ok {
		t.Fatal("an unparsable entry must be skipped")
	}

	// Missing files mean OMP defaults, not an error.
	defaults, err := LoadCompactionPolicy(filepath.Join(dir, "none.yml"), filepath.Join(dir, "none2.yml"))
	if err != nil || !defaults.Enabled || defaults.ThresholdPercent != -1 {
		t.Fatalf("defaults = %+v, %v", defaults, err)
	}
}

// adviceSession writes one session file: calls grow by growth tokens each and
// compact to residual whenever they reach cutAt (0 = never).
func adviceSession(start time.Time, provider, model string, calls int, startCtx, growth, cutAt, residual int64) string {
	lines := []string{fmt.Sprintf(`{"type":"session","version":3,"id":"s","timestamp":%q,"cwd":"C:\\w"}`, start.UTC().Format(time.RFC3339Nano))}
	size := startCtx
	ts := start.UnixMilli()
	for i := range calls {
		ts += 1000
		if cutAt > 0 && size >= cutAt {
			lines = append(lines, fmt.Sprintf(`{"type":"compaction","id":"c%d-%d","timestamp":%q,"tokensBefore":%d,"tokensAfter":%d,"method":"handoff","summary":"secret text"}`,
				start.UnixMilli(), i, time.UnixMilli(ts).UTC().Format(time.RFC3339Nano), size, residual-5000))
			size = residual
			ts += 1000
		}
		cached := size - growth
		// Uncached input at $1/M, cache reads at $0.01/M (1%).
		lines = append(lines, fmt.Sprintf(`{"type":"message","id":"%s-%d-%d","timestamp":%d,"message":{"role":"assistant","provider":%q,"model":%q,"usage":{"input":%d,"output":100,"cacheRead":%d,"cacheWrite":0,"cost":{"input":%g,"output":0,"cacheRead":%g,"cacheWrite":0,"total":%g}},"stopReason":"stop","timestamp":%d}}`,
			model, start.UnixMilli(), i, ts, provider, model, growth, cached, float64(growth)*1e-6, float64(cached)*1e-8, float64(growth)*1e-6+float64(cached)*1e-8, ts))
		size += growth
	}
	return strings.Join(lines, "\n") + "\n"
}

func TestCompactionAdviceFromHistory(t *testing.T) {
	store, sessions := newTestStore(t)
	base := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	// Long conversations that compact at 120K down to a 40K residual.
	for i := range 4 {
		writeFile(t, filepath.Join(sessions, fmt.Sprintf("long-%d.jsonl", i)),
			adviceSession(base.Add(time.Duration(i)*time.Hour), "p", "long", 300, 20_000, 2_000, 120_000, 40_000))
	}
	// Short conversations that never get near any trigger.
	for i := range 4 {
		writeFile(t, filepath.Join(sessions, fmt.Sprintf("short-%d.jsonl", i)),
			adviceSession(base.Add(time.Duration(i)*time.Hour), "p", "short", 40, 20_000, 2_000, 0, 0))
	}
	if _, err := store.Ingest(context.Background()); err != nil {
		t.Fatal(err)
	}

	policy := CompactionPolicy{
		Enabled: true, ThresholdPercent: -1, ThresholdTokens: -1,
		ModelThresholds: map[string]ModelThreshold{"p/*": {Text: "f120000", Tokens: 120_000, Fixed: true}},
		Windows:         map[string]int64{"p/long": 1_000_000, "p/short": 1_000_000},
	}
	advice, err := store.CompactionAdvice(context.Background(), Filter{From: base.Add(-time.Hour)}, policy)
	if err != nil {
		t.Fatal(err)
	}
	byModel := map[string]CompactionModelAdvice{}
	for _, item := range advice.Models {
		byModel[item.Model] = item
	}

	long, ok := byModel["long"]
	if !ok {
		t.Fatalf("no advice for the long model: %+v", advice.Models)
	}
	if long.Compactions == 0 || long.ObservedTrigger < 120_000 || long.ObservedTrigger > 122_000 {
		t.Fatalf("compactions=%d observed=%d, want >0 and ~120K", long.Compactions, long.ObservedTrigger)
	}
	if long.ResidualTokens != 40_000 || long.RereadTokens != 0 || long.EstimatePooled {
		t.Fatalf("residual=%d reread=%d pooled=%v, want 40000/0/false", long.ResidualTokens, long.RereadTokens, long.EstimatePooled)
	}
	if long.GrowthPerCall < 1_999 || long.GrowthPerCall > 2_001 {
		t.Fatalf("growth = %v, want 2000", long.GrowthPerCall)
	}
	if long.CurrentTrigger != 120_000 || long.ConfigKey != "p/*" {
		t.Fatalf("current=%d key=%q", long.CurrentTrigger, long.ConfigKey)
	}
	// With cache reads at 1%, a 120K trigger compacts too often: rewriting the
	// 40K residual uncached every 40 calls outweighs the cached reads it saves.
	// Per call 0.005*T + (0.01*T + 40K) * 2000/(T - 40K) bottoms out near 160K.
	if long.BestTrigger < 140_000 || long.BestTrigger > 185_000 || long.SavingRatio <= 0.02 {
		t.Fatalf("best=%d saving=%v, want a higher trigger with real savings", long.BestTrigger, long.SavingRatio)
	}
	if long.SuggestedEntry != fmt.Sprintf("f%d", long.BestTrigger) {
		t.Fatalf("suggested = %q", long.SuggestedEntry)
	}
	if long.PeriodSavedCost == nil || *long.PeriodSavedCost <= 0 {
		t.Fatalf("saved cost = %v, want > 0", long.PeriodSavedCost)
	}
	for _, point := range long.Curve {
		if point.Overhead < -1e-9 {
			t.Fatalf("curve point %+v is cheaper than the best trigger", point)
		}
	}

	// Conversations that end at ~100K cost the same at any trigger above it,
	// so lowering the trigger can only add compactions.
	short, ok := byModel["short"]
	if !ok {
		t.Fatalf("no advice for the short model: %+v", advice.Models)
	}
	if !short.EstimatePooled || short.ResidualTokens != 40_000 {
		t.Fatalf("short residual=%d pooled=%v, want the pooled 40000", short.ResidualTokens, short.EstimatePooled)
	}
	if short.SavingRatio > 1e-9 || short.BestTrigger != short.CurrentTrigger || short.SuggestedEntry != "" {
		t.Fatalf("short best=%d current=%d saving=%v entry=%q, want keep current", short.BestTrigger, short.CurrentTrigger, short.SavingRatio, short.SuggestedEntry)
	}
}

func TestOldDatabaseRereadsFilesForCompactions(t *testing.T) {
	store, sessions := newTestStore(t)
	base := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	path := filepath.Join(sessions, "s.jsonl")
	writeFile(t, path, adviceSession(base, "p", "m", 80, 20_000, 2_000, 100_000, 40_000))
	if _, err := store.Ingest(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Simulate a database written before llm_compactions existed: the file's
	// cursor is at its end and no compaction rows are stored.
	if _, err := store.db.Exec(`DELETE FROM llm_compactions`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`PRAGMA user_version = 0`); err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(filepath.Dir(filepath.Dir(sessions)), "llm-usage.db")
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(dbFile, filepath.Dir(sessions))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	result, err := reopened.Ingest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Inserted != 0 {
		t.Fatalf("reread inserted %d requests, want 0 duplicates", result.Inserted)
	}
	var count int
	if err := reopened.db.QueryRow(`SELECT COUNT(*) FROM llm_compactions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("compactions from a file ingested before the upgrade were not picked up")
	}
}
