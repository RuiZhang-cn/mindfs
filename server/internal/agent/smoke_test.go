package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"

	acpsdk "github.com/coder/acp-go-sdk"
)

type fakeSmokeACPAgent struct {
	mode           string
	version        string
	promptSentinel string
	sessionSeq     atomic.Int64
}

func (f *fakeSmokeACPAgent) Authenticate(context.Context, acpsdk.AuthenticateRequest) (acpsdk.AuthenticateResponse, error) {
	return acpsdk.AuthenticateResponse{}, nil
}

func (f *fakeSmokeACPAgent) Initialize(_ context.Context, _ acpsdk.InitializeRequest) (acpsdk.InitializeResponse, error) {
	if f.mode == "hang" {
		select {}
	}
	return acpsdk.InitializeResponse{
		ProtocolVersion: acpsdk.ProtocolVersionNumber,
		AgentInfo: &acpsdk.Implementation{
			Name:    "fake-acp",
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

func (f *fakeSmokeACPAgent) Logout(context.Context, acpsdk.LogoutRequest) (acpsdk.LogoutResponse, error) {
	return acpsdk.LogoutResponse{}, nil
}

func (f *fakeSmokeACPAgent) Cancel(context.Context, acpsdk.CancelNotification) error {
	return nil
}

func (f *fakeSmokeACPAgent) CloseSession(context.Context, acpsdk.CloseSessionRequest) (acpsdk.CloseSessionResponse, error) {
	return acpsdk.CloseSessionResponse{}, nil
}

func (f *fakeSmokeACPAgent) ListSessions(context.Context, acpsdk.ListSessionsRequest) (acpsdk.ListSessionsResponse, error) {
	return acpsdk.ListSessionsResponse{}, nil
}

func (f *fakeSmokeACPAgent) NewSession(context.Context, acpsdk.NewSessionRequest) (acpsdk.NewSessionResponse, error) {
	if f.mode == "init_only" {
		return acpsdk.NewSessionResponse{}, acpsdk.NewMethodNotFound("session/new")
	}
	seq := f.sessionSeq.Add(1)
	modelCategory := acpsdk.SessionConfigOptionCategoryModel
	thoughtCategory := acpsdk.SessionConfigOptionCategoryThoughtLevel
	modeCategory := acpsdk.SessionConfigOptionCategoryMode
	modelOpts := acpsdk.SessionConfigSelectOptionsUngrouped{
		{Value: "m-fresh-1", Name: "Fresh One"},
		{Value: "m-fresh-2", Name: "Fresh Two"},
	}
	thoughtOpts := acpsdk.SessionConfigSelectOptionsUngrouped{
		{Value: "low", Name: "Low"},
		{Value: "high", Name: "High"},
	}
	modeOpts := acpsdk.SessionConfigSelectOptionsUngrouped{
		{Value: "default", Name: "Default"},
	}
	return acpsdk.NewSessionResponse{
		SessionId: acpsdk.SessionId(fmt.Sprintf("fake-session-%d", seq)),
		ConfigOptions: []acpsdk.SessionConfigOption{
			{
				Select: &acpsdk.SessionConfigOptionSelect{
					Id:           "model",
					Name:         "Model",
					Category:     &modelCategory,
					CurrentValue: "m-fresh-1",
					Options:      acpsdk.SessionConfigSelectOptions{Ungrouped: &modelOpts},
				},
			},
			{
				Select: &acpsdk.SessionConfigOptionSelect{
					Id:           "thought_level",
					Name:         "Thought Level",
					Category:     &thoughtCategory,
					CurrentValue: "high",
					Options:      acpsdk.SessionConfigSelectOptions{Ungrouped: &thoughtOpts},
				},
			},
			{
				Select: &acpsdk.SessionConfigOptionSelect{
					Id:           "mode",
					Name:         "Mode",
					Category:     &modeCategory,
					CurrentValue: "default",
					Options:      acpsdk.SessionConfigSelectOptions{Ungrouped: &modeOpts},
				},
			},
		},
	}, nil
}

func (f *fakeSmokeACPAgent) Prompt(context.Context, acpsdk.PromptRequest) (acpsdk.PromptResponse, error) {
	if f.promptSentinel != "" {
		_ = os.WriteFile(f.promptSentinel, []byte("prompt-called"), 0o600)
	}
	return acpsdk.PromptResponse{}, errors.New("prompt must not be called during smoke test")
}

func (f *fakeSmokeACPAgent) ResumeSession(context.Context, acpsdk.ResumeSessionRequest) (acpsdk.ResumeSessionResponse, error) {
	return acpsdk.ResumeSessionResponse{}, nil
}

func (f *fakeSmokeACPAgent) SetSessionConfigOption(context.Context, acpsdk.SetSessionConfigOptionRequest) (acpsdk.SetSessionConfigOptionResponse, error) {
	return acpsdk.SetSessionConfigOptionResponse{}, nil
}

func (f *fakeSmokeACPAgent) SetSessionMode(context.Context, acpsdk.SetSessionModeRequest) (acpsdk.SetSessionModeResponse, error) {
	return acpsdk.SetSessionModeResponse{}, nil
}

func TestHelperACPSmokeServer(t *testing.T) {
	mode := os.Getenv("MINDFS_TEST_ACP_SMOKE_MODE")
	if mode == "" {
		return
	}
	if mode == "fail_exit" {
		_, _ = os.Stderr.WriteString(`{"message":"broken binary config"}` + "\n")
		os.Exit(1)
	}
	version := os.Getenv("MINDFS_TEST_ACP_SMOKE_VERSION")
	if version == "" {
		version = "2.4.1"
	}
	helper := &fakeSmokeACPAgent{
		mode:           mode,
		version:        version,
		promptSentinel: os.Getenv("MINDFS_TEST_ACP_PROMPT_SENTINEL"),
	}
	conn := acpsdk.NewAgentSideConnection(helper, os.Stdout, os.Stdin)
	<-conn.Done()
	os.Exit(0)
}

func fakeACPDefinition(t *testing.T, name, mode, version, sentinel string) Definition {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	env := map[string]string{
		"MINDFS_TEST_ACP_SMOKE_MODE": mode,
	}
	if version != "" {
		env["MINDFS_TEST_ACP_SMOKE_VERSION"] = version
	}
	if sentinel != "" {
		env["MINDFS_TEST_ACP_PROMPT_SENTINEL"] = sentinel
	}
	return Definition{
		Name:     name,
		Protocol: ProtocolACP,
		Command:  exe,
		Args:     []string{"-test.run=^TestHelperACPSmokeServer$"},
		Env:      env,
	}
}

func TestDrainIdleACPPreservesActiveSessionAndLiveProcess(t *testing.T) {
	def := fakeACPDefinition(t, "omp", "ok", "2.4.1", "")
	cfg := Config{Agents: []Definition{def}}
	pool := NewPool(cfg)
	t.Cleanup(pool.CloseAll)

	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := pool.GetOrCreate(ctx, agenttypes.OpenSessionInput{
		SessionKey: "active-sess",
		AgentName:  "omp",
		RootPath:   root,
		DisableMCP: true,
	}); err != nil {
		t.Fatalf("open active session: %v", err)
	}
	if _, err := pool.GetOrCreate(ctx, agenttypes.OpenSessionInput{
		SessionKey: "idle-sess",
		AgentName:  "omp",
		RootPath:   root,
		DisableMCP: true,
	}); err != nil {
		t.Fatalf("open idle session: %v", err)
	}

	finishActive := pool.BeginSessionUse("active-sess")
	pidBefore := pool.acp.ProcessIDs()["omp"]
	if pidBefore <= 0 {
		t.Fatalf("expected live pooled ACP process, got pid=%d", pidBefore)
	}

	drain, err := pool.DrainIdleACP("omp")
	if err != nil {
		t.Fatalf("DrainIdleACP with active session: %v", err)
	}
	if drain.ActiveKeptCount != 1 || drain.RecycledIdleCount != 1 {
		t.Fatalf("drain = %+v, want active_kept=1 recycled_idle=1", drain)
	}
	if gotPID := pool.acp.ProcessIDs()["omp"]; gotPID != pidBefore {
		t.Fatalf("live ACP process was interrupted: pid=%d, want %d", gotPID, pidBefore)
	}
	if _, ok := pool.Get("active-sess"); !ok {
		t.Fatal("active session was unexpectedly removed")
	}
	if _, ok := pool.Get("idle-sess"); ok {
		t.Fatal("idle session should have been recycled")
	}

	finishActive()
	drain2, err := pool.DrainIdleACP("omp")
	if err != nil {
		t.Fatalf("DrainIdleACP after turn finished: %v", err)
	}
	if drain2.ActiveKeptCount != 0 || drain2.RecycledIdleCount != 1 {
		t.Fatalf("second drain = %+v, want active_kept=0 recycled_idle=1", drain2)
	}
	if gotPID := pool.acp.ProcessIDs()["omp"]; gotPID != 0 {
		t.Fatalf("idle pooled ACP process still running: pid=%d", gotPID)
	}
}

func TestDrainIdleACPRecyclesLingeringProcessWithZeroSessions(t *testing.T) {
	def := fakeACPDefinition(t, "omp", "ok", "2.4.1", "")
	pool := NewPool(Config{Agents: []Definition{def}})
	t.Cleanup(pool.CloseAll)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := pool.GetOrCreate(ctx, agenttypes.OpenSessionInput{
		SessionKey: "ephemeral-sess",
		AgentName:  "omp",
		RootPath:   t.TempDir(),
		DisableMCP: true,
	}); err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}
	pool.Close("ephemeral-sess")
	if pid := pool.acp.ProcessIDs()["omp"]; pid <= 0 {
		t.Fatalf("expected lingering pooled ACP process after session close, got pid=%d", pid)
	}

	drain, err := pool.DrainIdleACP("omp")
	if err != nil {
		t.Fatalf("DrainIdleACP: %v", err)
	}
	if drain.RecycledIdleCount != 1 || drain.ActiveKeptCount != 0 {
		t.Fatalf("drain = %+v, want recycled_idle=1 active_kept=0", drain)
	}
	if pid := pool.acp.ProcessIDs()["omp"]; pid != 0 {
		t.Fatalf("lingering ACP process was not recycled: pid=%d", pid)
	}
}

func TestSmokeACPRefreshesCapabilitiesAndZeroPrompt(t *testing.T) {
	sentinel := filepath.Join(t.TempDir(), "prompt-called.txt")
	def := fakeACPDefinition(t, "omp", "ok", "2.4.1", sentinel)
	cfg := Config{Agents: []Definition{def}}
	pool := NewPool(cfg)
	t.Cleanup(pool.CloseAll)

	cachePath := filepath.Join(t.TempDir(), "agent-capabilities.json")
	cache := newProbeCapabilityCache(cachePath)
	if err := cache.Put("omp", cachedAgentCapabilities{
		Command: def.Command,
		Version: "0.0.1-stale",
		Models:  []agenttypes.ModelInfo{{ID: "m-stale", Name: "Stale"}},
	}); err != nil {
		t.Fatalf("seed stale cache: %v", err)
	}
	prober := newCapabilityTestProber(t, &cfg, mustLoadCapabilityCache(t, cachePath))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := pool.GetOrCreate(ctx, agenttypes.OpenSessionInput{
		SessionKey: "idle-before-smoke",
		AgentName:  "omp",
		RootPath:   t.TempDir(),
		DisableMCP: true,
	}); err != nil {
		t.Fatalf("seed idle session: %v", err)
	}

	res, err := pool.SmokeACP(ctx, "omp", prober, DefaultACPSmokeTimeout)
	if err != nil {
		t.Fatalf("SmokeACP error: %v", err)
	}
	if !res.OK {
		t.Fatalf("SmokeACP failed: %+v", res)
	}
	if res.Agent != "omp" || res.Version != "2.4.1" || res.ModelCount != 2 {
		t.Fatalf("unexpected smoke result: %+v", res)
	}
	if res.RecycledIdleCount != 1 || res.ActiveKeptCount != 0 || res.Error != "" {
		t.Fatalf("unexpected drain/error fields: %+v", res)
	}
	if _, err := os.Stat(sentinel); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("smoke test must not send any prompt, sentinel stat err=%v", err)
	}
	if pid := pool.acp.ProcessIDs()["omp"]; pid != 0 {
		t.Fatalf("pooled process should remain drained after isolated smoke, got pid=%d", pid)
	}

	status, ok := prober.GetStatus("omp")
	if !ok || !status.Available || status.Version != "2.4.1" {
		t.Fatalf("unexpected prober status: ok=%t status=%+v", ok, status)
	}
	if len(status.Models) != 2 || status.Models[0].ID != "m-fresh-1" || status.Models[1].ID != "m-fresh-2" {
		t.Fatalf("prober models not refreshed: %+v", status.Models)
	}
	if len(status.Efforts) != 2 || status.DefaultEffort != "high" {
		t.Fatalf("prober efforts not refreshed: efforts=%v default=%q", status.Efforts, status.DefaultEffort)
	}

	reloaded := mustLoadCapabilityCache(t, cachePath)
	cached, ok := reloaded.Get("omp")
	if !ok || cached.Version != "2.4.1" || len(cached.Models) != 2 || cached.Models[0].ID != "m-fresh-1" {
		t.Fatalf("disk capability cache not refreshed: ok=%t cached=%+v", ok, cached)
	}
}

func TestSmokeACPInitOnlyServerSucceeds(t *testing.T) {
	def := fakeACPDefinition(t, "minimal-acp", "init_only", "1.0.0", "")
	cfg := Config{Agents: []Definition{def}}
	pool := NewPool(cfg)
	t.Cleanup(pool.CloseAll)

	res, err := pool.SmokeACP(context.Background(), "minimal-acp", nil, DefaultACPSmokeTimeout)
	if err != nil {
		t.Fatalf("SmokeACP error: %v", err)
	}
	if !res.OK || res.Version != "1.0.0" || res.ModelCount != 0 || res.Error != "" {
		t.Fatalf("unexpected init-only smoke result: %+v", res)
	}
}

func TestSmokeACPTimeoutAndFailureStages(t *testing.T) {
	hangDef := fakeACPDefinition(t, "hang-acp", "hang", "", "")
	failDef := fakeACPDefinition(t, "fail-acp", "fail_exit", "", "")
	cfg := Config{Agents: []Definition{hangDef, failDef}}
	pool := NewPool(cfg)
	t.Cleanup(pool.CloseAll)
	prober := newCapabilityTestProber(t, &cfg, newProbeCapabilityCache(filepath.Join(t.TempDir(), "caps.json")))

	start := time.Now()
	hangRes, err := pool.SmokeACP(context.Background(), "hang-acp", prober, 400*time.Millisecond)
	if err != nil {
		t.Fatalf("hang SmokeACP returned unexpected error: %v", err)
	}
	if hangRes.OK || hangRes.Stage != "initialize" || !strings.Contains(hangRes.Error, "initialize:") {
		t.Fatalf("unexpected hang result: %+v", hangRes)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout enforcement took too long: %v", elapsed)
	}

	failRes, err := pool.SmokeACP(context.Background(), "fail-acp", prober, 3*time.Second)
	if err != nil {
		t.Fatalf("fail SmokeACP returned unexpected error: %v", err)
	}
	if failRes.OK || failRes.Stage != "initialize" || !strings.Contains(failRes.Error, "initialize:") {
		t.Fatalf("unexpected fail result: %+v", failRes)
	}
	if st, ok := prober.GetStatus("fail-acp"); !ok || st.Available {
		t.Fatalf("expected fail-acp unavailable after failure: ok=%t st=%+v", ok, st)
	}
}

func TestSmokeAllACPSkipsNonACPAgents(t *testing.T) {
	acpDef := fakeACPDefinition(t, "omp", "ok", "2.4.1", "")
	cfg := Config{
		Agents: []Definition{
			acpDef,
			{Name: "codex", Protocol: ProtocolCodexSDK, Command: acpDef.Command},
			{Name: "claude", Protocol: ProtocolClaudeSDK, Command: acpDef.Command},
			{Name: "missing-acp", Protocol: ProtocolACP, Command: "mindfs-nonexistent-acp-bin-test"},
		},
	}
	pool := NewPool(cfg)
	t.Cleanup(pool.CloseAll)

	if _, err := pool.SmokeACP(context.Background(), "codex", nil, DefaultACPSmokeTimeout); !errors.Is(err, ErrAgentNotACP) {
		t.Fatalf("SmokeACP(codex) err = %v, want ErrAgentNotACP", err)
	}

	summary := pool.SmokeAllACP(context.Background(), nil, DefaultACPSmokeTimeout)
	if !summary.OK || summary.Agent != "all" || len(summary.Results) != 1 || summary.Results[0].Agent != "omp" {
		t.Fatalf("unexpected SmokeAllACP summary: %+v", summary)
	}
	if summary.ModelCount != 2 {
		t.Fatalf("summary model_count = %d, want 2", summary.ModelCount)
	}
}
