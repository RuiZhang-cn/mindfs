package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/e2ee"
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

func TestHTTPHandlerLLMUsageModelHealthAndCompactionApply(t *testing.T) {
	dir := t.TempDir()
	sessionsDir := filepath.Join(dir, "sessions", "--C--work-demo--")
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	uuid := "01a1e111-0000-7000-8000-000000000002"
	now := time.Now().UTC()
	ts1 := now.Add(-20 * time.Minute).UnixMilli()
	ts2 := now.Add(-10 * time.Minute).UnixMilli()
	ts3 := now.Add(-5 * time.Minute).UnixMilli()
	jsonl := `{"type":"session","version":3,"id":"` + uuid + `","timestamp":"2026-12-10T09:00:00.000Z","cwd":"C:\\work\\demo"}` + "\n" +
		`{"type":"message","id":"m1","timestamp":` + itoa64(ts1) + `,"message":{"role":"assistant","provider":"nexav","model":"deepseek-v4.1-flash","usage":{"input":1000,"output":200},"stopReason":"stop","timestamp":` + itoa64(ts1) + `}}` + "\n" +
		`{"type":"message","id":"m2","timestamp":` + itoa64(ts2) + `,"message":{"role":"assistant","provider":"nexav","model":"deepseek-v4.1-flash","usage":{"input":0,"output":0},"stopReason":"error","errorMessage":"502 bad gateway","timestamp":` + itoa64(ts2) + `}}` + "\n" +
		`{"type":"message","id":"m3","timestamp":` + itoa64(ts3) + `,"message":{"role":"assistant","provider":"nexav","model":"deepseek-v4.1-flash","usage":{"input":0,"output":0},"stopReason":"error","errorMessage":"request timed out","timestamp":` + itoa64(ts3) + `}}` + "\n"
	if err := os.WriteFile(filepath.Join(sessionsDir, "2026-12-10T09-00-00-000Z_"+uuid+".jsonl"), []byte(jsonl), 0o644); err != nil {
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
	if err := store.InsertClaudeQuotaSnapshot(context.Background(), llmstat.ClaudeQuotaCapture{
		CapturedAtMS: ts3,
		Plan:         "max",
		Tier:         "default_claude_max_20x",
		Windows: []llmstat.ClaudeQuotaWindow{
			{Key: "five_hour", Utilization: 91},
		},
	}); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(dir, "omp-agent", "config.yml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	origYAML := "# keep this header comment\ntheme: dark\ncompaction:\n  reserveTokens: 16384 # keep reserve\n  modelThresholds:\n    \"other/model\": f200000 # keep existing\n"
	if err := os.WriteFile(cfgPath, []byte(origYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	app := &AppContext{LLMUsage: store}
	router := (&HTTPHandler{AppContext: app, OMPConfigPath: cfgPath}).Routes()

	// 1. GET /api/llm-usage/model-health
	req := httptest.NewRequest(http.MethodGet, "/api/llm-usage/model-health", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("model-health status %d: %s", rec.Code, rec.Body.String())
	}
	var healthResp llmstat.ModelHealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &healthResp); err != nil {
		t.Fatal(err)
	}
	modelHealth, ok := healthResp.Models["nexav/deepseek-v4.1-flash"]
	if !ok || modelHealth.Status != llmstat.HealthStatusFailing || modelHealth.ConsecutiveFailures != 2 {
		t.Fatalf("unexpected model health: ok=%v %+v", ok, modelHealth)
	}
	cq, ok := healthResp.Quotas["cclaude"]
	if !ok || !cq.QuotaLow || cq.Status != llmstat.HealthStatusQuotaLow || cq.RemainingPct != 9 {
		t.Fatalf("unexpected cclaude quota: ok=%v %+v", ok, cq)
	}

	// 2. POST /api/llm-usage/compaction/apply rejects non-loopback and relayed requests with 403
	payload := `{"model":"nexav/deepseek-v4.1-flash","threshold":"f321000"}`
	for _, tc := range []struct {
		name       string
		remoteAddr string
		header     string
		value      string
	}{
		{"non_loopback", "192.168.1.20:44444", "", ""},
		{"relayed", "127.0.0.1:50000", "X-MindFS-Relayed", "1"},
		{"forwarded_for", "127.0.0.1:50000", "X-Forwarded-For", "10.0.0.2"},
		{"forwarded_host", "127.0.0.1:50000", "X-Forwarded-Host", "relay.example.com"},
		{"forwarded_proto", "127.0.0.1:50000", "X-Forwarded-Proto", "https"},
		{"forwarded_origin", "127.0.0.1:50000", "X-Forwarded-Origin", "https://relay.example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/llm-usage/compaction/apply", strings.NewReader(payload))
			r.RemoteAddr = tc.remoteAddr
			if tc.header != "" {
				r.Header.Set(tc.header, tc.value)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != http.StatusForbidden {
				t.Fatalf("%s status = %d, want 403 (body=%s)", tc.name, w.Code, w.Body.String())
			}
		})
	}

	// Verify config.yml is untouched after rejected requests
	afterReject, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterReject) != origYAML {
		t.Fatalf("config.yml modified by rejected request")
	}

	// 3. Invalid threshold returns 400
	badReq := httptest.NewRequest(http.MethodPost, "/api/llm-usage/compaction/apply", strings.NewReader(`{"model":"nexav/deepseek-v4.1-flash","threshold":"bogus"}`))
	badReq.RemoteAddr = "127.0.0.1:50000"
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid threshold status = %d, want 400", badRec.Code)
	}

	// 4. Direct loopback applies cleanly, backs up, preserves YAML comments, and leaks no host paths
	okReq := httptest.NewRequest(http.MethodPost, "/api/llm-usage/compaction/apply", bytes.NewBufferString(payload))
	okReq.RemoteAddr = "127.0.0.1:50000"
	okRec := httptest.NewRecorder()
	router.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("apply status = %d, body = %s, want 200", okRec.Code, okRec.Body.String())
	}
	bodyText := okRec.Body.String()
	if strings.Contains(bodyText, dir) || strings.Contains(bodyText, "config.yml") {
		t.Fatalf("response must not echo host paths: %s", bodyText)
	}
	var applyResp llmstat.CompactionApplyResult
	if err := json.Unmarshal(okRec.Body.Bytes(), &applyResp); err != nil {
		t.Fatal(err)
	}
	if !applyResp.OK || !applyResp.BackedUp || applyResp.Model != "nexav/deepseek-v4.1-flash" || applyResp.Threshold != "f321000" {
		t.Fatalf("unexpected apply resp: %+v", applyResp)
	}
	updatedYAML, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []string{"# keep this header comment", "# keep reserve", "# keep existing", "f321000"} {
		if !strings.Contains(string(updatedYAML), keep) {
			t.Fatalf("expected %q in updated YAML:\n%s", keep, string(updatedYAML))
		}
	}
	bakYAML, err := os.ReadFile(cfgPath + ".bak")
	if err != nil {
		t.Fatal(err)
	}
	if string(bakYAML) != origYAML {
		t.Fatalf("backup mismatch")
	}

	// 5. Enforces E2EE request proof when E2EE is enabled
	clientID := "web-test"
	key := []byte("0123456789abcdef0123456789abcdef")
	manager := e2ee.NewManager(e2ee.Config{
		Enabled:       true,
		NodeID:        "node",
		PairingSecret: "test-secret",
	})
	if _, err := manager.OpenSessionForClient(clientID, e2ee.DerivedKey{Transport: key}); err != nil {
		t.Fatalf("OpenSessionForClient: %v", err)
	}
	e2eeRouter := (&HTTPHandler{
		AppContext:    &AppContext{E2EE: manager, LLMUsage: store},
		OMPConfigPath: cfgPath,
	}).Routes()

	// Relayed request must still get 403 even before proof check
	relayedE2EE := httptest.NewRequest(http.MethodPost, "/api/llm-usage/compaction/apply", strings.NewReader(payload))
	relayedE2EE.RemoteAddr = "127.0.0.1:50000"
	relayedE2EE.Header.Set("X-MindFS-Relayed", "1")
	relayedE2EERec := httptest.NewRecorder()
	e2eeRouter.ServeHTTP(relayedE2EERec, relayedE2EE)
	if relayedE2EERec.Code != http.StatusForbidden {
		t.Fatalf("relayed under E2EE status = %d, want 403", relayedE2EERec.Code)
	}

	// Missing proof gets 401
	noProofReq := httptest.NewRequest(http.MethodPost, "/api/llm-usage/compaction/apply", strings.NewReader(payload))
	noProofReq.RemoteAddr = "127.0.0.1:50000"
	noProofRec := httptest.NewRecorder()
	e2eeRouter.ServeHTTP(noProofRec, noProofReq)
	if noProofRec.Code != http.StatusUnauthorized {
		t.Fatalf("missing proof status = %d, want 401", noProofRec.Code)
	}

	// Valid proof succeeds with 200
	ts := time.Now().UTC().Format(time.RFC3339)
	proof := e2ee.BuildRequestProof(key, http.MethodPost, "/api/llm-usage/compaction/apply", ts, clientID)
	proofReq := httptest.NewRequest(http.MethodPost, "/api/llm-usage/compaction/apply", strings.NewReader(`{"model":"nexav/deepseek-v4.1-flash","threshold":"f300000"}`))
	proofReq.RemoteAddr = "127.0.0.1:50000"
	proofReq.Header.Set(clientIDHeaderName, clientID)
	proofReq.Header.Set(e2eeTSHeaderName, ts)
	proofReq.Header.Set(e2eeProofHeaderName, proof)
	proofRec := httptest.NewRecorder()
	e2eeRouter.ServeHTTP(proofRec, proofReq)
	if proofRec.Code != http.StatusOK {
		t.Fatalf("valid proof status = %d, body = %s, want 200", proofRec.Code, proofRec.Body.String())
	}
}

func itoa64(v int64) string {
	return json.Number(string(append([]byte{}, func() []byte {
		b, _ := json.Marshal(v)
		return b
	}()...))).String()
}
