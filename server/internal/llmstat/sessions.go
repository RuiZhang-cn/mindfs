package llmstat

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
)

// BoundSession links one MindFS session to an external agent session id.
type BoundSession struct {
	RootID           string
	RootName         string
	SessionKey       string
	SessionName      string
	ParentSessionKey string
	TaskID           string
	Agent            string
	AgentSessionID   string
	UpdatedAtMS      int64
}

// SessionQuery controls GET /api/llm-usage/sessions filtering and sorting.
type SessionQuery struct {
	Filter
	RootID           string
	Agent            string
	Status           string // "", "error"
	Query            string
	IncludeExternal  bool
	IncludeTitleJobs bool
	Sort             string // "last_seen", "cost", "tokens", "requests", "errors"
	Limit            int
	Offset           int
}

// SessionModelStat summarizes one model's calls inside a single session.
type SessionModelStat struct {
	Provider     string  `json:"provider"`
	Model        string  `json:"model"`
	Subscription bool    `json:"subscription,omitempty"`
	Requests     int64   `json:"requests"`
	Errors       int64   `json:"errors"`
	Tokens       Tokens  `json:"tokens"`
	Cost         float64 `json:"cost"`
	APIEquivCost float64 `json:"api_equiv_cost"`
}

// SessionUsage is one aggregated session row returned by Sessions().
type SessionUsage struct {
	ID               string   `json:"id"`
	Bound            bool     `json:"bound"`
	TitleJob         bool     `json:"title_job,omitempty"`
	RootID           string   `json:"root_id,omitempty"`
	RootName         string   `json:"root_name,omitempty"`
	SessionKey       string   `json:"session_key,omitempty"`
	SessionName      string   `json:"session_name"`
	ParentSessionKey string   `json:"parent_session_key,omitempty"`
	TaskID           string   `json:"task_id,omitempty"`
	Folder           string   `json:"folder,omitempty"`
	Agents           []string `json:"agents"`
	HasSubscription  bool     `json:"has_subscription,omitempty"`
	SubscriptionOnly bool     `json:"subscription_only,omitempty"`
	Stat             Stat     `json:"stat"`
	// Estimated share of the cclaude rate limits this session consumed,
	// derived from its API-equivalent cost and the latest quota calibration.
	SubscriptionFiveHourPct *float64           `json:"subscription_five_hour_pct,omitempty"`
	SubscriptionSevenDayPct *float64           `json:"subscription_seven_day_pct,omitempty"`
	Models                  []SessionModelStat `json:"models"`
	LastError               string             `json:"last_error,omitempty"`
	LastErrorAt             int64              `json:"last_error_at,omitempty"`
	Members                 []SessionMember    `json:"members"`
}

// SessionRootOption describes one project root present in the window's sessions.
type SessionRootOption struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// SessionListResult is the response payload of GET /api/llm-usage/sessions.
type SessionListResult struct {
	From     int64               `json:"from"`
	To       int64               `json:"to"`
	Total    int                 `json:"total"`
	Sessions []SessionUsage      `json:"sessions"`
	Roots    []SessionRootOption `json:"roots"`
}

type agentSessionKey struct {
	agent string
	sid   string
}

type ingestFileMeta struct {
	folder     string
	title      string
	isTitleJob bool
}

type resolvedSessionMeta struct {
	id               string
	bound            bool
	titleJob         bool
	rootID           string
	rootName         string
	sessionKey       string
	sessionName      string
	parentSessionKey string
	taskID           string
	folder           string
	member           SessionMember
}

type sessionResolver struct {
	direct           map[agentSessionKey]BoundSession
	childrenByParent map[string][]string
	fileMeta         map[agentSessionKey]ingestFileMeta
	cache            map[agentSessionKey]resolvedSessionMeta
}

