package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"mindfs/server/internal/agent/acp"
	"mindfs/server/internal/agent/claude"
	"mindfs/server/internal/agent/codex"
	agenttypes "mindfs/server/internal/agent/types"

	acpsdk "github.com/coder/acp-go-sdk"
)

// Pool routes agent session creation to protocol-specific runtimes.
type Pool struct {
	cfg             Config
	processCtx      context.Context
	cancel          context.CancelFunc
	mu              sync.Mutex
	sessions        map[string]*sessionEntry
	runtimeEnv      map[string]map[string]string
	globalEnv       map[string]string
	closed          bool
	acp             *acp.Runtime
	claude          *claude.Runtime
	codex           *codex.Runtime
	runtimeLocksMu  sync.Mutex
	runtimeLocks    map[runtimeGroup]*sync.Mutex
	memoryMu        sync.RWMutex
	memoryCollectMu sync.Mutex
	memorySnapshot  MemorySnapshot
}

type sessionEntry struct {
	agentName  string
	sessionKey string
	protocol   Protocol
	session    agenttypes.Session
	lastUsedAt time.Time
	activeUses int
	closing    bool
	closeDone  chan struct{}
}

// NewPool creates a new agent pool.
func NewPool(cfg Config) *Pool {
	processCtx, cancel := context.WithCancel(context.Background())
	p := &Pool{
		cfg:          cfg,
		processCtx:   processCtx,
		cancel:       cancel,
		sessions:     make(map[string]*sessionEntry),
		runtimeEnv:   make(map[string]map[string]string),
		globalEnv:    make(map[string]string),
		acp:          acp.NewRuntime(processCtx),
		claude:       claude.NewRuntime(),
		codex:        codex.NewRuntime(),
		runtimeLocks: make(map[runtimeGroup]*sync.Mutex),
	}
	return p
}

// SetGlobalRuntimeEnv registers baseline environment variables injected into
// every opened agent session unless overridden by the agent's own Env map.
func (p *Pool) SetGlobalRuntimeEnv(env map[string]string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.globalEnv = cloneEnv(env)
}

// SupportsDeveloperInstructions reports whether the configured transport can
// carry MindFS instructions outside the user-message history.
func (p *Pool) SupportsDeveloperInstructions(agentName string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	def, ok := p.cfg.GetAgent(strings.TrimSpace(agentName))
	if !ok {
		return false
	}
	protocol := def.Protocol
	if protocol == "" {
		protocol = DefaultProtocol(agentName)
	}
	return protocol == ProtocolCodexSDK || protocol == ProtocolClaudeSDK
}

// GetOrCreate returns an existing session handle or creates a new one.
func (p *Pool) GetOrCreate(ctx context.Context, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
	if in.SessionKey == "" {
		return nil, errors.New("session key required")
	}

	p.mu.Lock()
retryExisting:
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("agent pool closed")
	}
	if entry, ok := p.sessions[in.SessionKey]; ok {
		if entry.closing {
			done := entry.closeDone
			p.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-done:
			}
			p.mu.Lock()
			goto retryExisting
		}
		entry.lastUsedAt = time.Now()
		p.mu.Unlock()
		return entry.session, nil
	}
	def, ok := p.cfg.GetAgent(in.AgentName)
	if !ok {
		p.mu.Unlock()
		return nil, errors.New("agent not configured: " + in.AgentName)
	}
	protocol := def.Protocol
	if protocol == "" {
		protocol = DefaultProtocol(in.AgentName)
	}
	def.Env = p.mergeGlobalAndAgentEnvLocked(def.Env)
	p.mu.Unlock()
	unlockRuntime := p.lockRuntimeGroups([]runtimeGroup{{agentName: in.AgentName, protocol: protocol}})
	defer unlockRuntime()

	// A concurrent opener may have created the session while this goroutine
	// waited for the shared runtime lock.
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("agent pool closed")
	}
	if entry, ok := p.sessions[in.SessionKey]; ok && entry != nil && entry.session != nil {
		entry.lastUsedAt = time.Now()
		existing := entry.session
		p.mu.Unlock()
		return existing, nil
	}
	p.mu.Unlock()

	// openSession starts subprocesses and can be slow, so keep it outside the pool lock.
	sess, err := p.openSession(ctx, protocol, def, in)
	if err != nil {
		return nil, err
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = sess.Close()
		return nil, errors.New("agent pool closed")
	}
	// Another goroutine may have created the same session while the lock was released.
	if entry, ok := p.sessions[in.SessionKey]; ok {
		existing := entry.session
		entry.lastUsedAt = time.Now()
		p.mu.Unlock()
		if protocol == ProtocolClaudeSDK {
			_ = sess.Close()
		}
		return existing, nil
	}
	p.sessions[in.SessionKey] = &sessionEntry{
		agentName:  in.AgentName,
		sessionKey: in.SessionKey,
		protocol:   protocol,
		session:    sess,
		lastUsedAt: time.Now(),
	}
	p.mu.Unlock()
	return sess, nil
}

