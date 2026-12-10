// Package llmstat ingests per-request LLM usage records from the local OMP
// session files and aggregates them by provider, model, and time bucket.
//
// Only per-request metadata is stored: no prompt or completion text ever
// enters this database. Records expire after retentionDays unless they failed.
package llmstat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	configpkg "mindfs/server/internal/config"

	_ "modernc.org/sqlite"
)

const (
	dbDirName             = "llm-usage"
	dbFileName            = "llm-usage.db"
	sessionsDirEnvKey     = "MINDFS_OMP_SESSIONS_DIR"
	agyDirEnvKey          = "MINDFS_AGY_CONVERSATIONS_DIR"
	agyQuotaScriptEnvKey  = "MINDFS_AGY_QUOTA_SCRIPT"
	claudeQuotaScriptEnv  = "MINDFS_CLAUDE_QUOTA_SCRIPT"
	providerAntigravity   = "antigravity"
	sourceAntigravity     = "antigravity"
	antigravityMonthlyUSD = 199.0
	retentionDays         = 90
	defaultLimit          = 50
	maxLimit              = 200
)

// IsSubscriptionProvider reports whether provider is billed by a flat
// subscription rather than per-token pricing. Their cost columns hold the
// API-equivalent price, which never enters the paid cost totals.
func IsSubscriptionProvider(provider string) bool {
	p := strings.TrimSpace(provider)
	return strings.EqualFold(p, providerAntigravity) || strings.EqualFold(p, providerCClaude)
}

func computeUnpriced(stopReason, provider string, costTotal float64, inputTokens, outputTokens int64) bool {
	return stopReason != stopReasonError &&
		!IsSubscriptionProvider(provider) &&
		costTotal == 0 && (inputTokens+outputTokens) > 0
}

// ErrNotFound reports a request id that is absent or already expired.
var ErrNotFound = errors.New("llm request not found")

const requestTableSchema = `
CREATE TABLE IF NOT EXISTS llm_requests (
	id TEXT PRIMARY KEY,
	session_file TEXT NOT NULL DEFAULT '',
	folder TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT 'message',
	agent TEXT NOT NULL DEFAULT '',
	agent_session_id TEXT NOT NULL DEFAULT '',
	ts_ms INTEGER NOT NULL DEFAULT 0,
	completed_ms INTEGER NOT NULL DEFAULT 0,
	provider TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	api TEXT NOT NULL DEFAULT '',
	input_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	cache_write_tokens INTEGER NOT NULL DEFAULT 0,
	reasoning_tokens INTEGER NOT NULL DEFAULT 0,
	cost_input REAL NOT NULL DEFAULT 0,
	cost_output REAL NOT NULL DEFAULT 0,
	cost_cache_read REAL NOT NULL DEFAULT 0,
	cost_cache_write REAL NOT NULL DEFAULT 0,
	cost_total REAL NOT NULL DEFAULT 0,
	ttft_ms INTEGER NOT NULL DEFAULT 0,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	stop_reason TEXT NOT NULL DEFAULT '',
	error_message TEXT NOT NULL DEFAULT '',
	timed_out INTEGER NOT NULL DEFAULT 0,
	credential_id INTEGER NOT NULL DEFAULT 0
);`

const cursorTableSchema = `
CREATE TABLE IF NOT EXISTS llm_ingest_files (
	path TEXT PRIMARY KEY,
	size INTEGER NOT NULL DEFAULT 0,
	mtime_ms INTEGER NOT NULL DEFAULT 0,
	offset INTEGER NOT NULL DEFAULT 0,
	folder TEXT NOT NULL DEFAULT '',
	agent_session_id TEXT NOT NULL DEFAULT '',
	parent_session_id TEXT NOT NULL DEFAULT '',
	session_title TEXT NOT NULL DEFAULT '',
	fingerprint TEXT NOT NULL DEFAULT '',
	fingerprint_len INTEGER NOT NULL DEFAULT 0,
	last_scan_ms INTEGER NOT NULL DEFAULT 0
);`

