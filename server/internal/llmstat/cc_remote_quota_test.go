package llmstat

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func waitCCRemoteQuotaIdle(t *testing.T, store *Store, f Filter) ClaudeQuotaResponse {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := store.CCRemoteQuota(context.Background(), f)
		if err != nil {
			t.Fatal(err)
		}
		if !resp.InProgress {
			return resp
		}
		if time.Now().After(deadline) {
			t.Fatal("cc-remote quota capture did not finish")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCCRemoteQuotaRefreshPreservesSnapshotsAcrossPurge(t *testing.T) {
	dir := t.TempDir()
	dbFile := filepath.Join(dir, "llm-usage.db")
	store, err := Open(dbFile, filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 11, 0, 15, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	window := Filter{From: now.Add(-24 * time.Hour), To: now.Add(time.Hour)}

	reset5h := now.Add(2 * time.Hour).UnixMilli()
	reset7d := now.Add(96 * time.Hour).UnixMilli()
	store.ccRemoteQuotaRunner = func(context.Context) (ClaudeQuotaCapture, error) {
		return ClaudeQuotaCapture{
			CapturedAtMS: now.UnixMilli(),
			Plan:         "Pro",
			Tier:         "default_claude_ai",
			Windows: []ClaudeQuotaWindow{
				{Key: "seven_day", Utilization: 35, ResetsAtMS: reset7d},
				{Key: "five_hour", Utilization: 100, ResetsAtMS: reset5h},
			},
		}, nil
	}
	if started, available := store.TryRefreshCCRemoteQuota(); !started || !available {
		t.Fatalf("TryRefreshCCRemoteQuota = (%v, %v), want (true, true)", started, available)
	}
	resp := waitCCRemoteQuotaIdle(t, store, window)

	if resp.CapturedAt != now.UnixMilli() || resp.Plan != "Pro" || resp.Tier != "default_claude_ai" {
		t.Fatalf("snapshot meta = %d %q %q", resp.CapturedAt, resp.Plan, resp.Tier)
	}
	if len(resp.Latest) != 2 || resp.Latest[0].Key != "five_hour" || resp.Latest[0].Utilization != 100 || resp.Latest[0].ResetsAtMS != reset5h {
		t.Fatalf("latest = %+v, want five_hour=100 first", resp.Latest)
	}
	if len(resp.History) != 1 || resp.History[0].FiveHour == nil || *resp.History[0].FiveHour != 100 {
		t.Fatalf("history = %+v", resp.History)
	}

	// Verify ModelHealth reports cc-remote exhausted 5h quota cleanly.
	health, err := store.ModelHealth(context.Background())
	if err != nil {
		t.Fatalf("ModelHealth: %v", err)
	}
	q, ok := health.Quotas[providerCCRemote]
	if !ok || !q.QuotaLow || q.RemainingPct != 0 || q.Window != "five_hour" {
		t.Fatalf("cc-remote health quota = %+v (ok=%v)", q, ok)
	}

	// Verify failure keeps existing snapshots and surfaces error.
	store.ccRemoteQuotaRunner = func(context.Context) (ClaudeQuotaCapture, error) {
		return ClaudeQuotaCapture{}, errors.New("ssh host offline")
	}
	store.TryRefreshCCRemoteQuota()
	resp = waitCCRemoteQuotaIdle(t, store, window)
	if resp.LastError == "" || resp.CapturedAt != now.UnixMilli() {
		t.Fatalf("after failure: last_error=%q captured_at=%d", resp.LastError, resp.CapturedAt)
	}

	// Reopening runs purgeLegacyCCRemote(), which must preserve cc_remote_quota_snapshots.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dbFile, filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	afterReopen, err := reopened.CCRemoteQuota(context.Background(), window)
	if err != nil {
		t.Fatal(err)
	}
	if afterReopen.CapturedAt != now.UnixMilli() || len(afterReopen.Latest) != 2 {
		t.Fatalf("cc_remote_quota_snapshots cleared across reopen: %+v", afterReopen)
	}
}