// BeginSessionUse prevents idle cleanup while a turn is using the session.
// The returned function must be called when that use finishes.
func (p *Pool) BeginSessionUse(sessionKey string) func() {
	p.mu.Lock()
	entry := p.sessions[sessionKey]
	if entry == nil || entry.closing {
		p.mu.Unlock()
		return func() {}
	}
	entry.activeUses++
	entry.lastUsedAt = time.Now()
	p.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			p.mu.Lock()
			if current := p.sessions[sessionKey]; current == entry {
				if current.activeUses > 0 {
					current.activeUses--
				}
				current.lastUsedAt = time.Now()
			}
			p.mu.Unlock()
		})
	}
}

// ReleaseIdleSessions closes inactive runtime sessions without changing the
// persisted MindFS session or its closed_at metadata.
type IdleReleaseResult struct {
	ReleasedSessions int `json:"released_sessions"`
	FailedSessions   int `json:"failed_sessions"`
}

func (p *Pool) ReleaseIdleSessions(idleFor time.Duration, now time.Time) int {
	return p.ReleaseIdleSessionsDetailed(idleFor, now).ReleasedSessions
}

func (p *Pool) ReleaseIdleSessionsDetailed(idleFor time.Duration, now time.Time) IdleReleaseResult {
	if idleFor <= 0 {
		return IdleReleaseResult{}
	}
	cutoff := now.Add(-idleFor)
	return p.releaseSessionsDetailed(now, "idle_for="+idleFor.String(), func(entry *sessionEntry) bool {
		return !entry.lastUsedAt.After(cutoff)
	})
}

// ReleaseInactiveSessionsDetailed immediately releases every session that is
// not currently in use. It is intended for an explicit user action; automatic
// cleanup should continue to use ReleaseIdleSessionsDetailed with a threshold.
func (p *Pool) ReleaseInactiveSessionsDetailed(now time.Time) IdleReleaseResult {
	return p.releaseSessionsDetailed(now, "manual", func(_ *sessionEntry) bool { return true })
}

func (p *Pool) releaseSessionsDetailed(now time.Time, reason string, eligible func(*sessionEntry) bool) IdleReleaseResult {
	result := IdleReleaseResult{}
	p.mu.Lock()
	groups := make(map[runtimeGroup]struct{})
	for _, entry := range p.sessions {
		if entry == nil || entry.closing || entry.activeUses > 0 || !eligible(entry) {
			continue
		}
		groups[runtimeGroup{agentName: entry.agentName, protocol: entry.protocol}] = struct{}{}
	}
	p.mu.Unlock()
	if len(groups) == 0 {
		return result
	}
	groupList := make([]runtimeGroup, 0, len(groups))
	for group := range groups {
		groupList = append(groupList, group)
	}
	unlockRuntimes := p.lockRuntimeGroups(groupList)
	defer unlockRuntimes()

	p.mu.Lock()
	entries := make([]*sessionEntry, 0)
	for _, entry := range p.sessions {
		group := runtimeGroup{}
		if entry != nil {
			group = runtimeGroup{agentName: entry.agentName, protocol: entry.protocol}
		}
		if _, selected := groups[group]; !selected || entry == nil || entry.closing || entry.activeUses > 0 || !eligible(entry) {
			continue
		}
		entry.closing = true
		entry.closeDone = make(chan struct{})
		entries = append(entries, entry)
	}
	p.mu.Unlock()

	for _, entry := range entries {
		err := entry.session.Close()
		p.mu.Lock()
		current := p.sessions[entry.sessionKey]
		if current == entry {
			if err == nil {
				delete(p.sessions, entry.sessionKey)
				result.ReleasedSessions++
			} else {
				entry.closing = false
				entry.lastUsedAt = now
				result.FailedSessions++
			}
		}
		close(entry.closeDone)
		p.mu.Unlock()
		if err != nil {
			log.Printf("[agent/pool] idle_release.error session=%s agent=%s protocol=%s err=%v", entry.sessionKey, entry.agentName, entry.protocol, err)
		} else {
			log.Printf("[agent/pool] idle_release.done session=%s agent=%s protocol=%s reason=%s", entry.sessionKey, entry.agentName, entry.protocol, reason)
		}
	}
	return result
}