func (s *Store) buildSessionResolver(ctx context.Context, bindings []BoundSession) (*sessionResolver, error) {
	r := &sessionResolver{
		direct:           make(map[agentSessionKey]BoundSession, len(bindings)),
		childrenByParent: make(map[string][]string),
		fileMeta:         make(map[agentSessionKey]ingestFileMeta),
		cache:            make(map[agentSessionKey]resolvedSessionMeta),
	}
	for _, b := range bindings {
		agent := strings.ToLower(strings.TrimSpace(b.Agent))
		sid := strings.TrimSpace(b.AgentSessionID)
		if agent == "" || sid == "" {
			continue
		}
		k := agentSessionKey{agent: agent, sid: sid}
		if prev, exists := r.direct[k]; !exists || b.UpdatedAtMS > prev.UpdatedAtMS {
			r.direct[k] = b
		}
	}

	rows, err := s.db.QueryContext(ctx, `SELECT path, folder, agent_session_id, parent_session_id, session_title FROM llm_ingest_files`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var filePath, folder, sid, parentID, title string
		if err := rows.Scan(&filePath, &folder, &sid, &parentID, &title); err != nil {
			return nil, err
		}
		sid = strings.TrimSpace(sid)
		parentID = strings.TrimSpace(parentID)
		agent := agentOMP
		switch {
		case strings.HasPrefix(filePath, "agy:"):
			agent = providerAntigravity
		case strings.HasPrefix(filePath, cclaudeCursorPrefix):
			agent = agentCClaude
		}
		if agent == agentOMP && parentID != "" && sid != "" && parentID != sid {
			r.childrenByParent[parentID] = append(r.childrenByParent[parentID], sid)
		}
		if sid != "" {
			k := agentSessionKey{agent: agent, sid: sid}
			cur := r.fileMeta[k]
			if cur.folder == "" && strings.TrimSpace(folder) != "" {
				cur.folder = strings.TrimSpace(folder)
			}
			if cur.title == "" && strings.TrimSpace(title) != "" {
				cur.title = strings.TrimSpace(title)
			}
			if isTitleRenameSession(filePath, folder) {
				cur.isTitleJob = true
			}
			r.fileMeta[k] = cur
		}
	}
	return r, rows.Err()
}

func isTitleRenameSession(sessionFile, folder string) bool {
	return strings.Contains(strings.ToLower(sessionFile), "mindfs-title-rename") ||
		strings.Contains(strings.ToLower(folder), "mindfs-title-rename")
}

func inferRequestIdentity(agent, sid, sessionFile, source, provider string) (string, string) {
	a := strings.ToLower(strings.TrimSpace(agent))
	if a == "" {
		if source == sourceAntigravity || strings.EqualFold(strings.TrimSpace(provider), providerAntigravity) || strings.HasPrefix(sessionFile, "agy/") {
			a = providerAntigravity
		} else if source == sourceCClaude || strings.EqualFold(strings.TrimSpace(provider), providerCClaude) || strings.HasPrefix(sessionFile, cclaudeCursorPrefix) {
			a = agentCClaude
		} else {
			a = agentOMP
		}
	}
	s := strings.TrimSpace(sid)
	if s == "" {
		if a == providerAntigravity {
			base := strings.TrimPrefix(sessionFile, "agy/")
			s = strings.TrimSuffix(base, ".db")
		} else {
			parts := strings.Split(filepath.ToSlash(sessionFile), "/")
			if len(parts) > 2 {
				s = extractSessionUUIDFromName(parts[1])
			}
			if s == "" {
				s = extractSessionUUIDFromName(sessionFile)
			}
		}
	}
	return a, s
}