// compactionTableSchema holds OMP compaction entries: when context was cut and
// how large it was before and after. Only sizes are kept, never the summary.
const compactionTableSchema = `
CREATE TABLE IF NOT EXISTS llm_compactions (
	id TEXT PRIMARY KEY,
	session_file TEXT NOT NULL DEFAULT '',
	ts_ms INTEGER NOT NULL DEFAULT 0,
	tokens_before INTEGER NOT NULL DEFAULT 0,
	tokens_after INTEGER NOT NULL DEFAULT 0,
	method TEXT NOT NULL DEFAULT ''
);`

// agyQuotaTableSchema stores periodic Antigravity TUI /usage quota snapshots.
const agyQuotaTableSchema = `
CREATE TABLE IF NOT EXISTS agy_quota_snapshots (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	group_key TEXT NOT NULL,
	group_label TEXT NOT NULL DEFAULT '',
	models_text TEXT NOT NULL DEFAULT '',
	weekly_remaining REAL NOT NULL DEFAULT 0,
	weekly_reset_text TEXT NOT NULL DEFAULT '',
	weekly_reset_at_ms INTEGER NOT NULL DEFAULT 0,
	five_hour_remaining REAL NOT NULL DEFAULT 0,
	five_hour_reset_text TEXT NOT NULL DEFAULT '',
	five_hour_reset_at_ms INTEGER NOT NULL DEFAULT 0,
	error_message TEXT NOT NULL DEFAULT ''
);`

// claudeQuotaTableSchema stores periodic Claude subscription usage snapshots,
// one row per limit window (five_hour, seven_day, ...) per capture.
const claudeQuotaTableSchema = `
CREATE TABLE IF NOT EXISTS claude_quota_snapshots (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	window_key TEXT NOT NULL,
	utilization REAL NOT NULL DEFAULT 0,
	resets_at_ms INTEGER NOT NULL DEFAULT 0,
	plan TEXT NOT NULL DEFAULT '',
	tier TEXT NOT NULL DEFAULT ''
);`

// ccRemoteQuotaTableSchema stores periodic cc-remote Claude subscription usage
// snapshots separately from cclaude so legacy cclaude purges never touch it.
const ccRemoteQuotaTableSchema = `
CREATE TABLE IF NOT EXISTS cc_remote_quota_snapshots (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts_ms INTEGER NOT NULL,
	window_key TEXT NOT NULL,
	utilization REAL NOT NULL DEFAULT 0,
	resets_at_ms INTEGER NOT NULL DEFAULT 0,
	plan TEXT NOT NULL DEFAULT '',
	tier TEXT NOT NULL DEFAULT ''
);`

// schemaVersion is stored in PRAGMA user_version. Version 1 added
// llm_compactions; version 2 added agent/agent_session_id columns and
// agy_quota_snapshots, triggering a one-time rescan to populate session ids.
const schemaVersion = 2

var indexStatements = []string{
	`CREATE INDEX IF NOT EXISTS llm_requests_ts ON llm_requests(ts_ms)`,
	`CREATE INDEX IF NOT EXISTS llm_requests_provider_ts ON llm_requests(provider, ts_ms)`,
	`CREATE INDEX IF NOT EXISTS llm_requests_agent_session ON llm_requests(agent, agent_session_id, ts_ms)`,
	`CREATE INDEX IF NOT EXISTS llm_compactions_ts ON llm_compactions(ts_ms)`,
	`CREATE INDEX IF NOT EXISTS agy_quota_snapshots_ts ON agy_quota_snapshots(ts_ms, group_key)`,
	`CREATE INDEX IF NOT EXISTS claude_quota_snapshots_ts ON claude_quota_snapshots(ts_ms)`,
	`CREATE INDEX IF NOT EXISTS cc_remote_quota_snapshots_ts ON cc_remote_quota_snapshots(ts_ms)`,
}

