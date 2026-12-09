package llmstat

import (
	"context"
	"errors"
	"testing"
	"time"
)

func waitClaudeQuotaIdle(t *testing.T, store *Store, f Filter) ClaudeQuotaResponse {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := store.ClaudeQuota(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		if !resp.InProgress {
			return resp
		}
		if time.Now().After(deadline) {
			t.Fatal("claude quota capture did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestClaudeQuotaRefreshTrendAndFailure(t *testing.T) {
	store, _ := newTestStore(t)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	window := Filter{From: now.Add(-24 * time.Hour), To: now.Add(time.Hour)}

	// An older capture without the weekly window must still show up on the trend.
	if err := store.InsertClaudeQuotaSnapshot(context.Background(), ClaudeQuotaCapture{
		CapturedAtMS: now.Add(-time.Hour).UnixMilli(),
		Plan:         "CC Cloud",
		Windows:      []ClaudeQuotaWindow{{Key: "five_hour", Utilization: 3}},
	}); err != nil {
		t.Fatal(err)
	}

	resetAt := now.Add(3 * time.Hour).UnixMilli()
	store.claudeQuotaRunner = func(context.Context) (ClaudeQuotaCapture, error) {
		return ClaudeQuotaCapture{
			CapturedAtMS: now.UnixMilli(),
			Plan:         "CC Cloud",
			Tier:         "budget",
			Windows: []ClaudeQuotaWindow{
				{Key: "seven_day", Utilization: 1, ResetsAtMS: now.Add(100 * time.Hour).UnixMilli()},
				{Key: "five_hour", Utilization: 12, ResetsAtMS: resetAt},
			},
		}, nil
	}
	if started, available := store.TryRefreshClaudeQuota(); !started || !available {
		t.Fatalf("TryRefreshClaudeQuota = (%v, %v), want (true, true)", started, available)
	}
	resp := waitClaudeQuotaIdle(t, store, window)

	if resp.CapturedAt != now.UnixMilli() || resp.Plan != "CC Cloud" || resp.Tier != "budget" {
		t.Fatalf("snapshot meta = %d %q %q", resp.CapturedAt, resp.Plan, resp.Tier)
	}
	if len(resp.Latest) != 2 || resp.Latest[0].Key != "five_hour" || resp.Latest[0].ResetsAtMS != resetAt {
		t.Fatalf("latest = %+v, want five_hour first", resp.Latest)
	}
	if len(resp.History) != 2 {
		t.Fatalf("history = %+v, want 2 points", resp.History)
	}
	if p := resp.History[0]; p.FiveHour == nil || *p.FiveHour != 3 || p.SevenDay != nil {
		t.Fatalf("first point = %+v", p)
	}
	if p := resp.History[1]; p.FiveHour == nil || *p.FiveHour != 12 || p.SevenDay == nil || *p.SevenDay != 1 {
		t.Fatalf("second point = %+v", p)
	}

	// A failed capture keeps the last snapshot and surfaces the error.
	store.claudeQuotaRunner = func(context.Context) (ClaudeQuotaCapture, error) {
		return ClaudeQuotaCapture{}, errors.New("cclaude bridge unreachable")
	}
	store.TryRefreshClaudeQuota()
	resp = waitClaudeQuotaIdle(t, store, window)
	if resp.LastError == "" || resp.CapturedAt != now.UnixMilli() {
		t.Fatalf("after failure: last_error=%q captured_at=%d", resp.LastError, resp.CapturedAt)
	}

	// The failed attempt just happened, so the background tick must not retry yet.
	store.maybeAutoRefreshClaudeQuota(context.Background())
	if resp, _ := store.ClaudeQuota(context.Background(), window); resp.InProgress {
		t.Fatal("auto refresh retried inside the interval")
	}
}
