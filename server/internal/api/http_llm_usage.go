package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	// The tz query is resolved with time.LoadLocation. Release builds use
	// -trimpath, which leaves no GOROOT zoneinfo to find on Windows.
	_ "time/tzdata"

	"mindfs/server/internal/llmstat"

	"github.com/go-chi/chi/v5"
)

// handleLLMUsageOverview serves the aggregated dashboard payload.
func (h *HTTPHandler) handleLLMUsageOverview(w http.ResponseWriter, r *http.Request) {
	store := h.llmUsageStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("llm usage store unavailable"))
		return
	}
	filter, err := parseLLMUsageFilter(r)
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	overview, err := store.Overview(r.Context(), filter)
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, overview)
}

// handleLLMUsageCompaction serves the per-model compaction threshold advice,
// judged against the OMP policy currently in config.yml.
func (h *HTTPHandler) handleLLMUsageCompaction(w http.ResponseWriter, r *http.Request) {
	store := h.llmUsageStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("llm usage store unavailable"))
		return
	}
	filter, err := parseLLMUsageFilter(r)
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	configFile, err := h.resolveOMPConfigPath()
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	modelsFile, err := homePath(".omp", "agent", "models.yml")
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	policy, err := llmstat.LoadCompactionPolicy(configFile, modelsFile)
	if err != nil {
		respondError(w, http.StatusInternalServerError, err)
		return
	}
	advice, err := store.CompactionAdvice(r.Context(), filter, policy)
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, advice)
}

// handleLLMUsageModelHealth serves the recent 3-hour OMP provider/model health
// summary plus the latest cclaude and antigravity quota snapshots.
func (h *HTTPHandler) handleLLMUsageModelHealth(w http.ResponseWriter, r *http.Request) {
	store := h.llmUsageStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("llm usage store unavailable"))
		return
	}
	health, err := store.ModelHealth(r.Context())
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, health)
}