const insertRequestSQL = `
INSERT INTO llm_requests (
	id, session_file, folder, source, agent, agent_session_id, ts_ms, completed_ms, provider, model, api,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
	cost_input, cost_output, cost_cache_read, cost_cache_write, cost_total,
	ttft_ms, duration_ms, stop_reason, error_message, timed_out, credential_id
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	agent = CASE WHEN llm_requests.agent = '' THEN excluded.agent ELSE llm_requests.agent END,
	agent_session_id = CASE WHEN llm_requests.agent_session_id = '' THEN excluded.agent_session_id ELSE llm_requests.agent_session_id END
WHERE (llm_requests.agent = '' AND excluded.agent <> '')
   OR (llm_requests.agent_session_id = '' AND excluded.agent_session_id <> '')`

const insertCompactionSQL = `
INSERT OR IGNORE INTO llm_compactions (id, session_file, ts_ms, tokens_before, tokens_after, method)
VALUES (?, ?, ?, ?, ?, ?)`

const selectRequestColumns = `
	id, session_file, folder, source, agent, agent_session_id, ts_ms, completed_ms, provider, model, api,
	input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens,
	cost_input, cost_output, cost_cache_read, cost_cache_write, cost_total,
	ttft_ms, duration_ms, stop_reason, error_message, timed_out, credential_id`

// Store owns the SQLite database holding aggregated request metadata.
type Store struct {
	db             *sql.DB
	sessionsDir    string
	agyDir         string
	agyQuotaScript string
	now            func() time.Time

	mu           sync.Mutex
	quotaMu      sync.Mutex
	quotaRunning bool
	quotaLastErr string
	quotaRunner  func(context.Context) ([]AgyQuotaGroup, int64, error)
	bgCtx        context.Context

	// Claude subscription capture shares quotaMu with the Antigravity one.
	claudeQuotaScript      string
	claudeQuotaRunning     bool
	claudeQuotaLastErr     string
	claudeQuotaLastAttempt int64
	claudeQuotaRunner      func(context.Context) (ClaudeQuotaCapture, error)

	// cc-remote subscription capture also shares quotaMu.
	ccRemoteQuotaBin         string
	ccRemoteQuotaRunning     bool
	ccRemoteQuotaLastErr     string
	ccRemoteQuotaLastAttempt int64
	ccRemoteQuotaRunner      func(context.Context) (ClaudeQuotaCapture, error)

	// cclaude request sync also shares quotaMu.
	claudeSessionsScript      string
	claudeSessionsRunning     bool
	claudeSessionsLastErr     string
	claudeSessionsLastAttempt int64
	claudeSessionsRunner      func(context.Context, int64) (ClaudeSessionsCapture, error)

	// pricesFile and metaFile are the optional provider-prices.yml and
	// provider-meta.yml overlays; blank uses the built-in defaults.
	pricesFile string
	metaFile   string
}

// DefaultSessionsDir resolves the OMP session root, honouring
// MINDFS_OMP_SESSIONS_DIR so a profile or test run can point elsewhere.
func DefaultSessionsDir() string {
	if dir := strings.TrimSpace(os.Getenv(sessionsDirEnvKey)); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".omp", "agent", "sessions")
}

// DefaultAgyConversationsDir resolves the Antigravity CLI conversations root.
func DefaultAgyConversationsDir() string {
	if dir := strings.TrimSpace(os.Getenv(agyDirEnvKey)); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
}

// DefaultAgyQuotaScript resolves agy-quota.py if present on disk.
func DefaultAgyQuotaScript() string {
	return defaultQuotaScript(agyQuotaScriptEnvKey, "agy-quota.py", "agy-usage")
}

// DefaultClaudeQuotaScript resolves cclaude-usage.mjs if present on disk.
func DefaultClaudeQuotaScript() string {
	return defaultQuotaScript(claudeQuotaScriptEnv, "cclaude-usage.mjs", "cclaude-usage")
}

