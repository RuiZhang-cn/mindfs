package llmstat

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fixtureSession = `{"type":"session","version":3,"id":"s-1","timestamp":"2026-11-16T10:00:00.000Z","cwd":"C:\\work\\demo"}`

const fixtureOK = `{"type":"message","id":"m1","timestamp":1794823200000,"message":{"role":"assistant","api":"openai-completions","provider":"nexav","model":"deepseek-v4.1-flash","usage":{"input":1000,"output":200,"cacheRead":3000,"cacheWrite":0,"reasoningTokens":50,"cost":{"input":0.00016,"output":0.000128,"cacheRead":0.00001,"cacheWrite":0,"total":0.000298}},"stopReason":"stop","timestamp":1794823200000,"duration":2000,"ttft":800,"credentialId":7}}`

const fixtureError = `{"type":"message","id":"m2","timestamp":1794823260000,"message":{"role":"assistant","api":"openai-completions","provider":"nexav-gpt","model":"gpt-6.1-sol","usage":{"input":500,"output":0,"cacheRead":0,"cacheWrite":0,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}},"stopReason":"error","errorMessage":"stream error: request timed out with key sk-abcdef1234567890","timestamp":1794823260000,"duration":30000,"ttft":0}}`

const fixtureUsage = `{"type":"model_usage","id":"u1","timestamp":"2026-11-16T10:10:00.000Z","purpose":"job-caption","api":"openai-completions","provider":"deepseek","model":"deepseek-flash","usage":{"input":400,"output":100,"cacheRead":0,"cacheWrite":0,"cost":{"input":0.0001,"output":0.0001,"cacheRead":0,"cacheWrite":0,"total":0.0002}},"stopReason":"length"}`

func fixture(extra string) string {
	return strings.Join([]string{fixtureSession, fixtureOK, fixtureError, fixtureUsage + "\n" + extra}, "\n")
}