type runtimeGroup struct {
	agentName string
	protocol  Protocol
}

func (p *Pool) lockRuntimeGroups(groups []runtimeGroup) func() {
	if len(groups) == 0 {
		return func() {}
	}
	unique := make(map[runtimeGroup]struct{}, len(groups))
	ordered := make([]runtimeGroup, 0, len(groups))
	for _, group := range groups {
		if _, ok := unique[group]; ok {
			continue
		}
		unique[group] = struct{}{}
		ordered = append(ordered, group)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].protocol != ordered[j].protocol {
			return ordered[i].protocol < ordered[j].protocol
		}
		return ordered[i].agentName < ordered[j].agentName
	})
	locks := make([]*sync.Mutex, 0, len(ordered))
	p.runtimeLocksMu.Lock()
	for _, group := range ordered {
		lock := p.runtimeLocks[group]
		if lock == nil {
			lock = &sync.Mutex{}
			p.runtimeLocks[group] = lock
		}
		locks = append(locks, lock)
	}
	p.runtimeLocksMu.Unlock()
	for _, lock := range locks {
		lock.Lock()
	}
	return func() {
		for index := len(locks) - 1; index >= 0; index-- {
			locks[index].Unlock()
		}
	}
}

func (p *Pool) StartIdleReleaseLoop(ctx context.Context, idleFor func() time.Duration) {
	if p == nil || idleFor == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				p.ReleaseIdleSessions(idleFor(), now)
			}
		}
	}()
}

func (p *Pool) openSession(ctx context.Context, protocol Protocol, def Definition, in agenttypes.OpenSessionInput) (agenttypes.Session, error) {
	switch protocol {
	case ProtocolClaudeSDK:
		return p.claude.OpenSession(ctx, claude.OpenOptions{
			AgentName:             in.AgentName,
			SessionKey:            in.SessionKey,
			Model:                 in.Model,
			Effort:                in.Effort,
			PlanMode:              in.PlanMode,
			RootPath:              in.RootPath,
			Command:               def.Command,
			Args:                  append([]string{}, def.Args...),
			Env:                   cloneEnv(def.Env),
			DeveloperInstructions: in.DeveloperInstructions,
			ResumeSessionID:       in.AgentSessionID,
			ForkSessionID:         in.ForkPoint.AgentSessionID,
			ResumeMessageID:       in.ForkPoint.ClaudeMessageUUID,
		})
	case ProtocolCodexSDK:
		var codexUserOrdinal *int
		if in.ForkPoint.Kind == agenttypes.ForkPointCodexUserOrdinal {
			value := in.ForkPoint.CodexUserOrdinal
			codexUserOrdinal = &value
		}
		return p.codex.OpenSession(ctx, codex.OpenOptions{
			AgentName:             in.AgentName,
			SessionKey:            in.SessionKey,
			Model:                 in.Model,
			Effort:                in.Effort,
			FastService:           in.FastService,
			PlanMode:              in.PlanMode,
			Probe:                 in.Probe,
			RootPath:              in.RootPath,
			Command:               def.Command,
			Args:                  append([]string{}, def.Args...),
			Env:                   cloneEnv(def.Env),
			DeveloperInstructions: in.DeveloperInstructions,
			ResumeSessionID:       in.AgentSessionID,
			ForkSessionID:         in.ForkPoint.AgentSessionID,
			CodexUserOrdinal:      codexUserOrdinal,
		})
	case ProtocolACP:
		fallthrough
	default:
		var forkSessionID string
		var forkDropUserTurns int
		if in.ForkPoint.Kind == agenttypes.ForkPointACPDropUserTurns {
			forkSessionID = in.ForkPoint.AgentSessionID
			forkDropUserTurns = in.ForkPoint.DropUserTurns
		}
		return p.acp.OpenSession(ctx, acp.OpenOptions{
			AgentName:         in.AgentName,
			SessionKey:        in.SessionKey,
			Model:             in.Model,
			Mode:              in.Mode,
			Effort:            in.Effort,
			RootPath:          in.RootPath,
			Command:           def.Command,
			Args:              def.BuildArgs(in.RootPath),
			Env:               cloneEnv(def.Env),
			MCPServers:        def.MCPServers,
			MCPConfigFiles:    def.MCPConfigFiles,
			DisableMCP:        in.DisableMCP,
			Cwd:               def.ResolveCwd(in.RootPath),
			ResumeSessionID:   in.AgentSessionID,
			ForkSessionID:     forkSessionID,
			ForkDropUserTurns: forkDropUserTurns,
		})
	}
}

