package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
)

func capabilityTestConfig(t *testing.T) (*Config, Definition) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve executable: %v", err)
	}
	def := Definition{Name: "omp", Command: exe}
	return &Config{Agents: []Definition{def}}, def
}

func newCapabilityTestProber(t *testing.T, cfg *Config, cache *probeCapabilityCache) *Prober {
	t.Helper()
	return newProber(cfg, nil, time.Minute, &probeSessionStore{
		path: filepath.Join(t.TempDir(), "probe-sessions.json"),
		data: map[string]ProbeSessionBinding{},
	}, cache)
}

func mustLoadCapabilityCache(t *testing.T, path string) *probeCapabilityCache {
	t.Helper()
	cache := newProbeCapabilityCache(path)
	if err := cache.load(); err != nil {
		t.Fatalf("load capability cache: %v", err)
	}
	return cache
}

func TestProberSeedsCachedCapabilitiesWithoutProbe(t *testing.T) {
	cfg, def := capabilityTestConfig(t)
	cachePath := filepath.Join(t.TempDir(), "agent-capabilities.json")
	cache := newProbeCapabilityCache(cachePath)
	cached := cachedAgentCapabilities{
		Command:             def.Command,
		CurrentModelID:      "m2",
		DefaultModelID:      "m1",
		SupportsFastService: true,
		Models:              []agenttypes.ModelInfo{{ID: "m1", Name: "One"}, {ID: "m2", Name: "Two"}},
		Efforts:             []string{"high"},
	}
	if err := cache.Put("omp", cached); err != nil {
		t.Fatalf("seed cache: %v", err)
	}

	prober := newCapabilityTestProber(t, cfg, mustLoadCapabilityCache(t, cachePath))
	status, ok := prober.GetStatus("omp")
	if !ok {
		t.Fatal("seeded status missing")
	}
	if !status.Installed {
		t.Fatal("seeded status should stay installed")
	}
	if status.Available {
		t.Fatal("availability must not be restored from the capability cache")
	}
	if len(status.Models) != 2 || status.Models[0].ID != "m1" || status.Models[1].ID != "m2" {
		t.Fatalf("models = %+v, want cached catalog", status.Models)
	}
	if status.CurrentModelID != "m2" || status.DefaultModelID != "m1" {
		t.Fatalf("model ids = %q/%q, want m2/m1", status.CurrentModelID, status.DefaultModelID)
	}
	if len(status.Efforts) != 1 || status.Efforts[0] != "high" {
		t.Fatalf("efforts = %v, want [high]", status.Efforts)
	}
	if !status.SupportsFastService {
		t.Fatal("fast service support should be restored")
	}
}

func TestProberIgnoresCachedCapabilitiesForDifferentCommand(t *testing.T) {
	cfg, def := capabilityTestConfig(t)
	cachePath := filepath.Join(t.TempDir(), "agent-capabilities.json")
	cache := newProbeCapabilityCache(cachePath)
	if err := cache.Put("omp", cachedAgentCapabilities{
		Command: def.Command + "-previous",
		Models:  []agenttypes.ModelInfo{{ID: "stale"}},
	}); err != nil {
		t.Fatalf("seed cache: %v", err)
	}

	prober := newCapabilityTestProber(t, cfg, mustLoadCapabilityCache(t, cachePath))
	status, ok := prober.GetStatus("omp")
	if !ok {
		t.Fatal("seeded status missing")
	}
	if len(status.Models) != 0 {
		t.Fatalf("models = %+v, want none for a different command", status.Models)
	}
}

func TestProberPersistsProbedCapabilities(t *testing.T) {
	cfg, def := capabilityTestConfig(t)
	cachePath := filepath.Join(t.TempDir(), "agent-capabilities.json")
	prober := newCapabilityTestProber(t, cfg, newProbeCapabilityCache(cachePath))

	prober.setStatus(Status{
		Name:           "omp",
		Installed:      true,
		Available:      true,
		CurrentModelID: "m1",
		Models:         []agenttypes.ModelInfo{{ID: "m1", Name: "One"}},
		Modes:          []agenttypes.ModeInfo{{ID: "default"}},
	})

	reloaded := newProbeCapabilityCache(cachePath)
	if err := reloaded.load(); err != nil {
		t.Fatalf("reload cache: %v", err)
	}
	cached, ok := reloaded.Get("omp")
	if !ok {
		t.Fatal("probed capabilities were not persisted")
	}
	if cached.Command != def.Command {
		t.Fatalf("cached command = %q, want %q", cached.Command, def.Command)
	}
	if len(cached.Models) != 1 || cached.Models[0].ID != "m1" {
		t.Fatalf("cached models = %+v, want m1", cached.Models)
	}
	if len(cached.Modes) != 1 || cached.Modes[0].ID != "default" {
		t.Fatalf("cached modes = %+v, want default", cached.Modes)
	}
	if cached.SavedAt.IsZero() {
		t.Fatal("cached entry should record its save time")
	}
}

func TestProbeCapabilityCacheIgnoresEmptyCatalogs(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "agent-capabilities.json")
	cache := newProbeCapabilityCache(cachePath)
	if err := cache.Put("omp", cachedAgentCapabilities{Command: "omp"}); err != nil {
		t.Fatalf("put empty catalog: %v", err)
	}
	reloaded := newProbeCapabilityCache(cachePath)
	if err := reloaded.load(); err != nil {
		t.Fatalf("reload cache: %v", err)
	}
	if _, ok := reloaded.Get("omp"); ok {
		t.Fatal("an empty catalog must not be persisted")
	}
}
