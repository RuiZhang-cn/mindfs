package llmstat

import (
	"context"
	"fmt"
	"math"
	"sort"
)

// The advice replays every conversation of the window under a candidate
// trigger T. Each conversation (one model inside one session file) keeps its
// real call count, starting context, and growth per call; compactions already
// in history are removed from its path, so the replay sees how large it would
// have grown. When the context reaches T it compacts to L0 = residual + reread
// and grows again.
//
// A call costs its cached prefix at the cache-read weight plus the new tokens
// at the write weight. A compaction costs one more read of T (the summary call)
// plus writing L0 uncached. Costs are uncached-input-token equivalents priced
// from the model's own billed rates. A low T compacts often; a high T pays for
// a long cached prefix on every call; a conversation that never reaches T is
// unaffected. Output tokens do not depend on T and are left out, and so is any
// effect on how well the agent works after a compaction.
const (
	adviceMinRequests     = 30
	adviceMinGrowthCalls  = 20
	adviceMinSamples      = 3
	adviceRereadCalls     = 10
	adviceMinCycleCalls   = 5
	adviceRound           = 1000
	adviceCurvePoints     = 48
	adviceUnpricedReadW   = 0.1
	adviceMaxScanSteps    = 400
	adviceSuggestedPrefix = "f"
	// adviceMinSaving is the smallest saving worth a config change: the model
	// is an estimate, and a flat curve otherwise flips the suggestion around
	// on noise.
	adviceMinSaving = 0.02
)

// CompactionAdvice is the per-model threshold recommendation for one window.
type CompactionAdvice struct {
	From   int64                   `json:"from"`
	To     int64                   `json:"to"`
	Models []CompactionModelAdvice `json:"models"`
}

// CompactionModelAdvice describes one provider/model.
type CompactionModelAdvice struct {
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	Requests      int64  `json:"requests"`
	Conversations int    `json:"conversations"`
	Compactions   int    `json:"compactions"`
	// ObservedTrigger is the median context size at which compactions fired.
	ObservedTrigger int64 `json:"observed_trigger"`

	GrowthPerCall  float64 `json:"growth_per_call"`
	ResidualTokens int64   `json:"residual_tokens"`
	RereadTokens   int64   `json:"reread_tokens"`
	// EstimatePooled means residual/reread came from every model's compactions
	// because this one had too few of its own.
	EstimatePooled bool `json:"estimate_pooled"`

	// ContextWindow is the models.yml window; 0 means unknown, and the search
	// then stops at the largest context seen in history (MaxContext).
	ContextWindow int64 `json:"context_window"`
	MaxContext    int64 `json:"max_context"`
	UpperBound    int64 `json:"upper_bound"`

	ConfigKey   string `json:"config_key,omitempty"`
	ConfigValue string `json:"config_value,omitempty"`
	// CurrentTrigger is where the configured policy fires; when it cannot be
	// resolved the observed median stands in and CurrentObserved is set.
	CurrentTrigger  int64 `json:"current_trigger"`
	CurrentObserved bool  `json:"current_observed,omitempty"`

	BestTrigger    int64  `json:"best_trigger"`
	SuggestedEntry string `json:"suggested_entry"`

	CurrentCostPerCall float64 `json:"current_cost_per_call"`
	BestCostPerCall    float64 `json:"best_cost_per_call"`
	SavingRatio        float64 `json:"saving_ratio"`
	// PeriodSavedTokens is what the window's conversations would have saved
	// at the best trigger, in uncached-input-token equivalents;
	// PeriodSavedCost prices it and stays null for an unpriced model.
	PeriodSavedTokens float64  `json:"period_saved_tokens"`
	PeriodSavedCost   *float64 `json:"period_saved_cost"`

	Priced      bool    `json:"priced"`
	ReadWeight  float64 `json:"read_weight"`
	WriteWeight float64 `json:"write_weight"`

	Curve []CompactionCurvePoint `json:"curve"`
}