// defaultQuotaScript honours envKey (a set but missing path disables the
// capture), then looks beside the config, the executable, and the workspace.
func defaultQuotaScript(envKey, fileName, toolDir string) string {
	if p := strings.TrimSpace(os.Getenv(envKey)); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		return ""
	}
	var candidates []string
	if dir, err := configpkg.MindFSConfigDir(); err == nil && strings.TrimSpace(dir) != "" {
		candidates = append(candidates, filepath.Join(dir, fileName))
	}
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, fileName),
			filepath.Join(exeDir, "tools", toolDir, fileName),
		)
	}
	candidates = append(candidates, filepath.Join(`C:\xiangmu\MindFS-OMP\tools`, toolDir, fileName))
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

// SetAgyConversationsDir overrides the Antigravity conversations directory.
func (s *Store) SetAgyConversationsDir(dir string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.agyDir = strings.TrimSpace(dir)
	s.mu.Unlock()
}

// SetAgyQuotaScript overrides the script used to capture Antigravity /usage quota.
func (s *Store) SetAgyQuotaScript(path string) {
	if s == nil {
		return
	}
	s.quotaMu.Lock()
	s.agyQuotaScript = strings.TrimSpace(path)
	s.quotaMu.Unlock()
}

// SetClaudeQuotaScript overrides the script used to capture Claude subscription usage.
func (s *Store) SetClaudeQuotaScript(path string) {
	if s == nil {
		return
	}
	s.quotaMu.Lock()
	s.claudeQuotaScript = strings.TrimSpace(path)
	s.quotaMu.Unlock()
}

// HasAgyDataSource reports whether an Antigravity conversations dir or quota
// script is configured.
func (s *Store) HasAgyDataSource() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	hasDir := s.agyDir != ""
	s.mu.Unlock()
	s.quotaMu.Lock()
	hasScript := s.agyQuotaScript != ""
	s.quotaMu.Unlock()
	return hasDir || hasScript
}

// HasClaudeDataSource reports whether a cclaude quota or sessions source is configured.
func (s *Store) HasClaudeDataSource() bool {
	if s == nil {
		return false
	}
	s.quotaMu.Lock()
	hasSource := s.claudeQuotaRunner != nil || s.claudeQuotaScript != "" ||
		s.claudeSessionsRunner != nil || s.claudeSessionsScript != ""
	s.quotaMu.Unlock()
	return hasSource
}

// DefaultDBFile resolves the database location next to the other MindFS config.
func DefaultDBFile() (string, error) {
	dir, err := configpkg.MindFSConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, dbDirName, dbFileName), nil
}