func (p *Pool) KillAgentProcess(agentName string, wait time.Duration) (string, bool) {
	_ = wait
	def, ok := p.cfg.GetAgent(agentName)
	if !ok {
		return "", false
	}

	protocol := def.Protocol
	if protocol == "" {
		protocol = DefaultProtocol(agentName)
	}
	unlockRuntime := p.lockRuntimeGroups([]runtimeGroup{{agentName: agentName, protocol: protocol}})
	defer unlockRuntime()
	switch protocol {
	case ProtocolClaudeSDK:
		p.closeSessionsForAgent(agentName, ProtocolClaudeSDK)
		log.Printf("[agent/pool] kill_agent_process.claude_closed agent=%s", agentName)
		return "", true
	case ProtocolCodexSDK:
		p.closeSessionsForAgent(agentName, ProtocolCodexSDK)
		_ = p.codex.Close(agentName)
		log.Printf("[agent/pool] kill_agent_process.codex_closed agent=%s", agentName)
		return "", true
	case ProtocolACP:
		p.closeSessionsForAgent(agentName, ProtocolACP)
		_ = p.acp.Close(agentName)
		if hint, ok := p.acp.RecentCloseHint(agentName); ok {
			log.Printf("[agent/pool] kill_agent_process.hint agent=%s hint=%q", agentName, hint)
			return hint, true
		}
		log.Printf("[agent/pool] kill_agent_process.no_hint agent=%s", agentName)
		return "", false
	default:
		return "", false
	}
}

func (p *Pool) closeSessionsForAgent(agentName string, protocol Protocol) {
	p.closeSessions(
		p.takeSessions(func(entry *sessionEntry) bool {
			return entry.agentName == agentName && entry.protocol == protocol
		}),
	)
}

func cloneEnv(env map[string]string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for key, value := range env {
		out[key] = value
	}
	return out
}

func (p *Pool) mergeGlobalAndAgentEnvLocked(agentEnv map[string]string) map[string]string {
	if len(p.globalEnv) == 0 {
		return cloneEnv(agentEnv)
	}
	out := make(map[string]string, len(p.globalEnv)+len(agentEnv))
	for key, value := range p.globalEnv {
		out[key] = value
	}
	for key, value := range agentEnv {
		out[key] = value
	}
	return out
}

// Close closes a session (not the underlying runtime pool).
func (p *Pool) Close(sessionKey string) {
	p.mu.Lock()
	groups := make([]runtimeGroup, 0, 1)
	if entry := p.sessions[sessionKey]; entry != nil {
		groups = append(groups, runtimeGroup{agentName: entry.agentName, protocol: entry.protocol})
	}
	p.mu.Unlock()
	unlockRuntimes := p.lockRuntimeGroups(groups)
	defer unlockRuntimes()
	entries := p.takeSessions(func(entry *sessionEntry) bool {
		return entry.sessionKey == sessionKey
	})
	if len(entries) == 0 {
		return
	}
	p.closeSessions(entries)
}

func (p *Pool) takeSessions(match func(*sessionEntry) bool) []*sessionEntry {
	p.mu.Lock()
	defer p.mu.Unlock()

	var entries []*sessionEntry
	for key, entry := range p.sessions {
		if entry == nil || !match(entry) {
			continue
		}
		entries = append(entries, entry)
		delete(p.sessions, key)
	}
	return entries
}

func (p *Pool) closeSessions(entries []*sessionEntry) {
	for _, entry := range entries {
		if entry == nil || entry.session == nil {
			continue
		}
		_ = entry.session.Close()
	}
}

// Config returns the pool configuration.
func (p *Pool) Config() Config {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cfg
}

func (p *Pool) CodexRateLimits(ctx context.Context, agentName string) (codex.RateLimitStatus, error) {
	opts, err := p.codexRuntimeOptions(agentName)
	if err != nil {
		return codex.RateLimitStatus{}, err
	}
	return p.codex.ReadRateLimits(ctx, opts)
}

func (p *Pool) ConsumeCodexRateLimitReset(ctx context.Context, agentName, idempotencyKey, creditID string) (codex.ConsumeRateLimitResetResult, error) {
	opts, err := p.codexRuntimeOptions(agentName)
	if err != nil {
		return codex.ConsumeRateLimitResetResult{}, err
	}
	return p.codex.ConsumeRateLimitReset(ctx, opts, idempotencyKey, creditID)
}