// CompactionCurvePoint is the cost of one trigger relative to the best one:
// 0.25 means 25% more.
type CompactionCurvePoint struct {
	Trigger  int64   `json:"trigger"`
	Overhead float64 `json:"overhead"`
}

// conversation is one model's calls inside one session file with history's
// compactions taken out: the path it would follow if never compacted.
type conversation struct {
	calls       int64
	start       int64
	growthSum   int64
	growthCalls int64
}

type adviceAcc struct {
	provider, model string
	requests        int64
	compactions     int
	befores         []int64
	residuals       []int64
	rereadRaw       []int64
	growthSum       int64
	growthCalls     int64
	maxContext      int64
	conversations   []conversation
	tokens          Tokens
	costInput       float64
	costCacheRead   float64
	costCacheWrite  float64
}

type adviceRow struct {
	file    string
	ts      int64
	key     string
	context int64
	isCut   bool
	before  int64
}

// rereadTracker follows the calls right after a compaction to see how much
// faster than usual the context refills.
type rereadTracker struct {
	key   string
	first int64
	calls int
}

// CompactionAdvice analyses the window's conversations and recommends a
// compaction trigger per model. Provider/model/folder filters are ignored on
// purpose: dropping rows would splice unrelated calls into one growth run.
func (s *Store) CompactionAdvice(ctx context.Context, f Filter, policy CompactionPolicy) (CompactionAdvice, error) {
	from, to, err := s.effectiveRange(f)
	if err != nil {
		return CompactionAdvice{}, err
	}
	rows, accs, err := s.loadAdviceRows(ctx, from.UnixMilli(), to.UnixMilli())
	if err != nil {
		return CompactionAdvice{}, err
	}
	replayAdviceRows(rows, accs)

	growth := map[string]float64{}
	for key, acc := range accs {
		if acc.growthCalls >= adviceMinGrowthCalls && acc.growthSum > 0 {
			growth[key] = float64(acc.growthSum) / float64(acc.growthCalls)
		}
	}
	var pooledResiduals, pooledRereads []int64
	for key, acc := range accs {
		pooledResiduals = append(pooledResiduals, acc.residuals...)
		if g, ok := growth[key]; ok {
			pooledRereads = append(pooledRereads, rereadExcess(acc.rereadRaw, g)...)
		}
	}

	result := CompactionAdvice{From: from.UnixMilli(), To: to.UnixMilli(), Models: []CompactionModelAdvice{}}
	for key, acc := range accs {
		g, ok := growth[key]
		if !ok || acc.requests < adviceMinRequests {
			continue
		}
		if advice, ok := adviseModel(acc, g, policy, pooledResiduals, pooledRereads); ok {
			result.Models = append(result.Models, advice)
		}
	}
	sort.Slice(result.Models, func(i, j int) bool {
		if result.Models[i].Requests != result.Models[j].Requests {
			return result.Models[i].Requests > result.Models[j].Requests
		}
		return result.Models[i].Provider+"/"+result.Models[i].Model < result.Models[j].Provider+"/"+result.Models[j].Model
	})
	return result, nil
}

