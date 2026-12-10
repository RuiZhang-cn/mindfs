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

	"mindfs/server/internal/agent/acp"
	agenttypes "mindfs/server/internal/agent/types"
	configpkg "mindfs/server/internal/config"

	acpsdk "github.com/coder/acp-go-sdk"
)

const probeCapabilityCacheFile = "agent-capabilities.json"

// cachedAgentCapabilities is the last successfully probed catalog for one
// agent. Availability is deliberately not cached: it is re-probed, while the
// catalog keeps the agent menu usable before the first probe of a server run.
type cachedAgentCapabilities struct {
	Command             string                   `json:"command,omitempty"`
	Version             string                   `json:"version,omitempty"`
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

func (c *probeCapabilityCache) Delete(agentName string) error {
	if c == nil {
		return nil
	}
	key := strings.TrimSpace(agentName)
	if key == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.data[key]; !ok {
		return nil
	}
	delete(c.data, key)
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
	if status.Version == "" {
		status.Version = cached.Version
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
		Version:             status.Version,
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

// ACPSmokeCapabilities holds capabilities and version collected from an
// isolated ACP handshake without sending any LLM prompt.
type ACPSmokeCapabilities struct {
	Version        string
	CurrentModelID string
	DefaultModelID string
	Models         []agenttypes.ModelInfo
	CurrentModeID  string
	Modes          []agenttypes.ModeInfo
	DefaultEffort  string
	Efforts        []string
	Commands       []agenttypes.CommandInfo
}

// InvalidateCapabilities clears persisted and in-memory capability/model probe
// caches for a single agent so the next probe or smoke check refreshes them.
func (p *Prober) InvalidateCapabilities(agentName string) error {
	if p == nil {
		return nil
	}
	key := strings.TrimSpace(agentName)
	if key == "" {
		return nil
	}
	var errs []error
	if err := p.capabilities.Delete(key); err != nil {
		errs = append(errs, err)
	}
	if err := clearProbeSessionBinding(p.probeSessions, key); err != nil {
		errs = append(errs, err)
	}
	p.mu.Lock()
	if st, ok := p.statuses[key]; ok {
		st.Version = ""
		st.CurrentModelID = ""
		st.CurrentModeID = ""
		st.DefaultModelID = ""
		st.DefaultEffort = ""
		st.Models = nil
		st.Modes = nil
		st.Efforts = nil
		st.Commands = nil
		st.ModelsError = ""
		st.ModesError = ""
		st.CommandsError = ""
		p.statuses[key] = st
	}
	p.mu.Unlock()
	return errors.Join(errs...)
}

// ApplyACPSmokeCapabilities records fresh capabilities obtained from an
// isolated ACP smoke check, persists them to the capability cache, and
// notifies status listeners.
func (p *Prober) ApplyACPSmokeCapabilities(agentName string, caps ACPSmokeCapabilities) Status {
	now := time.Now().UTC()
	key := strings.TrimSpace(agentName)
	if p == nil || key == "" {
		return unavailableStatus(key, false, "agent required", now)
	}
	def, ok := p.configuredDefinition(key)
	status := Status{
		Name:           key,
		Installed:      true,
		Available:      true,
		Version:        strings.TrimSpace(caps.Version),
		LastProbe:      now,
		CurrentModelID: strings.TrimSpace(caps.CurrentModelID),
		CurrentModeID:  strings.TrimSpace(caps.CurrentModeID),
		DefaultModelID: strings.TrimSpace(caps.DefaultModelID),
		DefaultEffort:  strings.TrimSpace(caps.DefaultEffort),
		Models:         append([]agenttypes.ModelInfo(nil), caps.Models...),
		Modes:          append([]agenttypes.ModeInfo(nil), caps.Modes...),
		Efforts:        append([]string(nil), caps.Efforts...),
		Commands:       append([]agenttypes.CommandInfo(nil), caps.Commands...),
	}
	if ok {
		status.Protocol = agentDefinitionProtocol(key, def)
		status.Brief = strings.TrimSpace(def.Brief)
		status.InstallCommands = append([]string(nil), def.InstallCommands...)
		status.UpdateCommands = append([]string(nil), def.UpdateCommands...)
	} else {
		status.Protocol = DefaultProtocol(key)
	}
	if len(status.Efforts) == 0 && len(status.Models) > 0 {
		status.Efforts = inferAgentEfforts(status.Models)
	}
	if status.DefaultModelID == "" && status.CurrentModelID != "" {
		status.DefaultModelID = status.CurrentModelID
	}
	p.setStatus(status)
	updated, exists := p.GetStatus(key)
	if exists {
		return updated
	}
	return status
}

// ReportACPSmokeFailure records an isolated ACP smoke failure while keeping
// the installed flag accurate and notifying listeners.
func (p *Prober) ReportACPSmokeFailure(agentName string, installed bool, errMsg string) Status {
	now := time.Now().UTC()
	key := strings.TrimSpace(agentName)
	msg := strings.TrimSpace(errMsg)
	if msg == "" {
		msg = "smoke probe failed"
	}
	if p == nil || key == "" {
		return unavailableStatus(key, installed, msg, now)
	}
	status := unavailableStatus(key, installed, msg, now)
	if def, ok := p.configuredDefinition(key); ok {
		status.Protocol = agentDefinitionProtocol(key, def)
		status.Brief = strings.TrimSpace(def.Brief)
		status.InstallCommands = append([]string(nil), def.InstallCommands...)
		status.UpdateCommands = append([]string(nil), def.UpdateCommands...)
	} else {
		status.Protocol = DefaultProtocol(key)
	}
	p.setStatus(status)
	updated, exists := p.GetStatus(key)
	if exists {
		return updated
	}
	return status
}

func extractACPSmokeCapabilities(proc *acp.Process, sessionKey string) ACPSmokeCapabilities {
	caps := ACPSmokeCapabilities{
		Version: proc.AgentVersion(),
	}
	if proc == nil || strings.TrimSpace(sessionKey) == "" {
		return caps
	}
	options := proc.SessionConfigOptions(sessionKey)
	if modelOpt, ok := findACPSelectOption(options, acpsdk.SessionConfigOptionCategoryModel); ok {
		thoughtOpt, hasThought := findACPSelectOption(options, acpsdk.SessionConfigOptionCategoryThoughtLevel)
		var thoughtValues []string
		if hasThought {
			for _, v := range flattenACPSelectOptions(thoughtOpt.Options) {
				if val := strings.TrimSpace(string(v.Value)); val != "" {
					thoughtValues = append(thoughtValues, val)
				}
			}
			caps.DefaultEffort = strings.TrimSpace(string(thoughtOpt.CurrentValue))
			caps.Efforts = thoughtValues
		}
		caps.CurrentModelID = strings.TrimSpace(string(modelOpt.CurrentValue))
		caps.DefaultModelID = caps.CurrentModelID
		for _, v := range flattenACPSelectOptions(modelOpt.Options) {
			id := strings.TrimSpace(string(v.Value))
			if id == "" {
				continue
			}
			name := strings.TrimSpace(v.Name)
			if name == "" {
				name = id
			}
			desc := ""
			if v.Description != nil {
				desc = strings.TrimSpace(*v.Description)
			}
			caps.Models = append(caps.Models, agenttypes.ModelInfo{
				ID:            id,
				Name:          name,
				Description:   desc,
				SupportEffort: hasThought,
				Efforts:       append([]string(nil), thoughtValues...),
			})
		}
	} else if modelState := proc.SessionModelState(sessionKey); modelState != nil {
		caps.CurrentModelID = strings.TrimSpace(string(modelState.CurrentModelId))
		caps.DefaultModelID = caps.CurrentModelID
		for _, m := range modelState.AvailableModels {
			id := strings.TrimSpace(string(m.ModelId))
			if id == "" {
				continue
			}
			name := strings.TrimSpace(m.Name)
			if name == "" {
				name = id
			}
			desc := ""
			if m.Description != nil {
				desc = strings.TrimSpace(*m.Description)
			}
			caps.Models = append(caps.Models, agenttypes.ModelInfo{
				ID:          id,
				Name:        name,
				Description: desc,
			})
		}
	}

	if modeOpt, ok := findACPSelectOption(options, acpsdk.SessionConfigOptionCategoryMode); ok {
		caps.CurrentModeID = strings.TrimSpace(string(modeOpt.CurrentValue))
		for _, v := range flattenACPSelectOptions(modeOpt.Options) {
			id := strings.TrimSpace(string(v.Value))
			if id == "" {
				continue
			}
			name := strings.TrimSpace(v.Name)
			if name == "" {
				name = id
			}
			desc := ""
			if v.Description != nil {
				desc = strings.TrimSpace(*v.Description)
			}
			caps.Modes = append(caps.Modes, agenttypes.ModeInfo{
				ID:          id,
				Name:        name,
				Description: desc,
			})
		}
	} else if modeState := proc.SessionModeState(sessionKey); modeState != nil {
		caps.CurrentModeID = strings.TrimSpace(string(modeState.CurrentModeId))
		for _, m := range modeState.AvailableModes {
			desc := ""
			if m.Description != nil {
				desc = strings.TrimSpace(*m.Description)
			}
			caps.Modes = append(caps.Modes, agenttypes.ModeInfo{
				ID:          string(m.Id),
				Name:        m.Name,
				Description: desc,
			})
		}
	}

	for _, cmd := range proc.SessionCommands(sessionKey) {
		hint := ""
		if cmd.Input != nil && cmd.Input.Unstructured != nil {
			hint = strings.TrimSpace(cmd.Input.Unstructured.Hint)
		}
		caps.Commands = append(caps.Commands, agenttypes.CommandInfo{
			Name:         cmd.Name,
			Description:  cmd.Description,
			ArgumentHint: hint,
		})
	}
	return caps
}

func findACPSelectOption(options []acpsdk.SessionConfigOption, category acpsdk.SessionConfigOptionCategory) (acpsdk.SessionConfigOptionSelect, bool) {
	for _, option := range options {
		if option.Select == nil || option.Select.Category == nil {
			continue
		}
		if *option.Select.Category == category {
			return *option.Select, true
		}
	}
	return acpsdk.SessionConfigOptionSelect{}, false
}

func flattenACPSelectOptions(options acpsdk.SessionConfigSelectOptions) []acpsdk.SessionConfigSelectOption {
	if options.Ungrouped != nil {
		return append([]acpsdk.SessionConfigSelectOption(nil), (*options.Ungrouped)...)
	}
	if options.Grouped == nil {
		return nil
	}
	out := make([]acpsdk.SessionConfigSelectOption, 0)
	for _, group := range *options.Grouped {
		out = append(out, group.Options...)
	}
	return out
}