// Open prepares the store. A blank sessionsDir disables ingest but keeps
// querying working, which lets the API answer with whatever is already stored.
func Open(dbFile, sessionsDir string) (*Store, error) {
	if strings.TrimSpace(dbFile) == "" {
		return nil, errors.New("llmstat: db file required")
	}
	if err := os.MkdirAll(filepath.Dir(dbFile), 0o755); err != nil {
		return nil, err
	}
	// Two MindFS processes can share this file; WAL plus a busy timeout keeps a
	// concurrent ingest from failing with SQLITE_BUSY.
	db, err := sql.Open("sqlite", dbFile+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, schema := range []string{requestTableSchema, cursorTableSchema, compactionTableSchema, agyQuotaTableSchema, claudeQuotaTableSchema, ccRemoteQuotaTableSchema} {
		if _, err := db.Exec(schema); err != nil {
			db.Close()
			return nil, err
		}
	}
	// Older databases predate fingerprint, agent, and session-link columns.
	for _, stmt := range []string{
		`ALTER TABLE llm_ingest_files ADD COLUMN fingerprint TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE llm_ingest_files ADD COLUMN fingerprint_len INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE llm_ingest_files ADD COLUMN agent_session_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE llm_ingest_files ADD COLUMN parent_session_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE llm_ingest_files ADD COLUMN session_title TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE llm_requests ADD COLUMN agent TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE llm_requests ADD COLUMN agent_session_id TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := db.Exec(stmt); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			db.Close()
			return nil, err
		}
	}
	for _, stmt := range indexStatements {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err := migrateSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := purgeLegacyCCRemote(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, sessionsDir: strings.TrimSpace(sessionsDir), now: time.Now, bgCtx: context.Background()}, nil
}

// purgeLegacyCCRemote deletes retired cc-remote request rows, cursors, and
// remote OAuth quota snapshots once replaced by cclaude.
func purgeLegacyCCRemote(db *sql.DB) error {
	for _, stmt := range []string{
		`DELETE FROM llm_requests WHERE agent = 'cc-remote' OR provider = 'cc-remote' OR source = 'cc-remote'`,
		`DELETE FROM llm_ingest_files WHERE path LIKE 'cc-remote:%'`,
		`DELETE FROM claude_quota_snapshots WHERE tier = 'default_claude_ai'`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// migrateSchema forgets every ingest cursor when the database predates the
// current schema, so the next pass rereads each file. Request rows backfill
// agent and agent_session_id via ON CONFLICT DO UPDATE without duplicating rows.
func migrateSchema(db *sql.DB) error {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version >= schemaVersion {
		return nil
	}
	if _, err := db.Exec(`UPDATE llm_requests SET agent = 'omp' WHERE agent = '' AND source IN ('message', 'model_usage')`); err != nil {
		return err
	}
	if _, err := db.Exec(`DELETE FROM llm_ingest_files`); err != nil {
		return err
	}
	_, err := db.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion))
	return err
}

// OpenDefault opens the standard configuration using DefaultDBFile.
func OpenDefault() (*Store, error) {
	dbFile, err := DefaultDBFile()
	if err != nil {
		return nil, err
	}
	store, err := Open(dbFile, DefaultSessionsDir())
	if err != nil {
		return nil, err
	}
	store.SetAgyConversationsDir(DefaultAgyConversationsDir())
	store.SetAgyQuotaScript(DefaultAgyQuotaScript())
	store.SetClaudeQuotaScript(DefaultClaudeQuotaScript())
	store.SetClaudeSessionsScript(DefaultClaudeSessionsScript())
	store.SetCCRemoteQuotaCommand(DefaultCCRemoteQuotaCommand())
	store.pricesFile = providerPricesPath()
	store.metaFile = providerMetaOverridePath()
	return store, nil
}

// Close releases the database handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// Start ingests once and then refreshes on an interval until ctx is done.
func (s *Store) Start(ctx context.Context, interval time.Duration) {
	if s == nil {
		return
	}
	if ctx != nil {
		s.quotaMu.Lock()
		s.bgCtx = ctx
		s.quotaMu.Unlock()
	}
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	go func() {
		refreshClaude := func() {
			s.quotaMu.Lock()
			hasSessions := s.claudeSessionsRunner != nil || s.claudeSessionsScript != ""
			s.quotaMu.Unlock()
			if hasSessions {
				s.maybeAutoSyncClaudeSessions(ctx)
				return
			}
			s.maybeAutoRefreshClaudeQuota(ctx)
		}
		if _, err := s.Ingest(ctx); err != nil {
			logf("ingest.error err=%v", err)
		}
		// Antigravity quota is captured only on demand (POST /agy-quota/refresh).
		refreshClaude()
		s.maybeAutoRefreshCCRemoteQuota(ctx)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := s.Ingest(ctx); err != nil {
					logf("ingest.error err=%v", err)
				}
				refreshClaude()
				s.maybeAutoRefreshCCRemoteQuota(ctx)
			}
		}
	}()
}

// Request is one upstream model call as recorded by OMP or Antigravity.
type Request struct {
	ID               string  `json:"id"`
	SessionFile      string  `json:"session_file"`
	Folder           string  `json:"folder,omitempty"`
	Source           string  `json:"source"`
	Agent            string  `json:"agent,omitempty"`
	AgentSessionID   string  `json:"agent_session_id,omitempty"`
	Timestamp        int64   `json:"timestamp"`
	CompletedAt      int64   `json:"completed_at,omitempty"`
	Provider         string  `json:"provider"`
	Model            string  `json:"model"`
	API              string  `json:"api,omitempty"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	ReasoningTokens  int64   `json:"reasoning_tokens"`
	CostInput        float64 `json:"cost_input"`
	CostOutput       float64 `json:"cost_output"`
	CostCacheRead    float64 `json:"cost_cache_read"`
	CostCacheWrite   float64 `json:"cost_cache_write"`
	CostTotal        float64 `json:"cost_total"`
	TTFTMs           int64   `json:"ttft_ms"`
	DurationMs       int64   `json:"duration_ms"`
	StopReason       string  `json:"stop_reason,omitempty"`
	ErrorMessage     string  `json:"error_message,omitempty"`
	TimedOut         bool    `json:"timed_out"`
	CredentialID     int64   `json:"credential_id,omitempty"`
	Unpriced         bool    `json:"unpriced"`
	Subscription     bool    `json:"subscription,omitempty"`
	RootID           string  `json:"root_id,omitempty"`
	RootName         string  `json:"root_name,omitempty"`
	SessionKey       string  `json:"session_key,omitempty"`
	SessionName      string  `json:"session_name,omitempty"`
}

// Tokens exposes the record's counters in the aggregate shape.
func (r *Request) Tokens() Tokens {
	return Tokens{
		Input:      r.InputTokens,
		Output:     r.OutputTokens,
		CacheRead:  r.CacheReadTokens,
		CacheWrite: r.CacheWriteTokens,
	}
}

// Compaction is one OMP context compaction: the context size that triggered it
// and the size it left behind.
type Compaction struct {
	ID           string
	SessionFile  string
	Timestamp    int64
	TokensBefore int64
	TokensAfter  int64
	Method       string
}

// Filter narrows every aggregate query.
type Filter struct {
	From            time.Time
	To              time.Time
	Provider        string
	Model           string
	Folder          string
	Bucket          string // "hour" or "day"; empty picks by span
	TZOffsetMinutes int    // shifts day/hour boundaries to the caller's calendar
}

// SessionMember identifies one agent session belonging to an aggregated session.
type SessionMember struct {
	Agent          string `json:"agent"`
	AgentSessionID string `json:"agent_session_id"`
}

// RequestQuery pages the raw request list.
type RequestQuery struct {
	Filter
	Status  string          // "", "ok", "error", "timeout", "unpriced"
	Members []SessionMember // optional session filter across (agent, agent_session_id)
	Limit   int
	Cursor  string // id of the last row of the previous page
}

// Tokens carries the four token counters used by every aggregate.
type Tokens struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
}

// All counts every token class the provider billed, which keeps per-1k price
// math consistent with a cost figure that includes cache reads and writes.
func (t Tokens) All() int64 { return t.Input + t.Output + t.CacheRead + t.CacheWrite }

// CachedInput is the denominator of the cache hit rate.
func (t Tokens) CachedInput() int64 { return t.Input + t.CacheRead + t.CacheWrite }

// Stat is one aggregation bucket: overall, a provider, or a model.
type Stat struct {
	Requests    int64   `json:"requests"`
	Errors      int64   `json:"errors"`
	Timeouts    int64   `json:"timeouts"`
	ErrorRate   float64 `json:"error_rate"`
	TimeoutRate float64 `json:"timeout_rate"`

	Tokens Tokens `json:"tokens"`

	CacheReported       bool     `json:"cache_reported"`
	CacheRate           *float64 `json:"cache_rate"`
	CacheSavings        float64  `json:"cache_savings"`
	SavedPer1k          float64  `json:"saved_per_1k"`
	CacheWriteCostShare float64  `json:"cache_write_cost_share"`
	// Cost and its parts cover pay-per-token providers only; subscription rows
	// contribute their list-price equivalent to APIEquivCost instead.
	Cost           float64 `json:"cost"`
	APIEquivCost   float64 `json:"api_equiv_cost"`
	CostInput      float64 `json:"cost_input"`
	CostOutput     float64 `json:"cost_output"`
	CostCacheRead  float64 `json:"cost_cache_read"`
	CostCacheWrite float64 `json:"cost_cache_write"`
	Unpriced       int64   `json:"unpriced"`
	CostPer1k      float64 `json:"cost_per_1k"`
	CostPerTurn    float64 `json:"cost_per_turn"`

	TTFTMsP50     int64   `json:"ttft_p50"`
	TTFTMsP90     int64   `json:"ttft_p90"`
	DurationMsP50 int64   `json:"duration_p50"`
	TokensPerSec  float64 `json:"tokens_per_second"`

	FirstSeenAt int64 `json:"first_seen_at"`
	LastSeenAt  int64 `json:"last_seen_at"`
}

// GroupStat is a Stat tagged with the grouping key. SubscriptionUsage is set on
// subscription provider groups only.
type GroupStat struct {
	Provider          string             `json:"provider,omitempty"`
	Model             string             `json:"model,omitempty"`
	API               string             `json:"api,omitempty"`
	Subscription      bool               `json:"subscription,omitempty"`
	SubscriptionUsage *SubscriptionUsage `json:"subscription_usage,omitempty"`
	Stat
}

// BucketStat is one point of the time series.
type BucketStat struct {
	Timestamp int64   `json:"timestamp"`
	Requests  int64   `json:"requests"`
	Errors    int64   `json:"errors"`
	Tokens    Tokens  `json:"tokens"`
	Cost         float64 `json:"cost"`
	APIEquivCost float64 `json:"api_equiv_cost"`
	TTFTMsP50 int64   `json:"ttft_p50"`
}

// Overview is the single payload the dashboard page needs.
type Overview struct {
	From       int64        `json:"from"`
	To         int64        `json:"to"`
	Bucket     string       `json:"bucket"`
	Overall    Stat         `json:"overall"`
	ByProvider []GroupStat  `json:"by_provider"`
	ByModel    []GroupStat  `json:"by_model"`
	TimeSeries []BucketStat `json:"time_series"`
}

// IngestResult reports what one ingest pass did.
type IngestResult struct {
	ScannedFiles int   `json:"scanned_files"`
	ParsedFiles  int   `json:"parsed_files"`
	Inserted     int64 `json:"inserted"`
	Pruned       int64 `json:"pruned"`
	BadLines     int64 `json:"bad_lines"`
}

// Reset clears every stored row; used by tests and maintenance.
func (s *Store) Reset(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []string{`DELETE FROM llm_requests`, `DELETE FROM llm_compactions`, `DELETE FROM llm_ingest_files`, `DELETE FROM agy_quota_snapshots`, `DELETE FROM claude_quota_snapshots`, `DELETE FROM cc_remote_quota_snapshots`} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) prune(ctx context.Context) (int64, error) {
	cutoff := s.now().Add(-retentionDays * 24 * time.Hour).UnixMilli()
	res, err := s.db.ExecContext(ctx, `DELETE FROM llm_requests WHERE ts_ms < ? AND stop_reason <> ?`, cutoff, stopReasonError)
	if err != nil {
		return 0, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM llm_compactions WHERE ts_ms < ?`, cutoff); err != nil {
		return 0, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM agy_quota_snapshots WHERE ts_ms < ?`, cutoff); err != nil {
		return 0, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM claude_quota_snapshots WHERE ts_ms < ?`, cutoff); err != nil {
		return 0, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM cc_remote_quota_snapshots WHERE ts_ms < ?`, cutoff); err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func logf(format string, args ...any) {
	log.Printf("[llmstat] "+format, args...)
}