// loadAdviceRows returns successful conversation calls and compactions in file
// then time order. model_usage rows are side jobs outside the conversation.
func (s *Store) loadAdviceRows(ctx context.Context, fromMS, toMS int64) ([]adviceRow, map[string]*adviceAcc, error) {
	accs := map[string]*adviceAcc{}
	var rows []adviceRow

	requestRows, err := s.db.QueryContext(ctx, `
SELECT session_file, ts_ms, provider, model, input_tokens, cache_read_tokens, cache_write_tokens,
       cost_input, cost_cache_read, cost_cache_write
FROM llm_requests
WHERE ts_ms >= ? AND ts_ms < ? AND stop_reason <> ? AND source = ?`, fromMS, toMS, stopReasonError, sourceMessage)
	if err != nil {
		return nil, nil, err
	}
	for requestRows.Next() {
		var (
			row                                      adviceRow
			provider, model                          string
			input, cacheRead, cacheWrite             int64
			costInput, costCacheRead, costCacheWrite float64
		)
		if err := requestRows.Scan(&row.file, &row.ts, &provider, &model, &input, &cacheRead, &cacheWrite,
			&costInput, &costCacheRead, &costCacheWrite); err != nil {
			requestRows.Close()
			return nil, nil, err
		}
		row.context = input + cacheRead + cacheWrite
		if row.context <= 0 {
			continue
		}
		row.key = provider + "/" + model
		acc := accs[row.key]
		if acc == nil {
			acc = &adviceAcc{provider: provider, model: model}
			accs[row.key] = acc
		}
		acc.requests++
		acc.maxContext = max(acc.maxContext, row.context)
		acc.tokens.Input += input
		acc.tokens.CacheRead += cacheRead
		acc.tokens.CacheWrite += cacheWrite
		acc.costInput += costInput
		acc.costCacheRead += costCacheRead
		acc.costCacheWrite += costCacheWrite
		rows = append(rows, row)
	}
	if err := requestRows.Err(); err != nil {
		requestRows.Close()
		return nil, nil, err
	}
	requestRows.Close()

	cutRows, err := s.db.QueryContext(ctx, `
SELECT session_file, ts_ms, tokens_before FROM llm_compactions WHERE ts_ms >= ? AND ts_ms < ?`, fromMS, toMS)
	if err != nil {
		return nil, nil, err
	}
	defer cutRows.Close()
	for cutRows.Next() {
		row := adviceRow{isCut: true}
		if err := cutRows.Scan(&row.file, &row.ts, &row.before); err != nil {
			return nil, nil, err
		}
		rows = append(rows, row)
	}
	if err := cutRows.Err(); err != nil {
		return nil, nil, err
	}

	// A compaction is written before the call that runs on the compacted
	// context, so on a timestamp tie the compaction goes first.
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].file != rows[j].file {
			return rows[i].file < rows[j].file
		}
		if rows[i].ts != rows[j].ts {
			return rows[i].ts < rows[j].ts
		}
		return rows[i].isCut && !rows[j].isCut
	})
	return rows, accs, nil
}

// replayAdviceRows walks each session in order and fills the per-model growth,
// residual, reread, and conversation samples.
func replayAdviceRows(rows []adviceRow, accs map[string]*adviceAcc) {
	var (
		file              string
		segKey            string
		segFirst, segLast int64
		segCalls          int64
		lastKey           string
		pendingCut        bool
		tracker           *rereadTracker
		convs             = map[string]*conversation{}
	)
	closeSegment := func() {
		if segCalls >= 2 {
			grown, calls := segLast-segFirst, segCalls-1
			accs[segKey].growthSum += grown
			accs[segKey].growthCalls += calls
			convs[segKey].growthSum += grown
			convs[segKey].growthCalls += calls
		}
		segKey, segCalls = "", 0
	}
	closeFile := func() {
		closeSegment()
		for key, conv := range convs {
			accs[key].conversations = append(accs[key].conversations, *conv)
		}
		clear(convs)
	}
	for _, row := range rows {
		if row.file != file {
			closeFile()
			file, lastKey, pendingCut, tracker = row.file, "", false, nil
		}
		if row.isCut {
			closeSegment()
			tracker = nil
			pendingCut = true
			if acc := accs[lastKey]; acc != nil {
				acc.compactions++
				acc.befores = append(acc.befores, row.before)
			}
			continue
		}
		acc := accs[row.key]
		conv := convs[row.key]
		if conv == nil {
			conv = &conversation{start: row.context}
			convs[row.key] = conv
		}
		conv.calls++
		if segKey != row.key {
			closeSegment()
			segKey, segFirst, segCalls = row.key, row.context, 0
		}
		segCalls++
		segLast = row.context

		switch {
		case pendingCut:
			acc.residuals = append(acc.residuals, row.context)
			tracker = &rereadTracker{key: row.key, first: row.context}
			pendingCut = false
		case tracker != nil && tracker.key != row.key:
			tracker = nil
		case tracker != nil:
			tracker.calls++
			if tracker.calls == adviceRereadCalls {
				acc.rereadRaw = append(acc.rereadRaw, row.context-tracker.first)
				tracker = nil
			}
		}
		lastKey = row.key
	}
	closeFile()
}

