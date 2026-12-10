package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"

	acpsdk "github.com/coder/acp-go-sdk"
)

type fakeHTTPSmokeACPAgent struct {
	mode       string
	version    string
	sessionSeq atomic.Int64
}

func (f *fakeHTTPSmokeACPAgent) Authenticate(context.Context, acpsdk.AuthenticateRequest) (acpsdk.AuthenticateResponse, error) {
	return acpsdk.AuthenticateResponse{}, nil
}

func (f *fakeHTTPSmokeACPAgent) Initialize(context.Context, acpsdk.InitializeRequest) (acpsdk.InitializeResponse, error) {
	return acpsdk.InitializeResponse{
		ProtocolVersion: acpsdk.ProtocolVersionNumber,
		AgentInfo: &acpsdk.Implementation{
			Name:    "http-fake-acp",
			Version: f.version,
		},
		AgentCapabilities: acpsdk.AgentCapabilities{
			LoadSession: true,
			SessionCapabilities: acpsdk.SessionCapabilities{
				Close: &acpsdk.SessionCloseCapabilities{},
			},
		},
	}, nil
}

func (f *fakeHTTPSmokeACPAgent) Logout(context.Context, acpsdk.LogoutRequest) (acpsdk.LogoutResponse, error) {
	return acpsdk.LogoutResponse{}, nil
}

func (f *fakeHTTPSmokeACPAgent) Cancel(context.Context, acpsdk.CancelNotification) error {
	return nil
}

func (f *fakeHTTPSmokeACPAgent) CloseSession(context.Context, acpsdk.CloseSessionRequest) (acpsdk.CloseSessionResponse, error) {
	return acpsdk.CloseSessionResponse{}, nil
}

func (f *fakeHTTPSmokeACPAgent) ListSessions(context.Context, acpsdk.ListSessionsRequest) (acpsdk.ListSessionsResponse, error) {
	return acpsdk.ListSessionsResponse{}, nil
}

func (f *fakeHTTPSmokeACPAgent) NewSession(context.Context, acpsdk.NewSessionRequest) (acpsdk.NewSessionResponse, error) {
	seq := f.sessionSeq.Add(1)
	modelCategory := acpsdk.SessionConfigOptionCategoryModel
	modelOpts := acpsdk.SessionConfigSelectOptionsUngrouped{
		{Value: "smoke-model-a", Name: "Smoke Model A"},
		{Value: "smoke-model-b", Name: "Smoke Model B"},
	}
	return acpsdk.NewSessionResponse{
		SessionId: acpsdk.SessionId(fmt.Sprintf("http-fake-%d", seq)),
		ConfigOptions: []acpsdk.SessionConfigOption{
			{
				Select: &acpsdk.SessionConfigOptionSelect{
					Id:           "model",
					Name:         "Model",
					Category:     &modelCategory,
					CurrentValue: "smoke-model-a",
					Options:      acpsdk.SessionConfigSelectOptions{Ungrouped: &modelOpts},
				},
			},
		},
	}, nil
}

func (f *fakeHTTPSmokeACPAgent) Prompt(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
	return acpsdk.PromptResponse{}, errors.New("prompt must not be called")
}

func (f *fakeHTTPSmokeACPAgent) ResumeSession(context.Context, acpsdk.ResumeSessionRequest) (acpsdk.ResumeSessionResponse, error) {
	return acpsdk.ResumeSessionResponse{}, nil
}

func (f *fakeHTTPSmokeACPAgent) SetSessionConfigOption(context.Context, acpsdk.SetSessionConfigOptionRequest) (acpsdk.SetSessionConfigOptionResponse, error) {
	return acpsdk.SetSessionConfigOptionResponse{}, nil
}

func (f *fakeHTTPSmokeACPAgent) SetSessionMode(context.Context, acpsdk.SetSessionModeRequest) (acpsdk.SetSessionModeResponse, error) {
	return acpsdk.SetSessionModeResponse{}, nil
}