func (p *Pool) codexRuntimeOptions(agentName string) (codex.OpenOptions, error) {
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		return codex.OpenOptions{}, errors.New("agent required")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return codex.OpenOptions{}, errors.New("agent pool closed")
	}
	def, ok := p.cfg.GetAgent(agentName)
	if !ok {
		return codex.OpenOptions{}, errors.New("agent not configured: " + agentName)
	}
	protocol := def.Protocol
	if protocol == "" {
		protocol = DefaultProtocol(agentName)
	}
	if protocol != ProtocolCodexSDK {
		return codex.OpenOptions{}, errors.New("agent does not use codex-sdk: " + agentName)
	}
	return codex.OpenOptions{
		AgentName: agentName,
		Command:   def.Command,
		Args:      append([]string(nil), def.Args...),
		Env:       cloneEnv(def.Env),
	}, nil
}

func (p *Pool) UpdateConfig(cfg Config) Config {
	p.mu.Lock()
	defer p.mu.Unlock()
	cfg = p.applyRuntimeEnvOverridesLocked(cfg)
	p.cfg = cfg
	return p.cfg
}

func (p *Pool) SetAgentEnv(agentName string, env map[string]string) error {
	if agentName == "" {
		return errors.New("agent required")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.cfg.Agents {
		if p.cfg.Agents[i].Name != agentName {
			continue
		}
		p.runtimeEnv[agentName] = cloneEnv(env)
		p.cfg.Agents[i].Env = cloneEnv(env)
		return nil
	}
	return errors.New("agent not configured: " + agentName)
}

func (p *Pool) applyRuntimeEnvOverridesLocked(cfg Config) Config {
	if len(p.runtimeEnv) == 0 {
		return cfg
	}
	for i := range cfg.Agents {
		env, ok := p.runtimeEnv[cfg.Agents[i].Name]
		if !ok {
			continue
		}
		cfg.Agents[i].Env = cloneEnv(env)
	}
	return cfg
}

// Get returns an existing session handle if present.
func (p *Pool) Get(sessionKey string) (agenttypes.Session, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.sessions[sessionKey]
	if !ok || entry == nil || entry.session == nil {
		return nil, false
	}
	return entry.session, true
}

// Context returns the pool lifecycle context (read-only).
func (p *Pool) Context() context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.processCtx != nil {
		return p.processCtx
	}
	return context.Background()
}

// CloseAll closes all runtime resources.
func (p *Pool) CloseAll() {
	p.mu.Lock()
	p.closed = true
	cancel := p.cancel
	p.cancel = nil
	groups := make([]runtimeGroup, 0, len(p.cfg.Agents))
	for _, def := range p.cfg.Agents {
		protocol := def.Protocol
		if protocol == "" {
			protocol = DefaultProtocol(def.Name)
		}
		groups = append(groups, runtimeGroup{agentName: def.Name, protocol: protocol})
	}
	p.mu.Unlock()

	// Cancel the process lifecycle before waiting for runtime locks. An ACP
	// process may still be initializing while holding one of those locks; its
	// command and initialize RPC both use this context.
	if cancel != nil {
		cancel()
	}

	unlockRuntimes := p.lockRuntimeGroups(groups)
	defer unlockRuntimes()

	p.mu.Lock()
	sessions := p.sessions
	p.sessions = make(map[string]*sessionEntry)
	acpRuntime := p.acp
	claudeRuntime := p.claude
	codexRuntime := p.codex
	p.mu.Unlock()

	// Claude SDK sessions own independent CLI processes rather than a shared
	// runtime, so each resident session must be closed explicitly. Close them
	// concurrently so shutdown is bounded by one SDK grace period.
	var claudeCloseWG sync.WaitGroup
	for _, entry := range sessions {
		if entry == nil || entry.protocol != ProtocolClaudeSDK || entry.session == nil {
			continue
		}
		claudeCloseWG.Add(1)
		go func(entry *sessionEntry) {
			defer claudeCloseWG.Done()
			if err := entry.session.Close(); err != nil {
				log.Printf("[agent/pool] close_all.claude_error session=%s agent=%s err=%v", entry.sessionKey, entry.agentName, err)
			}
		}(entry)
	}
	claudeCloseWG.Wait()

	if acpRuntime != nil {
		acpRuntime.CloseAll()
	}
	if claudeRuntime != nil {
		claudeRuntime.CloseAll()
	}
	if codexRuntime != nil {
		codexRuntime.CloseAll()
	}
}

const DefaultACPSmokeTimeout = 10 * time.Second

