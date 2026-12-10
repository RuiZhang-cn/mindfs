package agent

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	configpkg "mindfs/server/internal/config"
)

const probeCapabilityCacheFile = "agent-capabilities.json"

// cachedAgentCapabilities is the last successfully probed catalog for one
// agent. Availability is deliberately not cached: it is re-probed, while the
// catalog keeps the agent menu usable before the first probe of a server run.
type cachedAgentCapabilities struct {
	Command             string                   `json:"command,omitempty"`
	CurrentModelID      string                   `json:"current_model_id,omitempty"`
	CurrentModeID       string                   `json:"current_mode_id,omitempty"`
	DefaultModelID      string                   `json:"default_model_id,omitempty"`
	DefaultEffort       string                   `json:"default_effort,omitempty"`
	DefaultFastService  string                   `json:"default_fast_service,omitempty"`
	SupportsFastService bool                     `json:"supports_fast_service,omitempty"`
	Models              []agenttypes.ModelInfo   `json:"models,omitempty"`
	Modes               []agenttypes.ModeInfo    `json:"modes,omitempty"`
	Efforts             []string                 `json:"efforts,omitempty"`
	Commands            []agenttypes.CommandInfo `json:"commands,omitempty"`
	SavedAt             time.Time                `json:"saved_at,omitempty"`
}

func (c cachedAgentCapabilities) empty() bool {
	return len(c.Models) == 0 && len(c.Modes) == 0 && len(c.Efforts) == 0 && len(c.Commands) == 0
}

// probeCapabilityCache persists the probed catalog per agent. Windows startup
// skips runtime probes to avoid agent CLI console windows, so without this seed
// the model list stays empty until the agent is probed by hand.
type probeCapabilityCache struct {
	mu   sync.Mutex
	path string
	data map[string]cachedAgentCapabilities
}

func newProbeCapabilityCache(path string) *probeCapabilityCache {
	return &probeCapabilityCache{path: path, data: make(map[string]cachedAgentCapabilities)}
}

func loadProbeCapabilityCache() *probeCapabilityCache {
	configDir, err := configpkg.MindFSConfigDir()
	if err != nil {
		log.Printf("[agent/probe] capability_cache.init_error err=%v", err)
		return nil
	}
	cache := newProbeCapabilityCache(filepath.Join(configDir, probeCapabilityCacheFile))
	if err := cache.load(); err != nil {
		log.Printf("[agent/probe] capability_cache.load_error err=%v", err)
	}
	return cache
}

func (c *probeCapabilityCache) Get(agentName string) (cachedAgentCapabilities, bool) {
	if c == nil {
		return cachedAgentCapabilities{}, false
	}
	key := strings.TrimSpace(agentName)
	if key == "" {
		return cachedAgentCapabilities{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cached, ok := c.data[key]
	return cached, ok
}

func (c *probeCapabilityCache) Put(agentName string, cached cachedAgentCapabilities) error {
	if c == nil {
		return nil
	}
	key := strings.TrimSpace(agentName)
	if key == "" {
		return errors.New("agent required")
	}
	if cached.empty() {
		return nil
	}
	cached.SavedAt = time.Now().UTC()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.data == nil {
		c.data = make(map[string]cachedAgentCapabilities)
	}
	c.data[key] = cached
	return c.saveLocked()
}

func (c *probeCapabilityCache) load() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	payload, err := os.ReadFile(c.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(strings.TrimSpace(string(payload))) == 0 {
		return nil
	}
	var data map[string]cachedAgentCapabilities
	if err := json.Unmarshal(payload, &data); err != nil {
		return err
	}
	if data != nil {
		c.data = data
	}
	return nil
}

func (c *probeCapabilityCache) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(c.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, append(payload, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, c.path); err != nil {
		_ = os.Remove(c.path)
		if retryErr := os.Rename(tmp, c.path); retryErr != nil {
			return err
		}
	}
	return nil
}

// applyCachedCapabilities seeds a freshly created status with the last known
// catalog. A cached entry only applies to the same agent command, so switching
// the configured binary does not resurrect models from the previous CLI.
func applyCachedCapabilities(status Status, cached cachedAgentCapabilities, def Definition) Status {
	if !status.Installed || cached.empty() {
		return status
	}
	if strings.TrimSpace(cached.Command) != strings.TrimSpace(def.Command) {
		return status
	}
	if status.CurrentModelID == "" {
		status.CurrentModelID = cached.CurrentModelID
	}
	if status.CurrentModeID == "" {
		status.CurrentModeID = cached.CurrentModeID
	}
	if status.DefaultModelID == "" {
		status.DefaultModelID = cached.DefaultModelID
	}
	if status.DefaultEffort == "" {
		status.DefaultEffort = cached.DefaultEffort
	}
	if status.DefaultFastService == "" {
		status.DefaultFastService = cached.DefaultFastService
	}
	status.SupportsFastService = status.SupportsFastService || cached.SupportsFastService
	if len(status.Models) == 0 {
		status.Models = append([]agenttypes.ModelInfo(nil), cached.Models...)
	}
	if len(status.Modes) == 0 {
		status.Modes = append([]agenttypes.ModeInfo(nil), cached.Modes...)
	}
	if len(status.Efforts) == 0 {
		status.Efforts = append([]string(nil), cached.Efforts...)
	}
	if len(status.Commands) == 0 {
		status.Commands = append([]agenttypes.CommandInfo(nil), cached.Commands...)
	}
	return status
}

// persistCapabilities records the catalog of every probed status so the next
// server run can offer models without spawning the agent CLI first.
func (p *Prober) persistCapabilities(status Status) {
	if p == nil || p.capabilities == nil || !status.Installed || strings.TrimSpace(status.Name) == "" {
		return
	}
	cached := cachedAgentCapabilities{
		CurrentModelID:      status.CurrentModelID,
		CurrentModeID:       status.CurrentModeID,
		DefaultModelID:      status.DefaultModelID,
		DefaultEffort:       status.DefaultEffort,
		DefaultFastService:  status.DefaultFastService,
		SupportsFastService: status.SupportsFastService,
		Models:              status.Models,
		Modes:               status.Modes,
		Efforts:             status.Efforts,
		Commands:            status.Commands,
	}
	if cached.empty() {
		return
	}
	if def, ok := p.configuredDefinition(status.Name); ok {
		cached.Command = def.Command
	}
	if err := p.capabilities.Put(status.Name, cached); err != nil {
		log.Printf("[agent/probe] capability_cache.save_error agent=%s err=%v", status.Name, err)
	}
}
