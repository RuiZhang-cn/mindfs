package llmstat

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ErrInvalidRange reports a window whose start is not before its end.
var ErrInvalidRange = errors.New("llm usage: from must be before to")

// ErrInvalidStatus reports an unknown request status filter.
var ErrInvalidStatus = errors.New("llm usage: unsupported status")

// ErrInvalidCursor reports a paging cursor that is not "ts:id".
var ErrInvalidCursor = errors.New("llm usage: invalid cursor")

type groupAcc struct {
	stat  Stat
	ttfts []int64
	durs  []int64

	// Only rows that reported cache counters contribute to the hit rate, so a
	// provider that never reports caching cannot drag a shared figure down.
	cacheReadReported  int64
	cacheBaseReported  int64
	rateOutputTokens   int64
	rateDurationMillis int64
	savings            float64
}

func (a *groupAcc) add(req *Request, savings float64) {
	a.stat.Requests++
	a.stat.Tokens.Input += req.InputTokens
	a.stat.Tokens.Output += req.OutputTokens
	a.stat.Tokens.CacheRead += req.CacheReadTokens
	a.stat.Tokens.CacheWrite += req.CacheWriteTokens
	if req.Subscription {
		a.stat.APIEquivCost += req.CostTotal
	} else {
		a.stat.Cost += req.CostTotal
		a.stat.CostInput += req.CostInput
		a.stat.CostOutput += req.CostOutput
		a.stat.CostCacheRead += req.CostCacheRead
		a.stat.CostCacheWrite += req.CostCacheWrite
	}
	if req.Unpriced {
		a.stat.Unpriced++
	}
	if req.StopReason == stopReasonError {
		a.stat.Errors++
		if req.TimedOut {
			a.stat.Timeouts++
		}
	}
	if req.TTFTMs > 0 {
		a.ttfts = append(a.ttfts, req.TTFTMs)
	}
	if req.DurationMs > 0 {
		a.durs = append(a.durs, req.DurationMs)
		// Errors and calls without a duration cannot be part of a throughput
		// figure: a 30s timeout producing nothing would halve it.
		if req.StopReason != stopReasonError {
			a.rateOutputTokens += req.OutputTokens
			a.rateDurationMillis += req.DurationMs
		}
	}
	if req.CacheReadTokens+req.CacheWriteTokens > 0 {
		a.cacheReadReported += req.CacheReadTokens
		a.cacheBaseReported += req.Tokens().CachedInput()
	}
	a.savings += savings
	if a.stat.FirstSeenAt == 0 || req.Timestamp < a.stat.FirstSeenAt {
		a.stat.FirstSeenAt = req.Timestamp
	}
	if req.Timestamp > a.stat.LastSeenAt {
		a.stat.LastSeenAt = req.Timestamp
	}
}

func (a *groupAcc) finish() Stat {
	stat := a.stat
	if stat.Requests > 0 {
		stat.ErrorRate = float64(stat.Errors) / float64(stat.Requests)
		stat.TimeoutRate = float64(stat.Timeouts) / float64(stat.Requests)
		stat.CostPerTurn = stat.Cost / float64(stat.Requests)
	}
	// Numerator (cost) covers every token class the provider billed, so the
	// denominator must too: cached reads are cheap, not free.
	if all := stat.Tokens.All(); all > 0 {
		stat.CostPer1k = stat.Cost / float64(all) * 1000
		stat.SavedPer1k = a.savings / float64(all) * 1000
	}
	stat.CacheReported = a.cacheBaseReported > 0
	if stat.CacheReported {
		rate := float64(a.cacheReadReported) / float64(a.cacheBaseReported)
		stat.CacheRate = &rate
	}
	if stat.Cost > 0 {
		stat.CacheWriteCostShare = stat.CostCacheWrite / stat.Cost
	}
	stat.CacheSavings = a.savings
	stat.TTFTMsP50 = percentile(a.ttfts, 0.50)
	stat.TTFTMsP90 = percentile(a.ttfts, 0.90)
	stat.DurationMsP50 = percentile(a.durs, 0.50)
	if a.rateDurationMillis > 0 {
		stat.TokensPerSec = float64(a.rateOutputTokens) / (float64(a.rateDurationMillis) / 1000)
	}
	return stat
}

type bucketAcc struct {
	requests int64
	errors   int64
	tokens   Tokens
	cost     float64
	apiEquiv float64
	ttfts    []int64
}

