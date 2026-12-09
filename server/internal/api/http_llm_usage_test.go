package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/llmstat"
	"mindfs/server/internal/session"
)

func TestHTTPHandlerLLMUsageSessionsRequestsAndAgyQuota(t *testing.T) {
	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	root, err := registry.Upsert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	sessionsDir := filepath.Join(dir, "sessions", "--C--work-demo--")
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	uuid := "01a1e111-0000-7000-8000-000000000001"
	ts := time.Now().UTC().Add(-10 * time.Minute).UnixMilli()
	jsonl := `{"type":"session","version":3,"id":"` + uuid + `","timestamp":"2026-11-19T09:00:00.000Z","cwd":"C:\\work\\demo"}` + "\n" +
		`{"type":"message","id":"m1","timestamp":` + itoa64(ts) + `,"message":{"role":"assistant","provider":"nexav","model":"deepseek-v4.1-flash","usage":{"input":1000,"output":200,"cacheRead":300,"cost":{"total":0.02}},"stopReason":"stop","timestamp":` + itoa64(ts) + `}}` + "\n"
	if err := os.WriteFile(filepath.Join(sessionsDir, "2026-11-19T09-00-00-000Z_"+uuid+".jsonl"), []byte(jsonl), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := llmstat.Open(filepath.Join(dir, "llm-usage.db"), filepath.Join(dir, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.Ingest(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertAgyQuotaSnapshot(context.Background(), ts, []llmstat.AgyQuotaGroup{
		{
			Key:               "gemini",
			Label:             "GEMINI MODELS",
			Models:            "Gemini 4 Neon",
			WeeklyRemaining:   96.2,
			WeeklyResetText:   "Refreshes in 140h 10m",
			FiveHourRemaining: 98.1,
			FiveHourResetText: "Refreshes in 3h 50m",
		},
	}); err != nil {
		t.Fatal(err)
	}

	app := &AppContext{Dirs: registry, LLMUsage: store}
	t.Cleanup(func() { app.ReleaseRootResources(root.ID) })

	mgr, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := mgr.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Agent: "omp", Name: "HTTP Usage Session"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.UpsertAgentBinding(context.Background(), session.AgentBinding{
		SessionKey:     sess.Key,
		Agent:          "omp",
		AgentSessionID: uuid,
	}); err != nil {
		t.Fatal(err)
	}

	router := (&HTTPHandler{AppContext: app}).Routes()

	// 1. /api/llm-usage/sessions
	req := httptest.NewRequest(http.MethodGet, "/api/llm-usage/sessions", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sessions status %d: %s", rec.Code, rec.Body.String())
	}
	var sessResp llmstat.SessionListResult
	if err := json.Unmarshal(rec.Body.Bytes(), &sessResp); err != nil {
		t.Fatal(err)
	}
	if sessResp.Total != 1 || sessResp.Sessions[0].SessionKey != sess.Key || sessResp.Sessions[0].SessionName != "HTTP Usage Session" {
		t.Fatalf("unexpected sessions resp: %+v", sessResp)
	}

	// 2. /api/llm-usage/requests?session_key=...&root_id=...
	req = httptest.NewRequest(http.MethodGet, "/api/llm-usage/requests?session_key="+sess.Key+"&root_id="+root.ID, nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("requests status %d: %s", rec.Code, rec.Body.String())
	}
	var reqResp struct {
		Requests []llmstat.Request `json:"requests"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &reqResp); err != nil {
		t.Fatal(err)
	}
	if len(reqResp.Requests) != 1 || reqResp.Requests[0].SessionName != "HTTP Usage Session" || reqResp.Requests[0].RootID != root.ID {
		t.Fatalf("unexpected enriched requests: %+v", reqResp.Requests)
	}

	// 3. /api/llm-usage/agy-quota
	req = httptest.NewRequest(http.MethodGet, "/api/llm-usage/agy-quota", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("agy-quota status %d: %s", rec.Code, rec.Body.String())
	}
	var quotaResp llmstat.AgyQuotaResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &quotaResp); err != nil {
		t.Fatal(err)
	}
	if quotaResp.MonthlyPriceUSD != 199 || len(quotaResp.Latest) != 1 || quotaResp.Latest[0].WeeklyRemaining != 96.2 {
		t.Fatalf("unexpected agy-quota resp: %+v", quotaResp)
	}

	// 4. /api/llm-usage/agy-quota/refresh returns 503 when no script is configured
	req = httptest.NewRequest(http.MethodPost, "/api/llm-usage/agy-quota/refresh", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("agy-quota refresh status = %d, want 503", rec.Code)
	}
}

func itoa64(v int64) string {
	return json.Number(string(append([]byte{}, func() []byte {
		b, _ := json.Marshal(v)
		return b
	}()...))).String()
}