func TestHelperHTTPACPSmokeServer(t *testing.T) {
	mode := os.Getenv("MINDFS_HTTP_TEST_ACP_SMOKE_MODE")
	if mode == "" {
		return
	}
	if mode == "fail_exit" {
		_, _ = os.Stderr.WriteString(`{"message":"acp crashed during startup"}` + "\n")
		os.Exit(1)
	}
	version := os.Getenv("MINDFS_HTTP_TEST_ACP_SMOKE_VERSION")
	if version == "" {
		version = "3.1.0"
	}
	conn := acpsdk.NewAgentSideConnection(&fakeHTTPSmokeACPAgent{mode: mode, version: version}, os.Stdout, os.Stdin)
	<-conn.Done()
	os.Exit(0)
}

func httpFakeACPDef(t *testing.T, name, mode, version string) agent.Definition {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return agent.Definition{
		Name:     name,
		Protocol: agent.ProtocolACP,
		Command:  exe,
		Args:     []string{"-test.run=^TestHelperHTTPACPSmokeServer$"},
		Env: map[string]string{
			"MINDFS_HTTP_TEST_ACP_SMOKE_MODE":    mode,
			"MINDFS_HTTP_TEST_ACP_SMOKE_VERSION": version,
		},
	}
}

func TestHTTPAgentSmoke(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())

	ompDef := httpFakeACPDef(t, "omp", "ok", "3.1.0")
	brokenDef := httpFakeACPDef(t, "broken-acp", "fail_exit", "")
	cfg := agent.Config{
		Agents: []agent.Definition{
			ompDef,
			brokenDef,
			{Name: "codex", Protocol: agent.ProtocolCodexSDK, Command: ompDef.Command},
		},
	}
	workRoot := t.TempDir()
	pool := agent.NewPool(cfg)
	t.Cleanup(pool.CloseAll)
	prober := agent.NewProber(&cfg, pool, time.Minute)
	appCtx := &AppContext{
		Agents: pool,
		Prober: prober,
	}
	router := (&HTTPHandler{AppContext: appCtx}).Routes()

	postSmoke := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/agents/smoke", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "127.0.0.1:50000"
		resp := httptest.NewRecorder()
		router.ServeHTTP(resp, req)
		return resp
	}

	t.Run("single_agent_recycles_idle_and_refreshes_models", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := pool.GetOrCreate(ctx, agenttypes.OpenSessionInput{
			SessionKey: "http-idle-1",
			AgentName:  "omp",
			RootPath:   workRoot,
			DisableMCP: true,
		}); err != nil {
			t.Fatalf("seed idle session: %v", err)
		}

		resp := postSmoke(`{"agent":"omp"}`)
		if resp.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", resp.Code, resp.Body.String())
		}
		var raw map[string]any
		if err := json.Unmarshal(resp.Body.Bytes(), &raw); err != nil {
			t.Fatalf("unmarshal raw: %v", err)
		}
		for _, field := range []string{"ok", "agent", "version", "latency_ms", "model_count", "recycled_idle_count", "active_kept_count", "error"} {
			if _, exists := raw[field]; !exists {
				t.Fatalf("response missing required field %q: %s", field, resp.Body.String())
			}
		}
		var result agent.ACPSmokeResult
		if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
			t.Fatalf("unmarshal result: %v", err)
		}
		if !result.OK || result.Agent != "omp" || result.Version != "3.1.0" || result.ModelCount != 2 || result.RecycledIdleCount != 1 || result.ActiveKeptCount != 0 || result.Error != "" {
			t.Fatalf("unexpected smoke result: %+v", result)
		}
		if _, ok := pool.Get("http-idle-1"); ok {
			t.Fatal("idle session should have been recycled")
		}

		listReq := httptest.NewRequest(http.MethodGet, "/api/agents", nil)
		listReq.RemoteAddr = "127.0.0.1:50000"
		listResp := httptest.NewRecorder()
		router.ServeHTTP(listResp, listReq)
		if listResp.Code != http.StatusOK {
			t.Fatalf("GET /api/agents status = %d", listResp.Code)
		}
		var listPayload struct {
			Agents []agent.Status `json:"agents"`
		}
		if err := json.Unmarshal(listResp.Body.Bytes(), &listPayload); err != nil {
			t.Fatalf("unmarshal /api/agents: %v", err)
		}
		foundOMP := false
		for _, item := range listPayload.Agents {
			if item.Name != "omp" {
				continue
			}
			foundOMP = true
			if !item.Available || item.Version != "3.1.0" || len(item.Models) != 2 {
				t.Fatalf("refreshed omp status = %+v", item)
			}
		}
		if !foundOMP {
			t.Fatalf("omp missing from /api/agents: %+v", listPayload.Agents)
		}
	})

	t.Run("does_not_kill_active_session", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := pool.GetOrCreate(ctx, agenttypes.OpenSessionInput{
			SessionKey: "http-active",
			AgentName:  "omp",
			RootPath:   workRoot,
			DisableMCP: true,
		}); err != nil {
			t.Fatalf("seed active session: %v", err)
		}
		if _, err := pool.GetOrCreate(ctx, agenttypes.OpenSessionInput{
			SessionKey: "http-idle-2",
			AgentName:  "omp",
			RootPath:   workRoot,
			DisableMCP: true,
		}); err != nil {
			t.Fatalf("seed idle session: %v", err)
		}
		finishActive := pool.BeginSessionUse("http-active")
		defer func() {
			finishActive()
			_, _ = pool.DrainIdleACP("omp")
		}()

		resp := postSmoke(`{"agent":"omp"}`)
		if resp.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", resp.Code, resp.Body.String())
		}
		var result agent.ACPSmokeResult
		if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
			t.Fatalf("unmarshal result: %v", err)
		}
		if !result.OK || result.ActiveKeptCount != 1 || result.RecycledIdleCount != 1 {
			t.Fatalf("unexpected active-protected smoke result: %+v", result)
		}
		if _, ok := pool.Get("http-active"); !ok {
			t.Fatal("active session must not be killed during smoke")
		}
		if _, ok := pool.Get("http-idle-2"); ok {
			t.Fatal("idle session should have been recycled")
		}
	})

	t.Run("reports_stage_error_on_failure", func(t *testing.T) {
		resp := postSmoke(`{"agent":"broken-acp"}`)
		if resp.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", resp.Code, resp.Body.String())
		}
		var result agent.ACPSmokeResult
		if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
			t.Fatalf("unmarshal result: %v", err)
		}
		if result.OK || result.Agent != "broken-acp" || !strings.Contains(result.Error, "initialize:") {
			t.Fatalf("expected initialize failure result, got %+v", result)
		}
	})

	t.Run("all_agents_empty_body_runs_acp_only", func(t *testing.T) {
		resp := postSmoke(``)
		if resp.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", resp.Code, resp.Body.String())
		}
		var summary agent.ACPSmokeResult
		if err := json.Unmarshal(resp.Body.Bytes(), &summary); err != nil {
			t.Fatalf("unmarshal summary: %v", err)
		}
		if summary.Agent != "all" || len(summary.Results) != 2 {
			t.Fatalf("unexpected all-agents summary: %+v", summary)
		}
		if summary.OK {
			t.Fatalf("summary should be ok=false because broken-acp failed: %+v", summary)
		}
		for _, item := range summary.Results {
			if item.Agent == "codex" {
				t.Fatalf("non-ACP codex must not be included in all-agent smoke: %+v", summary.Results)
			}
		}
	})

	t.Run("rejects_invalid_and_non_acp", func(t *testing.T) {
		if resp := postSmoke(`{"agent":"unknown"}`); resp.Code != http.StatusBadRequest {
			t.Fatalf("unknown agent status = %d, want 400", resp.Code)
		}
		if resp := postSmoke(`{"agent":"codex"}`); resp.Code != http.StatusBadRequest {
			t.Fatalf("non-ACP codex status = %d, want 400", resp.Code)
		}
		if resp := postSmoke(`{not-json`); resp.Code != http.StatusBadRequest {
			t.Fatalf("invalid json status = %d, want 400", resp.Code)
		}
	})
}