// Overview aggregates the filtered window into one dashboard payload.
func (s *Store) Overview(ctx context.Context, f Filter) (Overview, error) {
	from, to, err := s.effectiveRange(f)
	if err != nil {
		return Overview{}, err
	}
	where, args := buildWhere(Filter{From: from, To: to, Provider: f.Provider, Model: f.Model, Folder: f.Folder})

	rows, err := s.db.QueryContext(ctx, `
SELECT provider, model, api, ts_ms, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
       reasoning_tokens, cost_input, cost_output, cost_cache_read, cost_cache_write, cost_total,
       ttft_ms, duration_ms, stop_reason, timed_out
FROM llm_requests `+where+`
ORDER BY ts_ms ASC`, args...)
	if err != nil {
		return Overview{}, err
	}
	defer rows.Close()

	bucketUnit, bucketSize, bucketOffset := bucketPlan(from, to, f.Bucket, f.TZOffsetMinutes)
	overall := &groupAcc{}
	providers := map[string]*groupAcc{}
	models := map[string]*groupAcc{}
	buckets := map[int64]*bucketAcc{}

	for rows.Next() {
		var (
			req     Request
			timedIn int
		)
		if err := rows.Scan(&req.Provider, &req.Model, &req.API, &req.Timestamp,
			&req.InputTokens, &req.OutputTokens, &req.CacheReadTokens, &req.CacheWriteTokens,
			&req.ReasoningTokens, &req.CostInput, &req.CostOutput, &req.CostCacheRead,
			&req.CostCacheWrite, &req.CostTotal, &req.TTFTMs, &req.DurationMs,
			&req.StopReason, &timedIn); err != nil {
			return Overview{}, err
		}
		req.TimedOut = timedIn != 0
		req.Subscription = IsSubscriptionProvider(req.Provider)
		req.Unpriced = computeUnpriced(req.StopReason, req.Provider, req.CostTotal, req.InputTokens, req.OutputTokens)
		savings := cacheSavings(&req)

		overall.add(&req, savings)
		groupFor(providers, req.Provider).add(&req, savings)
		groupFor(models, req.Provider+"\x00"+req.Model+"\x00"+req.API).add(&req, savings)

		key := bucketKey(req.Timestamp, bucketSize, bucketOffset)
		bucket := buckets[key]
		if bucket == nil {
			bucket = &bucketAcc{}
			buckets[key] = bucket
		}
		bucket.requests++
		bucket.tokens.Input += req.InputTokens
		bucket.tokens.Output += req.OutputTokens
		bucket.tokens.CacheRead += req.CacheReadTokens
		bucket.tokens.CacheWrite += req.CacheWriteTokens
		if req.Subscription {
			bucket.apiEquiv += req.CostTotal
		} else {
			bucket.cost += req.CostTotal
		}
		if req.StopReason == stopReasonError {
			bucket.errors++
		}
		if req.TTFTMs > 0 {
			bucket.ttfts = append(bucket.ttfts, req.TTFTMs)
		}
	}
	if err := rows.Err(); err != nil {
		return Overview{}, err
	}

	overview := Overview{
		From:       from.UnixMilli(),
		To:         to.UnixMilli(),
		Bucket:     bucketUnit,
		Overall:    overall.finish(),
		ByProvider: make([]GroupStat, 0, len(providers)),
		ByModel:    make([]GroupStat, 0, len(models)),
		TimeSeries: make([]BucketStat, 0, len(buckets)),
	}
	for provider, acc := range providers {
		group := GroupStat{
			Provider:     provider,
			Subscription: IsSubscriptionProvider(provider),
			Stat:         acc.finish(),
		}
		if group.Subscription {
			usage, err := s.subscriptionUsage(ctx, provider)
			if err != nil {
				return Overview{}, err
			}
			group.SubscriptionUsage = usage
		}
		overview.ByProvider = append(overview.ByProvider, group)
	}
	for key, acc := range models {
		parts := strings.Split(key, "\x00")
		overview.ByModel = append(overview.ByModel, GroupStat{
			Provider:     parts[0],
			Model:        parts[1],
			API:          parts[2],
			Subscription: IsSubscriptionProvider(parts[0]),
			Stat:         acc.finish(),
		})
	}
	sort.Slice(overview.ByProvider, func(i, j int) bool {
		if overview.ByProvider[i].Cost != overview.ByProvider[j].Cost {
			return overview.ByProvider[i].Cost > overview.ByProvider[j].Cost
		}
		return overview.ByProvider[i].Requests > overview.ByProvider[j].Requests
	})
	sort.Slice(overview.ByModel, func(i, j int) bool {
		if overview.ByModel[i].Cost != overview.ByModel[j].Cost {
			return overview.ByModel[i].Cost > overview.ByModel[j].Cost
		}
		return overview.ByModel[i].Requests > overview.ByModel[j].Requests
	})
	for key, bucket := range buckets {
		overview.TimeSeries = append(overview.TimeSeries, BucketStat{
			Timestamp:    key,
			Requests:     bucket.requests,
			Errors:       bucket.errors,
			Tokens:       bucket.tokens,
			Cost:         bucket.cost,
			APIEquivCost: bucket.apiEquiv,
			TTFTMsP50:    percentile(bucket.ttfts, 0.50),
		})
	}
	sort.Slice(overview.TimeSeries, func(i, j int) bool {
		return overview.TimeSeries[i].Timestamp < overview.TimeSeries[j].Timestamp
	})
	return overview, nil
}