// handleLLMUsageCompactionApply writes one validated compaction.modelThresholds
// entry into the local OMP config.yml. Strictly limited to direct loopback
// requests (rejects any relayed/forwarded request with 403) and enforces E2EE
// request proof when enabled.
func (h *HTTPHandler) handleLLMUsageCompactionApply(w http.ResponseWriter, r *http.Request) {
	if !isDirectLoopbackRequest(r) {
		respondError(w, http.StatusForbidden, errors.New("compaction apply requires direct loopback access"))
		return
	}
	if _, err := h.requireRequestProof(r); err != nil {
		respondError(w, http.StatusUnauthorized, err)
		return
	}

	var req struct {
		Model     string `json:"model"`
		Threshold string `json:"threshold"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid request payload"))
		return
	}
	if _, err := llmstat.ValidateCompactionModel(req.Model); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	if _, _, err := llmstat.ValidateCompactionThreshold(req.Threshold); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}

	configFile, err := h.resolveOMPConfigPath()
	if err != nil {
		log.Printf("[llm-usage] resolve OMP config path: %v", err)
		respondError(w, http.StatusInternalServerError, errors.New("unable to locate OMP config"))
		return
	}

	result, err := llmstat.ApplyCompactionThreshold(configFile, req.Model, req.Threshold)
	if err != nil {
		switch {
		case errors.Is(err, llmstat.ErrInvalidCompactionModel),
			errors.Is(err, llmstat.ErrInvalidCompactionThreshold),
			errors.Is(err, llmstat.ErrInvalidCompactionConfig):
			respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		default:
			log.Printf("[llm-usage] apply compaction threshold: %v", err)
			respondError(w, http.StatusInternalServerError, errors.New("failed to update OMP compaction config"))
		}
		return
	}

	respondJSON(w, http.StatusOK, result)
}

func (h *HTTPHandler) resolveOMPConfigPath() (string, error) {
	if h != nil && strings.TrimSpace(h.OMPConfigPath) != "" {
		return strings.TrimSpace(h.OMPConfigPath), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New("unable to resolve home directory")
	}
	return filepath.Join(home, ".omp", "agent", "config.yml"), nil
}

// handleLLMUsageSessions serves LLM usage aggregated by MindFS (or external) session.
func (h *HTTPHandler) handleLLMUsageSessions(w http.ResponseWriter, r *http.Request) {
	store := h.llmUsageStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("llm usage store unavailable"))
		return
	}
	filter, err := parseLLMUsageFilter(r)
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	limit, err := parsePositiveIntQuery(r, "limit")
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	offset, err := parseNonNegativeInt64Query(r, "offset")
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	query := r.URL.Query()
	bindings := h.loadBoundSessions(r.Context())
	result, err := store.Sessions(r.Context(), llmstat.SessionQuery{
		Filter:           filter,
		RootID:           strings.TrimSpace(query.Get("root_id")),
		Agent:            strings.TrimSpace(query.Get("agent")),
		Status:           strings.TrimSpace(query.Get("status")),
		Query:            strings.TrimSpace(query.Get("q")),
		IncludeExternal:  parseBoolQuery(query.Get("include_external")),
		IncludeTitleJobs: parseBoolQuery(query.Get("include_title_jobs")),
		Sort:             strings.TrimSpace(query.Get("sort")),
		Limit:            limit,
		Offset:           int(offset),
	}, bindings)
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, result)
}

// handleLLMUsageAgyQuota serves cached Antigravity quota snapshots and token usage series.
func (h *HTTPHandler) handleLLMUsageAgyQuota(w http.ResponseWriter, r *http.Request) {
	store := h.llmUsageStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("llm usage store unavailable"))
		return
	}
	filter, err := parseLLMUsageFilter(r)
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	resp, err := store.AgyQuota(r.Context(), filter)
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, resp)
}

// handleLLMUsageAgyQuotaRefresh starts an asynchronous Antigravity /usage capture.
func (h *HTTPHandler) handleLLMUsageAgyQuotaRefresh(w http.ResponseWriter, r *http.Request) {
	store := h.llmUsageStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("llm usage store unavailable"))
		return
	}
	started, available := store.TryRefreshAgyQuota()
	if !available {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("antigravity quota capture unavailable"))
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]any{
		"started":     started,
		"in_progress": true,
	})
}

// handleLLMUsageClaudeQuota serves cached Claude subscription usage snapshots.
func (h *HTTPHandler) handleLLMUsageClaudeQuota(w http.ResponseWriter, r *http.Request) {
	store := h.llmUsageStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("llm usage store unavailable"))
		return
	}
	filter, err := parseLLMUsageFilter(r)
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	resp, err := store.ClaudeQuota(r.Context(), filter)
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, resp)
}

// handleLLMUsageClaudeQuotaRefresh starts an asynchronous Claude usage capture.
func (h *HTTPHandler) handleLLMUsageClaudeQuotaRefresh(w http.ResponseWriter, r *http.Request) {
	store := h.llmUsageStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("llm usage store unavailable"))
		return
	}
	started, available := store.TryRefreshClaudeQuota()
	if !available {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("claude quota capture unavailable"))
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]any{
		"started":     started,
		"in_progress": true,
	})
}

// handleLLMUsageCCRemoteQuota serves cached cc-remote Claude subscription usage snapshots.
func (h *HTTPHandler) handleLLMUsageCCRemoteQuota(w http.ResponseWriter, r *http.Request) {
	store := h.llmUsageStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("llm usage store unavailable"))
		return
	}
	filter, err := parseLLMUsageFilter(r)
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	resp, err := store.CCRemoteQuota(r.Context(), filter)
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, resp)
}

// handleLLMUsageCCRemoteQuotaRefresh starts an asynchronous cc-remote quota capture.
func (h *HTTPHandler) handleLLMUsageCCRemoteQuotaRefresh(w http.ResponseWriter, r *http.Request) {
	store := h.llmUsageStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("llm usage store unavailable"))
		return
	}
	started, available := store.TryRefreshCCRemoteQuota()
	if !available {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("cc-remote quota capture unavailable"))
		return
	}
	respondJSON(w, http.StatusAccepted, map[string]any{
		"started":     started,
		"in_progress": true,
	})
}

// handleLLMUsageRequests pages the raw request records.
func (h *HTTPHandler) handleLLMUsageRequests(w http.ResponseWriter, r *http.Request) {
	store := h.llmUsageStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("llm usage store unavailable"))
		return
	}
	filter, err := parseLLMUsageFilter(r)
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	limit, err := parsePositiveIntQuery(r, "limit")
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	query := r.URL.Query()
	bindings := h.loadBoundSessions(r.Context())
	sessionKey := strings.TrimSpace(query.Get("session_key"))
	rootID := strings.TrimSpace(query.Get("root_id"))
	agent := strings.TrimSpace(query.Get("agent"))
	agentSessionID := strings.TrimSpace(query.Get("agent_session_id"))

	var members []llmstat.SessionMember
	if sessionKey != "" || agentSessionID != "" {
		members, err = store.ResolveSessionMembers(r.Context(), rootID, sessionKey, agent, agentSessionID, bindings)
		if err != nil {
			respondLLMUsageError(w, err)
			return
		}
		if len(members) == 0 {
			respondJSON(w, http.StatusOK, map[string]any{
				"requests":    []llmstat.Request{},
				"next_cursor": "",
			})
			return
		}
	}

	records, next, err := store.Requests(r.Context(), llmstat.RequestQuery{
		Filter:  filter,
		Status:  strings.TrimSpace(query.Get("status")),
		Members: members,
		Limit:   limit,
		Cursor:  strings.TrimSpace(query.Get("cursor")),
	})
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	if err := store.EnrichRequests(r.Context(), records, bindings); err != nil {
		log.Printf("[llm-usage] enrich requests: %v", err)
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"requests":    records,
		"next_cursor": next,
	})
}

// handleLLMUsageRequest serves one record; the web detail drawer uses it.
func (h *HTTPHandler) handleLLMUsageRequest(w http.ResponseWriter, r *http.Request) {
	store := h.llmUsageStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("llm usage store unavailable"))
		return
	}
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("id required"))
		return
	}
	record, err := store.RequestByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, llmstat.ErrNotFound) {
			respondError(w, http.StatusNotFound, errInvalidRequest("request not found"))
			return
		}
		respondLLMUsageError(w, err)
		return
	}
	items := []llmstat.Request{*record}
	if err := store.EnrichRequests(r.Context(), items, h.loadBoundSessions(r.Context())); err == nil {
		*record = items[0]
	}
	respondJSON(w, http.StatusOK, record)
}

// handleLLMUsageRefresh forces one ingest pass plus a cclaude sync so a page
// reload sees requests written seconds ago. A pass already running answers 202
// instead of blocking.
func (h *HTTPHandler) handleLLMUsageRefresh(w http.ResponseWriter, r *http.Request) {
	store := h.llmUsageStore()
	if store == nil {
		respondError(w, http.StatusServiceUnavailable, errServiceUnavailable("llm usage store unavailable"))
		return
	}
	result, ran, err := store.TryIngest(r.Context())
	if err != nil {
		respondLLMUsageError(w, err)
		return
	}
	if !ran {
		respondJSON(w, http.StatusAccepted, map[string]any{"in_progress": true})
		return
	}
	// The cclaude bridge may be unreachable; that must not fail the local pass.
	claude, synced, err := store.SyncClaudeSessions(r.Context())
	resp := map[string]any{
		"scanned_files": result.ScannedFiles,
		"parsed_files":  result.ParsedFiles,
		"inserted":      result.Inserted,
		"pruned":        result.Pruned,
		"bad_lines":     result.BadLines,
	}
	if synced {
		resp["claude_sessions"] = claude
	}
	if err != nil {
		resp["claude_sessions_error"] = err.Error()
	}
	respondJSON(w, http.StatusOK, resp)
}

// llmUsageBalanceTimeout bounds one gateway wallet lookup. Balances are a
// convenience on the page, so a slow gateway must not hold the response.
const llmUsageBalanceTimeout = 5 * time.Second

// llmUsageProviderBalance is one provider's wallet snapshot. Balance stays null
// when the gateway cannot be reached; the page renders the rest as usual.
type llmUsageProviderBalance struct {
	Balance *float64 `json:"balance"`
	Unit    string   `json:"unit"`
	Text    string   `json:"text"`
	Error   *string  `json:"error"`
}

// handleLLMUsageMeta serves provider metadata plus wallet balances. Every
// balance is fetched concurrently and a failing gateway only nulls its own
// entry, so the page always renders.
func (h *HTTPHandler) handleLLMUsageMeta(w http.ResponseWriter, r *http.Request) {
	providers := map[string]llmstat.ProviderMeta{}
	modelsFile, err := homePath(".omp", "agent", "models.yml")
	if err != nil {
		log.Printf("[llm-usage] resolve OMP models.yml: %v", err)
	} else {
		metas, err := llmstat.LoadProviderMeta(modelsFile)
		if err != nil {
			log.Printf("[llm-usage] load provider meta: %v", err)
		}
		for name, meta := range metas {
			providers[name] = meta
		}
	}
	if store := h.llmUsageStore(); store != nil {
		names, err := store.Providers(r.Context())
		if err != nil {
			log.Printf("[llm-usage] list stored providers: %v", err)
		}
		for _, name := range names {
			if _, ok := providers[name]; ok {
				continue
			}
			providers[name] = llmstat.ProviderMeta{Name: name, Models: []string{}}
		}
		if _, ok := providers["antigravity"]; !ok && store.HasAgyDataSource() {
			providers["antigravity"] = llmstat.ProviderMeta{Name: "Antigravity", Models: []string{}}
		}
		if _, ok := providers["cclaude"]; !ok && store.HasClaudeDataSource() {
			providers["cclaude"] = llmstat.ProviderMeta{Name: "cclaude (CC Cloud)", Models: []string{}}
		}
		for _, name := range []string{"antigravity", "cclaude"} {
			sub, ok := providers[name]
			if !ok {
				continue
			}
			usage, err := store.SubscriptionUsage(r.Context(), name)
			if err != nil {
				log.Printf("[llm-usage] subscription usage %s: %v", name, err)
			}
			if sub.Name == "" || sub.Name == name {
				sub.Name = map[string]string{"antigravity": "Antigravity", "cclaude": "cclaude (CC Cloud)"}[name]
			}
			if sub.Group == "" {
				sub.Group = "订阅"
			}
			if usage != nil && usage.MonthlyPriceUSD > 0 {
				sub.MonthlyCost = usage.MonthlyPriceUSD
				if sub.Note == "" {
					sub.Note = strings.TrimSpace(usage.Plan+" ") + fmt.Sprintf("$%g/月", usage.MonthlyPriceUSD)
				}
			}
			sub.HasKey = false
			sub.Subscription = true
			providers[name] = sub
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"providers": providers,
		"balance":   fetchLLMUsageBalances(r.Context(), providers),
	})
}

func (h *HTTPHandler) loadBoundSessions(ctx context.Context) []llmstat.BoundSession {
	if h == nil || h.AppContext == nil {
		return nil
	}
	roots := h.AppContext.ListRoots()
	if len(roots) == 0 {
		return nil
	}
	var out []llmstat.BoundSession
	for _, root := range roots {
		mgr, err := h.AppContext.GetSessionManager(root.ID)
		if err != nil || mgr == nil {
			continue
		}
		bindings, err := mgr.ListSessionBindings(ctx)
		if err != nil {
			log.Printf("[llm-usage] list bindings root=%s err=%v", root.ID, err)
			continue
		}
		rootName := strings.TrimSpace(root.Name)
		if rootName == "" {
			rootName = root.ID
		}
		for _, b := range bindings {
			out = append(out, llmstat.BoundSession{
				RootID:           root.ID,
				RootName:         rootName,
				SessionKey:       b.SessionKey,
				SessionName:      b.SessionName,
				ParentSessionKey: b.ParentSessionKey,
				TaskID:           b.TaskID,
				Agent:            b.Agent,
				AgentSessionID:   b.AgentSessionID,
				UpdatedAtMS:      b.UpdatedAt.UnixMilli(),
			})
		}
	}
	return out
}

func parseBoolQuery(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// fetchLLMUsageBalances queries the providers that still carry a key, in
// parallel, so one bad gateway costs at most llmUsageBalanceTimeout instead of a
// serial sum of timeouts. Retired providers stay in the map without a balance.
func fetchLLMUsageBalances(ctx context.Context, providers map[string]llmstat.ProviderMeta) map[string]llmUsageProviderBalance {
	balances := make(map[string]llmUsageProviderBalance, len(providers))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, meta := range providers {
		if !meta.HasKey {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			result := fetchLLMUsageProviderBalance(ctx, name)
			mu.Lock()
			balances[name] = result
			mu.Unlock()
		}()
	}
	wg.Wait()
	return balances
}

func fetchLLMUsageProviderBalance(ctx context.Context, name string) llmUsageProviderBalance {
	provider, err := readOMPProvider(name)
	if err != nil {
		message := err.Error()
		return llmUsageProviderBalance{Error: &message}
	}
	ctx, cancel := context.WithTimeout(ctx, llmUsageBalanceTimeout)
	defer cancel()
	usage, err := fetchOMPProviderUsage(ctx, provider)
	if err != nil {
		message := err.Error()
		return llmUsageProviderBalance{Error: &message}
	}
	balance, ok := usage.availableBalance()
	if !ok {
		message := "provider usage response has no balance"
		return llmUsageProviderBalance{Error: &message}
	}
	unit := strings.TrimSpace(usage.Unit)
	return llmUsageProviderBalance{
		Balance: &balance,
		Unit:    unit,
		Text:    formatTokenStationMoney(balance, unit),
	}
}

func (h *HTTPHandler) llmUsageStore() *llmstat.Store {
	if h == nil || h.AppContext == nil {
		return nil
	}
	return h.AppContext.GetLLMUsage()
}

// errLLMUsageQuery marks a malformed query parameter, which is a client error
// rather than a store failure.
var errLLMUsageQuery = errors.New("llm usage: invalid query")

func respondLLMUsageError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errLLMUsageQuery),
		errors.Is(err, llmstat.ErrInvalidRange),
		errors.Is(err, llmstat.ErrInvalidStatus),
		errors.Is(err, llmstat.ErrInvalidCursor):
		respondError(w, http.StatusBadRequest, err)
	default:
		respondError(w, http.StatusInternalServerError, err)
	}
}

func parseLLMUsageFilter(r *http.Request) (llmstat.Filter, error) {
	from, err := parseOptionalTimeQuery(r, "from")
	if err != nil {
		return llmstat.Filter{}, fmt.Errorf("%w: %v", errLLMUsageQuery, err)
	}
	to, err := parseOptionalTimeQuery(r, "to")
	if err != nil {
		return llmstat.Filter{}, fmt.Errorf("%w: %v", errLLMUsageQuery, err)
	}
	query := r.URL.Query()
	filter := llmstat.Filter{
		From:     from,
		To:       to,
		Provider: strings.TrimSpace(query.Get("provider")),
		Model:    strings.TrimSpace(query.Get("model")),
		Folder:   strings.TrimSpace(query.Get("folder")),
		Bucket:   strings.TrimSpace(query.Get("bucket")),
	}
	if !from.IsZero() && !to.IsZero() && !from.Before(to) {
		return llmstat.Filter{}, llmstat.ErrInvalidRange
	}
	offset, err := parseLLMUsageTZOffset(query.Get("tz"))
	if err != nil {
		return llmstat.Filter{}, fmt.Errorf("%w: %v", errLLMUsageQuery, err)
	}
	filter.TZOffsetMinutes = offset
	return filter, nil
}

// parseLLMUsageTZOffset converts an IANA zone name into the minute offset in
// force right now. A window that straddles a DST switch is therefore bucketed
// with today's offset; the query has no field that would pin the historical one.
// Empty means the server's local zone.
func parseLLMUsageTZOffset(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	at := time.Now()
	location := time.Local
	if trimmed != "" {
		loaded, err := time.LoadLocation(trimmed)
		if err != nil {
			return 0, errInvalidRequest("tz must be an IANA time zone name")
		}
		location = loaded
	}
	_, offsetSeconds := at.In(location).Zone()
	return offsetSeconds / 60, nil
}