func (r *sessionResolver) resolve(agent, sid, sessionFile, folder, source, provider string) resolvedSessionMeta {
	a, s := inferRequestIdentity(agent, sid, sessionFile, source, provider)
	if s != "" {
		if cached, ok := r.cache[agentSessionKey{agent: a, sid: s}]; ok {
			return cached
		}
	}

	titleJob := isTitleRenameSession(sessionFile, folder)
	var meta ingestFileMeta
	if s != "" {
		meta = r.fileMeta[agentSessionKey{agent: a, sid: s}]
		if meta.isTitleJob {
			titleJob = true
		}
		if folder == "" {
			folder = meta.folder
		}
	}

	// 1. Direct MindFS binding takes priority so explicit forks stay independent.
	if s != "" {
		if bound, ok := r.direct[agentSessionKey{agent: a, sid: s}]; ok {
			res := resolvedSessionMeta{
				id:               "mindfs:" + bound.RootID + ":" + bound.SessionKey,
				bound:            true,
				rootID:           bound.RootID,
				rootName:         bound.RootName,
				sessionKey:       bound.SessionKey,
				sessionName:      bound.SessionName,
				parentSessionKey: bound.ParentSessionKey,
				taskID:           bound.TaskID,
				folder:           folder,
				member:           SessionMember{Agent: a, AgentSessionID: s},
			}
			r.cache[agentSessionKey{agent: a, sid: s}] = res
			return res
		}
	}

	// 2. For OMP edit-forks whose ancestor lost its direct binding, walk
	// parent -> child to attach pre-edit turns to the surviving MindFS session.
	if a == agentOMP && s != "" {
		if bound, ok := r.findBoundDescendant(s); ok {
			res := resolvedSessionMeta{
				id:               "mindfs:" + bound.RootID + ":" + bound.SessionKey,
				bound:            true,
				rootID:           bound.RootID,
				rootName:         bound.RootName,
				sessionKey:       bound.SessionKey,
				sessionName:      bound.SessionName,
				parentSessionKey: bound.ParentSessionKey,
				taskID:           bound.TaskID,
				folder:           folder,
				member:           SessionMember{Agent: a, AgentSessionID: s},
			}
			r.cache[agentSessionKey{agent: a, sid: s}] = res
			return res
		}
	}

	// 3. Unbound / external CLI session.
	id := "ext:" + a + ":" + s
	if s == "" {
		id = "extfile:" + sessionFile
	}
	name := strings.TrimSpace(meta.title)
	if name == "" {
		name = formatExternalSessionName(a, s, folder, sessionFile)
	}
	res := resolvedSessionMeta{
		id:          id,
		bound:       false,
		titleJob:    titleJob,
		sessionName: name,
		folder:      folder,
		member:      SessionMember{Agent: a, AgentSessionID: s},
	}
	if s != "" {
		r.cache[agentSessionKey{agent: a, sid: s}] = res
	}
	return res
}

func (r *sessionResolver) findBoundDescendant(startSID string) (BoundSession, bool) {
	visited := map[string]bool{startSID: true}
	queue := append([]string(nil), r.childrenByParent[startSID]...)
	var best BoundSession
	found := false

	for depth := 0; len(queue) > 0 && depth < 24; depth++ {
		var next []string
		for _, child := range queue {
			if visited[child] {
				continue
			}
			visited[child] = true
			if b, ok := r.direct[agentSessionKey{agent: agentOMP, sid: child}]; ok {
				if !found || b.UpdatedAtMS > best.UpdatedAtMS || (b.UpdatedAtMS == best.UpdatedAtMS && b.SessionKey < best.SessionKey) {
					best = b
					found = true
				}
				continue
			}
			next = append(next, r.childrenByParent[child]...)
		}
		if found {
			return best, true
		}
		queue = next
	}
	return BoundSession{}, false
}

func formatExternalSessionName(agent, sid, folder, sessionFile string) string {
	shortID := sid
	if len(shortID) > 8 {
		shortID = shortID[:8]
	}
	if shortID == "" {
		shortID = filepath.Base(sessionFile)
	}
	base := ""
	if folder != "" {
		base = filepath.Base(filepath.Clean(folder))
	}
	if base != "" && base != "." && base != string(filepath.Separator) {
		return base + " · " + shortID
	}
	if agent != "" {
		return agent + " · " + shortID
	}
	return shortID
}

// ResolveSessionMembers returns every (agent, agent_session_id) belonging to
// either a MindFS session (including edit-fork ancestors) or a single external session.
func (s *Store) ResolveSessionMembers(
	ctx context.Context,
	rootID, sessionKey, agent, agentSessionID string,
	bindings []BoundSession,
) ([]SessionMember, error) {
	rootID = strings.TrimSpace(rootID)
	sessionKey = strings.TrimSpace(sessionKey)
	agent = strings.ToLower(strings.TrimSpace(agent))
	agentSessionID = strings.TrimSpace(agentSessionID)

	if sessionKey == "" {
		if agentSessionID == "" {
			return nil, nil
		}
		return []SessionMember{{Agent: agent, AgentSessionID: agentSessionID}}, nil
	}

	resolver, err := s.buildSessionResolver(ctx, bindings)
	if err != nil {
		return nil, err
	}
	seen := make(map[agentSessionKey]bool)
	var members []SessionMember
	add := func(a, sid string) {
		if a == "" || sid == "" {
			return
		}
		k := agentSessionKey{agent: a, sid: sid}
		if seen[k] {
			return
		}
		seen[k] = true
		members = append(members, SessionMember{Agent: a, AgentSessionID: sid})
	}

	for _, b := range bindings {
		if b.SessionKey != sessionKey {
			continue
		}
		if rootID != "" && b.RootID != rootID {
			continue
		}
		add(strings.ToLower(strings.TrimSpace(b.Agent)), strings.TrimSpace(b.AgentSessionID))
	}
	// Also include unbound ancestor OMP session files that resolve to this MindFS session.
	for k := range resolver.fileMeta {
		if k.agent != agentOMP {
			continue
		}
		meta := resolver.resolve(k.agent, k.sid, "", "", sourceMessage, "")
		if meta.bound && meta.sessionKey == sessionKey && (rootID == "" || meta.rootID == rootID) {
			add(k.agent, k.sid)
		}
	}
	return members, nil
}