// rereadExcess is the growth over the first calls after a compaction beyond
// what the model's normal growth explains: dropped content read back in.
func rereadExcess(raw []int64, growth float64) []int64 {
	out := make([]int64, 0, len(raw))
	expected := int64(math.Round(growth * adviceRereadCalls))
	for _, value := range raw {
		out = append(out, value-expected)
	}
	return out
}

func adviseModel(acc *adviceAcc, g float64, policy CompactionPolicy, pooledResiduals, pooledRereads []int64) (CompactionModelAdvice, bool) {
	advice := CompactionModelAdvice{
		Provider:      acc.provider,
		Model:         acc.model,
		Requests:      acc.requests,
		Conversations: len(acc.conversations),
		Compactions:   acc.compactions,
		GrowthPerCall: g,
		MaxContext:    acc.maxContext,
		ContextWindow: policy.Windows[acc.provider+"/"+acc.model],
	}
	if len(acc.befores) > 0 {
		advice.ObservedTrigger = percentile(acc.befores, 0.5)
	}

	ownRereads := rereadExcess(acc.rereadRaw, g)
	switch {
	case len(acc.residuals) >= adviceMinSamples:
		advice.ResidualTokens = percentile(acc.residuals, 0.5)
	case len(pooledResiduals) >= adviceMinSamples:
		advice.ResidualTokens = percentile(pooledResiduals, 0.5)
		advice.EstimatePooled = true
	default:
		return advice, false
	}
	switch {
	case len(ownRereads) >= adviceMinSamples:
		advice.RereadTokens = max(0, percentile(ownRereads, 0.5))
	case len(pooledRereads) >= adviceMinSamples:
		advice.RereadTokens = max(0, percentile(pooledRereads, 0.5))
		advice.EstimatePooled = true
	}

	advice.Priced, advice.ReadWeight, advice.WriteWeight = adviceWeights(acc)
	replay := replayModel{
		conversations: acc.conversations,
		growth:        g,
		base:          float64(advice.ResidualTokens + advice.RereadTokens),
		readW:         advice.ReadWeight,
		writeW:        advice.WriteWeight,
	}

	if advice.ContextWindow > 0 {
		advice.UpperBound = policy.promptBudget(advice.ContextWindow)
	} else {
		advice.UpperBound = acc.maxContext
	}
	if key, entry, ok := policy.MatchModelThreshold(acc.provider, acc.model); ok {
		advice.ConfigKey, advice.ConfigValue = key, entry.Text
	}
	advice.CurrentTrigger = policy.Trigger(acc.provider, acc.model, advice.ContextWindow)
	if advice.CurrentTrigger <= 0 && advice.ObservedTrigger > 0 {
		advice.CurrentTrigger, advice.CurrentObserved = advice.ObservedTrigger, true
	}

	lower := roundUp(int64(replay.base+adviceMinCycleCalls*g), adviceRound)
	upper := advice.UpperBound / adviceRound * adviceRound
	if lower >= upper {
		return advice, false
	}
	step := max(int64(adviceRound), roundUp((upper-lower)/adviceMaxScanSteps, adviceRound))
	best, bestCost := lower, math.Inf(1)
	for trigger := lower; trigger <= upper; trigger += step {
		if cost := replay.total(float64(trigger)); cost < bestCost {
			best, bestCost = trigger, cost
		}
	}
	if advice.CurrentTrigger > 0 {
		current := replay.total(float64(advice.CurrentTrigger))
		advice.CurrentCostPerCall = current / float64(acc.requests)
		if current > bestCost && 1-bestCost/current >= adviceMinSaving {
			advice.SavingRatio = 1 - bestCost/current
			advice.PeriodSavedTokens = current - bestCost
		} else {
			// Either the current trigger is cheapest (it may sit above the
			// scanned range when the window is unknown) or the gain is noise:
			// the advice is to keep it, with no entry to write.
			best, bestCost = advice.CurrentTrigger, current
		}
		if advice.Priced {
			saved := advice.PeriodSavedTokens * acc.costInput / float64(acc.tokens.Input)
			advice.PeriodSavedCost = &saved
		}
	}
	advice.BestTrigger = best
	advice.BestCostPerCall = bestCost / float64(acc.requests)
	if best != advice.CurrentTrigger {
		advice.SuggestedEntry = fmt.Sprintf("%s%d", adviceSuggestedPrefix, best)
	}

	// A kept current trigger can be up to adviceMinSaving above the scanned
	// minimum; that difference is noise, so the curve floors at zero.
	advice.Curve = make([]CompactionCurvePoint, 0, adviceCurvePoints)
	for i := range adviceCurvePoints {
		trigger := lower + (upper-lower)*int64(i)/int64(adviceCurvePoints-1)
		advice.Curve = append(advice.Curve, CompactionCurvePoint{
			Trigger:  trigger,
			Overhead: max(0, replay.total(float64(trigger))/bestCost-1),
		})
	}
	return advice, true
}