func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	sessions := filepath.Join(dir, "sessions", "--C--work-demo--")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := Open(filepath.Join(dir, "llm-usage.db"), filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	store.now = func() time.Time { return time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC) }
	return store, sessions
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestIngestAndOverview(t *testing.T) {
	store, sessions := newTestStore(t)
	writeFile(t, filepath.Join(sessions, "session.jsonl"), fixture(""))

	result, err := store.Ingest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Inserted != 3 {
		t.Fatalf("inserted = %d, want 3", result.Inserted)
	}
	if result.BadLines != 0 {
		t.Fatalf("bad lines = %d, want 0", result.BadLines)
	}

	// A second pass over an unchanged file must not duplicate rows.
	again, err := store.Ingest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if again.Inserted != 0 {
		t.Fatalf("second pass inserted = %d, want 0", again.Inserted)
	}

	overview, err := store.Overview(context.Background(), Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if overview.Overall.Requests != 3 {
		t.Fatalf("requests = %d, want 3", overview.Overall.Requests)
	}
	if overview.Overall.Errors != 1 || overview.Overall.Timeouts != 1 {
		t.Fatalf("errors/timeouts = %d/%d, want 1/1", overview.Overall.Errors, overview.Overall.Timeouts)
	}
	// The failed call carried no price because it never completed; that is not
	// a missing price and must not show up as unpriced.
	if overview.Overall.Unpriced != 0 {
		t.Fatalf("unpriced = %d, want 0", overview.Overall.Unpriced)
	}

	var nexav *GroupStat
	for i := range overview.ByProvider {
		if overview.ByProvider[i].Provider == "nexav" {
			nexav = &overview.ByProvider[i]
		}
	}
	if nexav == nil {
		t.Fatal("nexav group missing")
	}
	if !nexav.CacheReported || nexav.CacheRate == nil {
		t.Fatal("cache should be reported for nexav")
	}
	if got, want := *nexav.CacheRate, 3000.0/4000.0; got < want-1e-9 || got > want+1e-9 {
		t.Fatalf("cache rate = %v, want %v", got, want)
	}
	// no-cache cost = 4000 tokens * (0.00016/1000) + 0.000128 = 0.000768
	if want := 0.000768 - 0.000298; nexav.CacheSavings < want-1e-12 || nexav.CacheSavings > want+1e-12 {
		t.Fatalf("cache savings = %v, want %v", nexav.CacheSavings, want)
	}
	if nexav.TTFTMsP50 != 800 {
		t.Fatalf("ttft p50 = %d, want 800", nexav.TTFTMsP50)
	}
	if nexav.CostPer1k <= 0 {
		t.Fatalf("cost per 1k = %v, want > 0", nexav.CostPer1k)
	}

	// A provider that never reports cache counters must expose a null rate.
	for _, group := range overview.ByProvider {
		if group.Provider == "deepseek" && group.CacheRate != nil {
			t.Fatalf("deepseek cache rate = %v, want null", *group.CacheRate)
		}
	}

	records, next, err := store.Requests(context.Background(), RequestQuery{Limit: 10, Status: "error"})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || next != "" {
		t.Fatalf("error page = %d next=%q, want 1 empty", len(records), next)
	}
	if records[0].Folder != `C:\work\demo` {
		t.Fatalf("folder = %q", records[0].Folder)
	}
	if !records[0].TimedOut {
		t.Fatal("timed_out not detected")
	}
	if want := "stream error: request timed out with key ***"; records[0].ErrorMessage != want {
		t.Fatalf("error message = %q, want %q", records[0].ErrorMessage, want)
	}
}

func TestIngestAppendsOnlyNewLines(t *testing.T) {
	store, sessions := newTestStore(t)
	path := filepath.Join(sessions, "session.jsonl")
	full := fixture("")
	partial := full[:len(full)-40]
	writeFile(t, path, partial)

	first, err := store.Ingest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if first.Inserted != 2 {
		t.Fatalf("first pass inserted = %d, want 2 (partial tail skipped)", first.Inserted)
	}

	writeFile(t, path, full)
	second, err := store.Ingest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if second.Inserted != 1 {
		t.Fatalf("second pass inserted = %d, want 1", second.Inserted)
	}
}

func TestIngestRewrittenFileRestartsAtBoundary(t *testing.T) {
	store, sessions := newTestStore(t)
	path := filepath.Join(sessions, "session.jsonl")
	writeFile(t, path, fixture(""))
	if _, err := store.Ingest(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Rewrite the file with different content of a similar length: the stored
	// offset no longer lands on a newline, so the pass must restart at zero.
	replaced := strings.ReplaceAll(fixture(""), "nexav", "nexav")
	replaced = strings.Replace(replaced, "m1", "m9", 1)
	writeFile(t, path, replaced)
	result, err := store.Ingest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.BadLines != 0 {
		t.Fatalf("bad lines after rewrite = %d, want 0", result.BadLines)
	}
	// Duplicate ids are ignored, so the rewrite only reports the new id.
	if result.Inserted != 1 {
		t.Fatalf("inserted after rewrite = %d, want 1", result.Inserted)
	}
}

func TestForkCopiesAreCountedOnce(t *testing.T) {
	store, sessions := newTestStore(t)
	writeFile(t, filepath.Join(sessions, "origin.jsonl"), fixture(""))
	// A fork copies historical entries verbatim, entry ids included.
	writeFile(t, filepath.Join(sessions, "fork.jsonl"), fixture(""))
	result, err := store.Ingest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Inserted != 3 {
		t.Fatalf("inserted = %d, want 3 across both files", result.Inserted)
	}
}

func TestMissingSessionsDirStillPrunes(t *testing.T) {
	store, sessions := newTestStore(t)
	writeFile(t, filepath.Join(sessions, "session.jsonl"), fixture(""))
	if _, err := store.Ingest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(filepath.Dir(sessions), "")); err == nil {
		// ignore: the parent may not be removable on Windows while the db lives there
	}
	if err := os.Rename(sessions, sessions+"-gone"); err != nil {
		t.Skipf("cannot move sessions dir: %v", err)
	}
	store.now = func() time.Time { return time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC) }
	result, err := store.Ingest(context.Background())
	if err != nil {
		t.Fatalf("missing sessions dir must not fail ingest: %v", err)
	}
	if result.Pruned != 2 {
		t.Fatalf("pruned = %d, want 2 (errors survive)", result.Pruned)
	}
}