// EnrichRequests populates RootID, RootName, SessionKey, and SessionName on raw requests.
func (s *Store) EnrichRequests(ctx context.Context, reqs []Request, bindings []BoundSession) error {
	if s == nil || s.db == nil || len(reqs) == 0 {
		return nil
	}
	resolver, err := s.buildSessionResolver(ctx, bindings)
	if err != nil {
		return err
	}
	for i := range reqs {
		req := &reqs[i]
		meta := resolver.resolve(req.Agent, req.AgentSessionID, req.SessionFile, req.Folder, req.Source, req.Provider)
		req.Agent = meta.member.Agent
		if req.AgentSessionID == "" {
			req.AgentSessionID = meta.member.AgentSessionID
		}
		req.RootID = meta.rootID
		req.RootName = meta.rootName
		req.SessionKey = meta.sessionKey
		req.SessionName = meta.sessionName
	}
	return nil
}

type sessionAcc struct {
	meta      resolvedSessionMeta
	stat      *groupAcc
	models    map[string]*sessionModelAcc
	agents    map[string]bool
	members   map[agentSessionKey]bool
	hasSub    bool
	hasNonSub bool
	lastErr   string
	lastErrAt int64
}

type sessionModelAcc struct {
	provider string
	model    string
	sub      bool
	requests int64
	errors   int64
	tokens   Tokens
	cost     float64
	apiEquiv float64
}