var (
	ErrAgentNotConfigured = errors.New("agent not configured")
	ErrAgentNotACP        = errors.New("agent does not use acp protocol")
)

type ACPDrainResult struct {
	RecycledIdleCount int `json:"recycled_idle_count"`
	ActiveKeptCount   int `json:"active_kept_count"`
}

type ACPSmokeResult struct {
	OK                bool             `json:"ok"`
	Agent             string           `json:"agent"`
	Version           string           `json:"version"`
	LatencyMs         int64            `json:"latency_ms"`
	ModelCount        int              `json:"model_count"`
	RecycledIdleCount int              `json:"recycled_idle_count"`
	ActiveKeptCount   int              `json:"active_kept_count"`
	Error             string           `json:"error"`
	Stage             string           `json:"stage,omitempty"`
	Results           []ACPSmokeResult `json:"results,omitempty"`
}

// DrainIdleACP safely recycles idle sessions and the idle pooled ACP
// subprocess for a single ACP agent without interrupting any active turn.
func (p *Pool) DrainIdleACP(agentName string) (ACPDrainResult, error) {
	if p == nil {
		return ACPDrainResult{}, errors.New("agent pool not configured")
	}
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		return ACPDrainResult{}, errors.New("agent required")
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ACPDrainResult{}, errors.New("agent pool closed")
	}
	def, ok := p.cfg.GetAgent(agentName)
	if !ok {
		p.mu.Unlock()
		return ACPDrainResult{}, fmt.Errorf("%w: %s", ErrAgentNotConfigured, agentName)
	}
	protocol := agentDefinitionProtocol(agentName, def)
	if protocol != ProtocolACP {
		p.mu.Unlock()
		return ACPDrainResult{}, fmt.Errorf("%w: %s", ErrAgentNotACP, agentName)
	}
	p.mu.Unlock()

	unlockRuntime := p.lockRuntimeGroups([]runtimeGroup{{agentName: agentName, protocol: ProtocolACP}})
	defer unlockRuntime()

	var (
		result      ACPDrainResult
		idleEntries []*sessionEntry
	)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ACPDrainResult{}, errors.New("agent pool closed")
	}
	for _, entry := range p.sessions {
		if entry == nil || entry.agentName != agentName || entry.protocol != ProtocolACP {
			continue
		}
		if entry.activeUses > 0 {
			result.ActiveKeptCount++
			continue
		}
		if entry.closing {
			continue
		}
		entry.closing = true
		entry.closeDone = make(chan struct{})
		idleEntries = append(idleEntries, entry)
	}
	p.mu.Unlock()

	hasLiveProcess := p.acp != nil && p.acp.ProcessIDs()[agentName] > 0

	if result.ActiveKeptCount > 0 {
		for _, entry := range idleEntries {
			var closeErr error
			if entry.session != nil {
				closeErr = entry.session.Close()
			}
			p.mu.Lock()
			if current := p.sessions[entry.sessionKey]; current == entry {
				if closeErr == nil {
					delete(p.sessions, entry.sessionKey)
					result.RecycledIdleCount++
				} else {
					entry.closing = false
					entry.lastUsedAt = time.Now()
				}
			}
			close(entry.closeDone)
			p.mu.Unlock()
		}
		log.Printf("[agent/pool] drain_idle_acp.active_kept agent=%s recycled_idle=%d active_kept=%d", agentName, result.RecycledIdleCount, result.ActiveKeptCount)
		return result, nil
	}

	closeErrs := make([]error, len(idleEntries))
	for i, entry := range idleEntries {
		if entry.session != nil {
			closeErrs[i] = entry.session.Close()
		}
	}

	if hasLiveProcess {
		procCloseErr := p.acp.Close(agentName)
		p.mu.Lock()
		if procCloseErr == nil {
			for _, entry := range idleEntries {
				if current := p.sessions[entry.sessionKey]; current == entry {
					delete(p.sessions, entry.sessionKey)
				}
				close(entry.closeDone)
			}
			result.RecycledIdleCount = len(idleEntries)
			if result.RecycledIdleCount == 0 {
				result.RecycledIdleCount = 1
			}
		} else {
			for i, entry := range idleEntries {
				if current := p.sessions[entry.sessionKey]; current == entry {
					if closeErrs[i] == nil {
						delete(p.sessions, entry.sessionKey)
						result.RecycledIdleCount++
					} else {
						entry.closing = false
						entry.lastUsedAt = time.Now()
					}
				}
				close(entry.closeDone)
			}
		}
		p.mu.Unlock()
		if procCloseErr != nil {
			return result, fmt.Errorf("recycle idle acp process: %w", procCloseErr)
		}
		log.Printf("[agent/pool] drain_idle_acp.recycled_process agent=%s recycled_idle=%d", agentName, result.RecycledIdleCount)
		return result, nil
	}

	p.mu.Lock()
	for i, entry := range idleEntries {
		if current := p.sessions[entry.sessionKey]; current == entry {
			if closeErrs[i] == nil {
				delete(p.sessions, entry.sessionKey)
				result.RecycledIdleCount++
			} else {
				entry.closing = false
				entry.lastUsedAt = time.Now()
			}
		}
		close(entry.closeDone)
	}
	p.mu.Unlock()
	log.Printf("[agent/pool] drain_idle_acp.done agent=%s recycled_idle=%d active_kept=0", agentName, result.RecycledIdleCount)
	return result, nil
}