func TestOverlongAndCRLFLines(t *testing.T) {
	store, sessions := newTestStore(t)
	huge := `{"type":"message","id":"big","timestamp":1794823200000,"message":{"role":"assistant","provider":"nexav","model":"x","usage":{"input":1,"output":1,"cost":{"total":0.1}},"pad":"` +
		strings.Repeat("A", maxLineBytes+1024) + `"}}`
	content := fixtureSession + "\r\n" + fixtureOK + "\r\n" + huge + "\r\n" + fixtureUsage + "\r\n"
	writeFile(t, filepath.Join(sessions, "session.jsonl"), content)

	result, err := store.Ingest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Inserted != 2 {
		t.Fatalf("inserted = %d, want 2 (overlong line dropped)", result.Inserted)
	}
	if result.BadLines != 1 {
		t.Fatalf("bad lines = %d, want 1", result.BadLines)
	}
	overview, err := store.Overview(context.Background(), Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if overview.Overall.Requests != 2 {
		t.Fatalf("requests = %d, want 2", overview.Overall.Requests)
	}
}

func TestPaginationWithTiedTimestamps(t *testing.T) {
	store, sessions := newTestStore(t)
	var lines []string
	lines = append(lines, fixtureSession)
	for i := range 5 {
		lines = append(lines, fmt.Sprintf(
			`{"type":"message","id":"p%d","timestamp":1794823200000,"message":{"role":"assistant","provider":"nexav","model":"m","usage":{"input":10,"output":5,"cost":{"input":0.001,"output":0.001,"total":0.002}},"stopReason":"stop","timestamp":1794823200000,"duration":100,"ttft":50}}`, i))
	}
	writeFile(t, filepath.Join(sessions, "session.jsonl"), strings.Join(lines, "\n")+"\n")
	if _, err := store.Ingest(context.Background()); err != nil {
		t.Fatal(err)
	}

	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < 4; page++ {
		records, next, err := store.Requests(context.Background(), RequestQuery{Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range records {
			if seen[record.ID] {
				t.Fatalf("duplicate id across pages: %s", record.ID)
			}
			seen[record.ID] = true
		}
		if next == "" {
			break
		}
		cursor = next
	}
	if len(seen) != 5 {
		t.Fatalf("paged over %d records, want 5", len(seen))
	}
}

func TestInvalidFilterValues(t *testing.T) {
	store, _ := newTestStore(t)
	ctx := context.Background()
	if _, _, err := store.Requests(ctx, RequestQuery{Status: "bogus"}); err != ErrInvalidStatus {
		t.Fatalf("status err = %v, want ErrInvalidStatus", err)
	}
	if _, _, err := store.Requests(ctx, RequestQuery{Cursor: "not-a-cursor"}); err != ErrInvalidCursor {
		t.Fatalf("cursor err = %v, want ErrInvalidCursor", err)
	}
	from := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	if _, _, err := store.Requests(ctx, RequestQuery{Filter: Filter{From: from, To: from}}); err != ErrInvalidRange {
		t.Fatalf("range err = %v, want ErrInvalidRange", err)
	}
}

func TestPruneKeepsErrors(t *testing.T) {
	store, sessions := newTestStore(t)
	writeFile(t, filepath.Join(sessions, "session.jsonl"), fixture(""))
	if _, err := store.Ingest(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Jump the clock past the retention window: only the failed row survives.
	store.now = func() time.Time { return time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC) }
	result, err := store.Ingest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Pruned != 2 {
		t.Fatalf("pruned = %d, want 2", result.Pruned)
	}
	overview, err := store.Overview(context.Background(), Filter{
		From: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		To:   time.Date(2027, 6, 2, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if overview.Overall.Requests != 1 || overview.Overall.Errors != 1 {
		t.Fatalf("after prune requests/errors = %d/%d, want 1/1",
			overview.Overall.Requests, overview.Overall.Errors)
	}
}

func TestBucketAlignmentUsesOffset(t *testing.T) {
	// 2026-11-16T17:30Z is 01:30 next day in +08:00.
	ts := time.Date(2026, 11, 16, 17, 30, 0, 0, time.UTC).UnixMilli()
	day := int64(24 * time.Hour / time.Millisecond)
	utcKey := bucketKey(ts, day, 0)
	localKey := bucketKey(ts, day, 8*60*60*1000)
	if utcKey == localKey {
		t.Fatal("day bucketing ignored the timezone offset")
	}
	aligned := time.UnixMilli(localKey).UTC().Add(8 * time.Hour)
	if aligned.Hour() != 0 || aligned.Minute() != 0 {
		t.Fatalf("local bucket start = %v, want local midnight", aligned)
	}
}

func TestPercentile(t *testing.T) {
	values := []int64{100, 200, 300, 400, 500}
	cases := []struct {
		p    float64
		want int64
	}{
		{0.5, 300},
		{0.9, 500},
		{0, 100},
	}
	for _, tc := range cases {
		if got := percentile(values, tc.p); got != tc.want {
			t.Fatalf("percentile(%v) = %d, want %d", tc.p, got, tc.want)
		}
	}
	if got := percentile(nil, 0.5); got != 0 {
		t.Fatalf("percentile(nil) = %d, want 0", got)
	}
}