// Sessions aggregates LLM usage grouped by MindFS session (or external CLI session).
func (s *Store) Sessions(ctx context.Context, q SessionQuery, bindings []BoundSession) (SessionListResult, error) {
	from, to, err := s.effectiveRange(q.Filter)
	if err != nil {
		return SessionListResult{}, err
	}
	resolver, err := s.buildSessionResolver(ctx, bindings)
	if err != nil {
		return SessionListResult{}, err
	}

	where, args := buildWhere(Filter{From: from, To: to, Provider: q.Provider, Model: q.Model, Folder: q.Folder})
	rows, err := s.db.QueryContext(ctx, `
SELECT session_file, folder, source, agent, agent_session_id, ts_ms, provider, model,
       input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
       cost_input, cost_output, cost_cache_read, cost_cache_write, cost_total,
       ttft_ms, duration_ms, stop_reason, error_message, timed_out
FROM llm_requests `+where+`
ORDER BY ts_ms ASC`, args...)
	if err != nil {
		return SessionListResult{}, err
	}
	defer rows.Close()

	grouped := make(map[string]*sessionAcc)
	for rows.Next() {
		var (
			req     Request
			timedIn int
		)
		if err := rows.Scan(
			&req.SessionFile, &req.Folder, &req.Source, &req.Agent, &req.AgentSessionID,
			&req.Timestamp, &req.Provider, &req.Model,
			&req.InputTokens, &req.OutputTokens, &req.CacheReadTokens, &req.CacheWriteTokens,
			&req.CostInput, &req.CostOutput, &req.CostCacheRead, &req.CostCacheWrite, &req.CostTotal,
			&req.TTFTMs, &req.DurationMs, &req.StopReason, &req.ErrorMessage, &timedIn,
		); err != nil {
			return SessionListResult{}, err
		}
		req.TimedOut = timedIn != 0
		isSub := IsSubscriptionProvider(req.Provider)
		req.Subscription = isSub
		req.Unpriced = computeUnpriced(req.StopReason, req.Provider, req.CostTotal, req.InputTokens, req.OutputTokens)

		meta := resolver.resolve(req.Agent, req.AgentSessionID, req.SessionFile, req.Folder, req.Source, req.Provider)
		acc := grouped[meta.id]
		if acc == nil {
			acc = &sessionAcc{
				meta:    meta,
				stat:    &groupAcc{},
				models:  make(map[string]*sessionModelAcc),
				agents:  make(map[string]bool),
				members: make(map[agentSessionKey]bool),
			}
			grouped[meta.id] = acc
		}
		if acc.meta.folder == "" && meta.folder != "" {
			acc.meta.folder = meta.folder
		}
		if meta.member.Agent != "" {
			acc.agents[meta.member.Agent] = true
			if meta.member.AgentSessionID != "" {
				acc.members[agentSessionKey{agent: meta.member.Agent, sid: meta.member.AgentSessionID}] = true
			}
		}
		if isSub {
			acc.hasSub = true
		} else {
			acc.hasNonSub = true
		}

		savings := cacheSavings(&req)
		acc.stat.add(&req, savings)

		if req.StopReason == stopReasonError && req.Timestamp >= acc.lastErrAt {
			acc.lastErrAt = req.Timestamp
			if req.ErrorMessage != "" {
				acc.lastErr = req.ErrorMessage
			}
		}

		mKey := req.Provider + "\x00" + req.Model
		mAcc := acc.models[mKey]
		if mAcc == nil {
			mAcc = &sessionModelAcc{
				provider: req.Provider,
				model:    req.Model,
				sub:      isSub,
			}
			acc.models[mKey] = mAcc
		}
		mAcc.requests++
		if req.StopReason == stopReasonError {
			mAcc.errors++
		}
		mAcc.tokens.Input += req.InputTokens
		mAcc.tokens.Output += req.OutputTokens
		mAcc.tokens.CacheRead += req.CacheReadTokens
		mAcc.tokens.CacheWrite += req.CacheWriteTokens
		if isSub {
			mAcc.apiEquiv += req.CostTotal
		} else {
			mAcc.cost += req.CostTotal
		}
	}
	if err := rows.Err(); err != nil {
		return SessionListResult{}, err
	}

	rootCounts := make(map[string]SessionRootOption)
	filterRoot := strings.TrimSpace(q.RootID)
	filterAgent := strings.ToLower(strings.TrimSpace(q.Agent))
	filterStatus := strings.ToLower(strings.TrimSpace(q.Status))
	filterQuery := strings.ToLower(strings.TrimSpace(q.Query))

	filtered := make([]SessionUsage, 0, len(grouped))
	for _, acc := range grouped {
		if acc.meta.titleJob {
			if !q.IncludeTitleJobs {
				continue
			}
		} else if !acc.meta.bound && !q.IncludeExternal {
			continue
		}
		if acc.meta.bound && acc.meta.rootID != "" {
			opt := rootCounts[acc.meta.rootID]
			opt.ID = acc.meta.rootID
			opt.Name = acc.meta.rootName
			if opt.Name == "" {
				opt.Name = acc.meta.rootID
			}
			opt.Count++
			rootCounts[acc.meta.rootID] = opt
		}

		if filterRoot != "" && acc.meta.rootID != filterRoot {
			continue
		}
		if filterAgent != "" && !acc.agents[filterAgent] {
			continue
		}
		stat := acc.stat.finish()
		if filterStatus == "error" && stat.Errors == 0 {
			continue
		}

		agents := make([]string, 0, len(acc.agents))
		for a := range acc.agents {
			agents = append(agents, a)
		}
		sort.Strings(agents)

		members := make([]SessionMember, 0, len(acc.members))
		for m := range acc.members {
			members = append(members, SessionMember{Agent: m.agent, AgentSessionID: m.sid})
		}
		sort.Slice(members, func(i, j int) bool {
			if members[i].Agent != members[j].Agent {
				return members[i].Agent < members[j].Agent
			}
			return members[i].AgentSessionID < members[j].AgentSessionID
		})

		models := make([]SessionModelStat, 0, len(acc.models))
		for _, m := range acc.models {
			models = append(models, SessionModelStat{
				Provider:     m.provider,
				Model:        m.model,
				Subscription: m.sub,
				Requests:     m.requests,
				Errors:       m.errors,
				Tokens:       m.tokens,
				Cost:         m.cost,
				APIEquivCost: m.apiEquiv,
			})
		}
		sort.Slice(models, func(i, j int) bool {
			if ci, cj := models[i].Cost+models[i].APIEquivCost, models[j].Cost+models[j].APIEquivCost; ci != cj {
				return ci > cj
			}
			if models[i].Requests != models[j].Requests {
				return models[i].Requests > models[j].Requests
			}
			return models[i].Model < models[j].Model
		})

		row := SessionUsage{
			ID:               acc.meta.id,
			Bound:            acc.meta.bound,
			TitleJob:         acc.meta.titleJob,
			RootID:           acc.meta.rootID,
			RootName:         acc.meta.rootName,
			SessionKey:       acc.meta.sessionKey,
			SessionName:      acc.meta.sessionName,
			ParentSessionKey: acc.meta.parentSessionKey,
			TaskID:           acc.meta.taskID,
			Folder:           acc.meta.folder,
			Agents:           agents,
			HasSubscription:  acc.hasSub,
			SubscriptionOnly: acc.hasSub && !acc.hasNonSub,
			Stat:             stat,
			Models:           models,
			LastError:        acc.lastErr,
			LastErrorAt:      acc.lastErrAt,
			Members:          members,
		}
		if filterQuery != "" && !sessionMatchesQuery(row, filterQuery) {
			continue
		}
		filtered = append(filtered, row)
	}

	sortSessions(filtered, q.Sort)

	roots := make([]SessionRootOption, 0, len(rootCounts))
	for _, opt := range rootCounts {
		roots = append(roots, opt)
	}
	sort.Slice(roots, func(i, j int) bool {
		if roots[i].Count != roots[j].Count {
			return roots[i].Count > roots[j].Count
		}
		return roots[i].ID < roots[j].ID
	})

	total := len(filtered)
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	if offset >= total {
		filtered = []SessionUsage{}
	} else {
		end := min(offset+limit, total)
		filtered = filtered[offset:end]
	}
	var rate *SubscriptionRate
	for i := range filtered {
		var equiv float64
		for _, m := range filtered[i].Models {
			if strings.EqualFold(m.Provider, providerCClaude) {
				equiv += m.APIEquivCost
			}
		}
		if equiv <= 0 {
			continue
		}
		if rate == nil {
			r, err := s.claudeSubscriptionRate(ctx)
			if err != nil {
				return SessionListResult{}, err
			}
			rate = &r
		}
		if rate.FiveHourPctPerUSD != nil {
			v := equiv * *rate.FiveHourPctPerUSD
			filtered[i].SubscriptionFiveHourPct = &v
		}
		if rate.SevenDayPctPerUSD != nil {
			v := equiv * *rate.SevenDayPctPerUSD
			filtered[i].SubscriptionSevenDayPct = &v
		}
	}

	return SessionListResult{
		From:     from.UnixMilli(),
		To:       to.UnixMilli(),
		Total:    total,
		Sessions: filtered,
		Roots:    roots,
	}, nil
}