// SmokeACP drains idle pooled processes for one ACP agent (keeping active
// sessions intact), invalidates its capability/model probe cache, and runs an
// isolated ACP initialize handshake within timeout (default 10s) without
// sending any prompt or consuming tokens.
func (p *Pool) SmokeACP(ctx context.Context, agentName string, prober *Prober, timeout time.Duration) (ACPSmokeResult, error) {
	if p == nil {
		return ACPSmokeResult{}, errors.New("agent pool not configured")
	}
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		return ACPSmokeResult{}, errors.New("agent required")
	}
	if timeout <= 0 {
		timeout = DefaultACPSmokeTimeout
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ACPSmokeResult{}, errors.New("agent pool closed")
	}
	def, ok := p.cfg.GetAgent(agentName)
	if !ok {
		p.mu.Unlock()
		return ACPSmokeResult{}, fmt.Errorf("%w: %s", ErrAgentNotConfigured, agentName)
	}
	protocol := agentDefinitionProtocol(agentName, def)
	if protocol != ProtocolACP {
		p.mu.Unlock()
		return ACPSmokeResult{}, fmt.Errorf("%w: %s", ErrAgentNotACP, agentName)
	}
	mergedEnv := p.mergeGlobalAndAgentEnvLocked(def.Env)
	p.mu.Unlock()

	res := ACPSmokeResult{
		Agent: agentName,
	}

	drain, drainErr := p.DrainIdleACP(agentName)
	res.RecycledIdleCount = drain.RecycledIdleCount
	res.ActiveKeptCount = drain.ActiveKeptCount
	if drainErr != nil {
		res.Stage = "drain"
		res.Error = "drain: " + drainErr.Error()
		if prober != nil {
			prober.ReportACPSmokeFailure(agentName, true, res.Error)
		}
		return res, nil
	}

	if prober != nil {
		if err := prober.InvalidateCapabilities(agentName); err != nil {
			log.Printf("[agent/pool] smoke_acp.invalidate_cache_error agent=%s err=%v", agentName, err)
		}
	}

	startedAt := time.Now()
	caps, stage, smokeErr := runIsolatedACPSmoke(ctx, def, mergedEnv, timeout)
	res.LatencyMs = time.Since(startedAt).Milliseconds()
	res.Version = strings.TrimSpace(caps.Version)
	res.ModelCount = len(caps.Models)
	if smokeErr != nil {
		res.Stage = stage
		res.Error = formatACPSmokeError(stage, smokeErr)
		if prober != nil {
			prober.ReportACPSmokeFailure(agentName, stage != "not_installed" && stage != "config", res.Error)
		}
		return res, nil
	}

	res.OK = true
	if prober != nil {
		updated := prober.ApplyACPSmokeCapabilities(agentName, caps)
		if res.ModelCount == 0 {
			res.ModelCount = len(updated.Models)
		}
	}
	return res, nil
}