// Requests returns one page of raw records, newest first. The cursor is
// self-describing ("<ts_ms>:<id>") so it keeps working after retention removes
// the row it originally pointed at.
func (s *Store) Requests(ctx context.Context, q RequestQuery) ([]Request, string, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	if err := validateStatus(q.Status); err != nil {
		return nil, "", err
	}
	from, to, err := s.effectiveRange(q.Filter)
	if err != nil {
		return nil, "", err
	}
	where, args := buildWhere(Filter{From: from, To: to, Provider: q.Provider, Model: q.Model, Folder: q.Folder})
	where, args = appendStatusFilter(where, args, q.Status)
	where, args = appendMembersFilter(where, args, q.Members)

	if raw := strings.TrimSpace(q.Cursor); raw != "" {
		cursorTS, cursorID, err := decodeCursor(raw)
		if err != nil {
			return nil, "", err
		}
		where += ` AND (ts_ms < ? OR (ts_ms = ? AND id < ?))`
		args = append(args, cursorTS, cursorTS, cursorID)
	}

	rows, err := s.db.QueryContext(ctx, `SELECT `+selectRequestColumns+` FROM llm_requests `+where+
		` ORDER BY ts_ms DESC, id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	out := make([]Request, 0, limit+1)
	for rows.Next() {
		req, err := scanRequest(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, req)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		last := out[len(out)-1]
		next = encodeCursor(last.Timestamp, last.ID)
	}
	return out, next, nil
}

// RequestByID loads one record.
func (s *Store) RequestByID(ctx context.Context, id string) (*Request, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+selectRequestColumns+` FROM llm_requests WHERE id = ?`, id)
	req, err := scanRequest(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &req, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRequest(scanner rowScanner) (Request, error) {
	var (
		req     Request
		timedIn int
	)
	err := scanner.Scan(&req.ID, &req.SessionFile, &req.Folder, &req.Source, &req.Agent, &req.AgentSessionID,
		&req.Timestamp, &req.CompletedAt,
		&req.Provider, &req.Model, &req.API,
		&req.InputTokens, &req.OutputTokens, &req.CacheReadTokens, &req.CacheWriteTokens, &req.ReasoningTokens,
		&req.CostInput, &req.CostOutput, &req.CostCacheRead, &req.CostCacheWrite, &req.CostTotal,
		&req.TTFTMs, &req.DurationMs, &req.StopReason, &req.ErrorMessage, &timedIn, &req.CredentialID)
	if err != nil {
		return Request{}, err
	}
	req.TimedOut = timedIn != 0
	req.Subscription = IsSubscriptionProvider(req.Provider)
	req.Unpriced = computeUnpriced(req.StopReason, req.Provider, req.CostTotal, req.InputTokens, req.OutputTokens)
	return req, nil
}

func buildWhere(f Filter) (string, []any) {
	clauses := []string{"ts_ms >= ?", "ts_ms < ?"}
	args := []any{f.From.UnixMilli(), f.To.UnixMilli()}
	if provider := strings.TrimSpace(f.Provider); provider != "" {
		clauses = append(clauses, "provider = ?")
		args = append(args, provider)
	}
	if model := strings.TrimSpace(f.Model); model != "" {
		clauses = append(clauses, "model = ?")
		args = append(args, model)
	}
	if folder := strings.TrimSpace(f.Folder); folder != "" {
		clauses = append(clauses, "folder = ?")
		args = append(args, folder)
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func appendMembersFilter(where string, args []any, members []SessionMember) (string, []any) {
	if len(members) == 0 {
		return where, args
	}
	parts := make([]string, 0, len(members))
	for _, m := range members {
		agent := strings.TrimSpace(m.Agent)
		sid := strings.TrimSpace(m.AgentSessionID)
		if sid == "" {
			continue
		}
		if agent == "" {
			parts = append(parts, "agent_session_id = ?")
			args = append(args, sid)
		} else {
			parts = append(parts, "(agent = ? AND agent_session_id = ?)")
			args = append(args, agent, sid)
		}
	}
	if len(parts) == 0 {
		return where + " AND 1 = 0", args
	}
	return where + " AND (" + strings.Join(parts, " OR ") + ")", args
}

func appendStatusFilter(where string, args []any, status string) (string, []any) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "":
		return where, args
	case "ok":
		return where + " AND stop_reason <> ?", append(args, stopReasonError)
	case "error":
		return where + " AND stop_reason = ?", append(args, stopReasonError)
	case "timeout":
		return where + " AND timed_out = 1", args
	case "unpriced":
		return where + " AND cost_total = 0 AND (input_tokens + output_tokens) > 0 AND stop_reason <> 'error' AND LOWER(provider) NOT IN (?, ?)", append(args, providerAntigravity, providerCClaude)
	default:
		return where, args
	}
}

func validateStatus(status string) error {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "ok", "error", "timeout", "unpriced":
		return nil
	default:
		return ErrInvalidStatus
	}
}

func (s *Store) effectiveRange(f Filter) (time.Time, time.Time, error) {
	now := s.now().UTC()
	to := f.To
	if to.IsZero() {
		to = now
	}
	from := f.From
	if from.IsZero() {
		from = to.Add(-7 * 24 * time.Hour)
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, ErrInvalidRange
	}
	return from.UTC(), to.UTC(), nil
}

// bucketPlan aligns buckets to the caller's timezone so a "day" matches the
// local calendar instead of UTC midnight.
func bucketPlan(from, to time.Time, requested string, tzOffsetMinutes int) (string, int64, int64) {
	hourMS := int64(time.Hour / time.Millisecond)
	offset := int64(tzOffsetMinutes) * 60 * 1000
	switch strings.ToLower(strings.TrimSpace(requested)) {
	case "hour":
		return "hour", hourMS, offset
	case "day":
		return "day", 24 * hourMS, offset
	}
	if to.Sub(from) <= 48*time.Hour {
		return "hour", hourMS, offset
	}
	return "day", 24 * hourMS, offset
}

func bucketKey(ts, size, offset int64) int64 {
	if size <= 0 {
		return ts
	}
	shifted := ts + offset
	aligned := shifted - mod(shifted, size)
	return aligned - offset
}

func groupFor(groups map[string]*groupAcc, key string) *groupAcc {
	acc := groups[key]
	if acc == nil {
		acc = &groupAcc{}
		groups[key] = acc
	}
	return acc
}

// cacheSavings estimates what the same traffic would have cost without prompt
// caching, derived from the row's own uncached-input unit price. Subscription
// rows save no money, so they report none.
func cacheSavings(req *Request) float64 {
	if req.Subscription || req.InputTokens <= 0 || req.CostInput <= 0 || req.CacheReadTokens+req.CacheWriteTokens == 0 {
		return 0
	}
	unit := req.CostInput / float64(req.InputTokens)
	noCache := unit*float64(req.Tokens().CachedInput()) + req.CostOutput
	return noCache - req.CostTotal
}

func encodeCursor(ts int64, id string) string {
	return strconv.FormatInt(ts, 10) + ":" + id
}

func decodeCursor(raw string) (int64, string, error) {
	tsPart, id, ok := strings.Cut(raw, ":")
	if !ok || id == "" {
		return 0, "", ErrInvalidCursor
	}
	ts, err := strconv.ParseInt(tsPart, 10, 64)
	if err != nil {
		return 0, "", ErrInvalidCursor
	}
	return ts, id, nil
}

func percentile(values []int64, p float64) int64 {
	if len(values) == 0 {
		return 0
	}
	sorted := make([]int64, len(values))
	copy(sorted, values)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func mod(a, b int64) int64 {
	if b <= 0 {
		return 0
	}
	return a % b
}