func sessionMatchesQuery(row SessionUsage, q string) bool {
	for _, field := range []string{row.SessionName, row.RootName, row.RootID, row.SessionKey, row.TaskID, row.Folder} {
		if strings.Contains(strings.ToLower(field), q) {
			return true
		}
	}
	for _, m := range row.Models {
		if strings.Contains(strings.ToLower(m.Provider+"/"+m.Model), q) {
			return true
		}
	}
	for _, m := range row.Members {
		if strings.Contains(strings.ToLower(m.AgentSessionID), q) {
			return true
		}
	}
	return false
}

func sortSessions(items []SessionUsage, mode string) {
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		switch strings.ToLower(strings.TrimSpace(mode)) {
		case "cost":
			if a.Stat.Cost != b.Stat.Cost {
				return a.Stat.Cost > b.Stat.Cost
			}
		case "tokens":
			at, bt := a.Stat.Tokens.All(), b.Stat.Tokens.All()
			if at != bt {
				return at > bt
			}
		case "requests":
			if a.Stat.Requests != b.Stat.Requests {
				return a.Stat.Requests > b.Stat.Requests
			}
		case "errors":
			if a.Stat.Errors != b.Stat.Errors {
				return a.Stat.Errors > b.Stat.Errors
			}
		}
		if a.Stat.LastSeenAt != b.Stat.LastSeenAt {
			return a.Stat.LastSeenAt > b.Stat.LastSeenAt
		}
		if a.Stat.Cost != b.Stat.Cost {
			return a.Stat.Cost > b.Stat.Cost
		}
		return a.ID < b.ID
	})
}