// adviceWeights prices cache reads and writes relative to uncached input from
// the model's own billed costs. Unpriced models fall back to a typical 10%
// cache-read rate when they report caching at all.
func adviceWeights(acc *adviceAcc) (bool, float64, float64) {
	if acc.tokens.Input <= 0 || acc.costInput <= 0 {
		if acc.tokens.CacheRead > 0 {
			return false, adviceUnpricedReadW, 1
		}
		return false, 1, 1
	}
	inputPrice := acc.costInput / float64(acc.tokens.Input)
	read, write := 1.0, 1.0
	if acc.tokens.CacheRead > 0 {
		read = acc.costCacheRead / float64(acc.tokens.CacheRead) / inputPrice
	}
	if acc.tokens.CacheWrite > 0 && acc.costCacheWrite > 0 {
		write = acc.costCacheWrite / float64(acc.tokens.CacheWrite) / inputPrice
	}
	return true, read, write
}

// replayModel prices one model's conversations under a trigger.
type replayModel struct {
	conversations []conversation
	growth, base  float64
	readW, writeW float64
}

// total is the summed input-side cost of every conversation at trigger.
func (m replayModel) total(trigger float64) float64 {
	var sum float64
	for _, conv := range m.conversations {
		sum += m.conversation(conv, trigger)
	}
	return sum
}

// conversation replays one conversation: runs of calls whose context grows
// linearly until it reaches trigger, each followed by a compaction.
func (m replayModel) conversation(conv conversation, trigger float64) float64 {
	growth := m.growth
	if conv.growthCalls > 0 {
		growth = math.Max(0, float64(conv.growthSum)/float64(conv.growthCalls))
	}
	remaining := float64(conv.calls)
	size := float64(conv.start)
	var cost float64
	for remaining > 0 {
		run := remaining
		if size >= trigger {
			run = 1
		} else if growth > 0 {
			run = math.Min(remaining, math.Max(1, math.Ceil((trigger-size)/growth)))
		}
		// Calls see size, size+g, ...: an arithmetic series.
		cost += m.readW*(run*size+growth*run*(run-1)/2) + m.writeW*growth*run
		remaining -= run
		if remaining <= 0 {
			break
		}
		cost += m.readW*trigger + m.writeW*m.base
		size = m.base
	}
	return cost
}

func roundUp(value, unit int64) int64 {
	if value <= 0 {
		return 0
	}
	return (value + unit - 1) / unit * unit
}