// SmokeAllACP runs SmokeACP across all configured, installed ACP agents.
func (p *Pool) SmokeAllACP(ctx context.Context, prober *Prober, timeout time.Duration) ACPSmokeResult {
	startedAt := time.Now()
	summary := ACPSmokeResult{
		OK:    true,
		Agent: "all",
	}
	if p == nil {
		summary.OK = false
		summary.Stage = "config"
		summary.Error = "agent pool not configured"
		return summary
	}
	if timeout <= 0 {
		timeout = DefaultACPSmokeTimeout
	}

	cfg := p.Config()
	targets := make([]string, 0, len(cfg.Agents))
	for _, def := range cfg.Agents {
		if agentDefinitionProtocol(def.Name, def) != ProtocolACP {
			continue
		}
		if strings.TrimSpace(def.Command) == "" {
			continue
		}
		if _, err := exec.LookPath(def.Command); err != nil {
			continue
		}
		targets = append(targets, def.Name)
	}
	if len(targets) == 0 {
		summary.LatencyMs = time.Since(startedAt).Milliseconds()
		summary.Results = []ACPSmokeResult{}
		return summary
	}

	results := make([]ACPSmokeResult, len(targets))
	var wg sync.WaitGroup
	for i, name := range targets {
		wg.Add(1)
		go func(idx int, agentName string) {
			defer wg.Done()
			item, err := p.SmokeACP(ctx, agentName, prober, timeout)
			if err != nil {
				item = ACPSmokeResult{
					OK:    false,
					Agent: agentName,
					Stage: "smoke",
					Error: err.Error(),
				}
			}
			results[idx] = item
		}(i, name)
	}
	wg.Wait()

	var errParts []string
	for _, item := range results {
		summary.ModelCount += item.ModelCount
		summary.RecycledIdleCount += item.RecycledIdleCount
		summary.ActiveKeptCount += item.ActiveKeptCount
		if !item.OK {
			summary.OK = false
			if item.Error != "" {
				errParts = append(errParts, item.Agent+": "+item.Error)
			} else {
				errParts = append(errParts, item.Agent+": smoke failed")
			}
		}
	}
	summary.LatencyMs = time.Since(startedAt).Milliseconds()
	summary.Error = strings.Join(errParts, "; ")
	if !summary.OK {
		summary.Stage = "partial"
	}
	summary.Results = results
	return summary
}

func runIsolatedACPSmoke(ctx context.Context, def Definition, env map[string]string, timeout time.Duration) (ACPSmokeCapabilities, string, error) {
	if strings.TrimSpace(def.Command) == "" {
		return ACPSmokeCapabilities{}, "config", errors.New("command required")
	}
	if _, err := exec.LookPath(def.Command); err != nil {
		return ACPSmokeCapabilities{}, "not_installed", err
	}
	workDir, err := EnsureStableWorkDir("agent-smoke", def.Name)
	if err != nil {
		return ACPSmokeCapabilities{}, "workdir", err
	}

	smokeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cwd := def.ResolveCwd(workDir)
	args := def.BuildArgs(workDir)
	proc, err := acp.Start(smokeCtx, def.Name, def.Command, args, cwd, env)
	if err != nil {
		return ACPSmokeCapabilities{}, "start", err
	}
	closed := false
	defer func() {
		if !closed {
			if closeErr := proc.Close(); closeErr != nil {
				log.Printf("[agent/pool] smoke_acp.cleanup_close_error agent=%s err=%v", def.Name, closeErr)
			}
		}
	}()

	if err := proc.Initialize(smokeCtx); err != nil {
		return ACPSmokeCapabilities{}, "initialize", enrichACPSmokeErr(proc, err)
	}

	caps := ACPSmokeCapabilities{
		Version: proc.AgentVersion(),
	}

	smokeSessionKey := fmt.Sprintf("smoke-%s-%d", def.Name, time.Now().UnixNano())
	if err := proc.NewSession(smokeCtx, smokeSessionKey, workDir, true); err != nil {
		if !isACPMethodNotFoundError(err) {
			return caps, "capabilities", enrichACPSmokeErr(proc, err)
		}
		log.Printf("[agent/pool] smoke_acp.new_session_unsupported agent=%s err=%v", def.Name, err)
	} else {
		caps = extractACPSmokeCapabilities(proc, smokeSessionKey)
		if proc.Capability().SupportsSessionClose {
			closeSessCtx, closeSessCancel := context.WithTimeout(context.Background(), time.Second)
			_ = proc.CloseSession(closeSessCtx, smokeSessionKey)
			closeSessCancel()
		}
	}

	closeErr := proc.Close()
	closed = true
	if closeErr != nil {
		return caps, "close", closeErr
	}
	return caps, "", nil
}

func enrichACPSmokeErr(proc *acp.Process, err error) error {
	if proc == nil || err == nil {
		return err
	}
	if hint, ok := proc.RecentStderrHint(); ok && hint != "" && !strings.Contains(err.Error(), hint) {
		return fmt.Errorf("%w (%s)", err, hint)
	}
	return err
}

func isACPMethodNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	var reqErr *acpsdk.RequestError
	if errors.As(err, &reqErr) && reqErr.Code == -32601 {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "method not found")
}

func formatACPSmokeError(stage string, err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	stage = strings.TrimSpace(stage)
	if stage == "" || strings.HasPrefix(msg, stage+":") {
		return msg
	}
	return stage + ": " + msg
}
