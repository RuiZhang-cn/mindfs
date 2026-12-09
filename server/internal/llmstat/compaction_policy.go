package llmstat

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// defaultReserveTokens mirrors OMP's DEFAULT_RESERVE_TOKENS.
const defaultReserveTokens = 16384

var (
	fixedEntryPattern   = regexp.MustCompile(`^[fF](\d+)$`)
	percentEntryPattern = regexp.MustCompile(`^(\d+(?:\.\d+)?)%$`)
)

// CompactionPolicy is the part of OMP's compaction settings that decides where
// auto-compaction fires, plus the model windows it applies to. It ports the
// trigger rules of OMP's resolveThresholdTokens and compaction.modelThresholds;
// project-level settings and per-agent overrides are not read.
type CompactionPolicy struct {
	Enabled          bool
	ThresholdPercent float64
	ThresholdTokens  int64
	// ReserveTokens is nil when unset, which OMP treats differently from an
	// explicit value on small windows.
	ReserveTokens   *int64
	ModelThresholds map[string]ModelThreshold
	// Windows maps "provider/model" to the context window declared in models.yml.
	Windows map[string]int64
}

// ModelThreshold is one compaction.modelThresholds entry.
type ModelThreshold struct {
	// Text is the entry as written in config.yml, for display.
	Text    string
	Percent float64
	Tokens  int64
	// Fixed marks an "fN" entry: Tokens is the exact trigger instead of the
	// base window the policy scales.
	Fixed bool
}

type ompConfigDocument struct {
	Compaction struct {
		Enabled                *bool          `yaml:"enabled"`
		ThresholdPercent       *float64       `yaml:"thresholdPercent"`
		ThresholdTokens        *float64       `yaml:"thresholdTokens"`
		ReserveTokens          *float64       `yaml:"reserveTokens"`
		ModelThresholds        map[string]any `yaml:"modelThresholds"`
		ModelThresholdsEnabled *bool          `yaml:"modelThresholdsEnabled"`
	} `yaml:"compaction"`
}

// LoadCompactionPolicy reads OMP's config.yml and models.yml. Missing files
// yield OMP's defaults; an unreadable or malformed file is an error so the
// page does not present advice against a policy it could not read.
func LoadCompactionPolicy(configFile, modelsFile string) (CompactionPolicy, error) {
	policy := CompactionPolicy{
		Enabled:          true,
		ThresholdPercent: -1,
		ThresholdTokens:  -1,
		ModelThresholds:  map[string]ModelThreshold{},
		Windows:          map[string]int64{},
	}
	if payload, err := os.ReadFile(configFile); err == nil {
		var doc ompConfigDocument
		if err := yaml.Unmarshal(payload, &doc); err != nil {
			return policy, fmt.Errorf("parse OMP config.yml: %w", err)
		}
		cfg := doc.Compaction
		if cfg.Enabled != nil {
			policy.Enabled = *cfg.Enabled
		}
		if cfg.ThresholdPercent != nil {
			policy.ThresholdPercent = *cfg.ThresholdPercent
		}
		if cfg.ThresholdTokens != nil {
			policy.ThresholdTokens = int64(*cfg.ThresholdTokens)
		}
		if cfg.ReserveTokens != nil {
			reserve := int64(*cfg.ReserveTokens)
			policy.ReserveTokens = &reserve
		}
		if cfg.ModelThresholdsEnabled == nil || *cfg.ModelThresholdsEnabled {
			for key, raw := range cfg.ModelThresholds {
				if entry, ok := parseModelThreshold(raw); ok {
					policy.ModelThresholds[strings.TrimSpace(key)] = entry
				}
			}
		}
	} else if !os.IsNotExist(err) {
		return policy, fmt.Errorf("read OMP config.yml: %w", err)
	}

	if payload, err := os.ReadFile(modelsFile); err == nil {
		var doc modelsMetaDocument
		if err := yaml.Unmarshal(payload, &doc); err != nil {
			return policy, fmt.Errorf("parse OMP models.yml: %w", err)
		}
		for provider, entry := range doc.Providers {
			for _, model := range entry.Models {
				id := strings.TrimSpace(model.ID)
				if id != "" && model.ContextWindow > 0 {
					policy.Windows[strings.TrimSpace(provider)+"/"+id] = model.ContextWindow
				}
			}
		}
	} else if !os.IsNotExist(err) {
		return policy, fmt.Errorf("read OMP models.yml: %w", err)
	}
	return policy, nil
}

// parseModelThreshold accepts the three persisted forms: a token base
// (400000), a fixed trigger ("f400000"), or a percentage ("80%"). OMP rejects
// the whole map on a bad entry; here a bad entry is only skipped.
func parseModelThreshold(raw any) (ModelThreshold, bool) {
	switch value := raw.(type) {
	case int:
		if value > 0 {
			return ModelThreshold{Text: strconv.Itoa(value), Tokens: int64(value)}, true
		}
	case float64:
		if value > 0 && value == math.Trunc(value) {
			return ModelThreshold{Text: strconv.FormatInt(int64(value), 10), Tokens: int64(value)}, true
		}
	case string:
		text := strings.TrimSpace(value)
		if match := fixedEntryPattern.FindStringSubmatch(text); match != nil {
			tokens, err := strconv.ParseInt(match[1], 10, 64)
			if err == nil && tokens > 0 {
				return ModelThreshold{Text: text, Tokens: tokens, Fixed: true}, true
			}
			return ModelThreshold{}, false
		}
		if match := percentEntryPattern.FindStringSubmatch(text); match != nil {
			percent, err := strconv.ParseFloat(match[1], 64)
			if err == nil && percent > 0 && percent <= 100 {
				return ModelThreshold{Text: text, Percent: percent}, true
			}
		}
	}
	return ModelThreshold{}, false
}

// MatchModelThreshold returns the entry governing provider/model: the exact
// key wins, else the longest "*"-terminated prefix.
func (p CompactionPolicy) MatchModelThreshold(provider, model string) (string, ModelThreshold, bool) {
	selector := provider + "/" + model
	if entry, ok := p.ModelThresholds[selector]; ok {
		return selector, entry, true
	}
	bestKey := ""
	var best ModelThreshold
	for key, entry := range p.ModelThresholds {
		if !strings.HasSuffix(key, "*") || !strings.HasPrefix(selector, strings.TrimSuffix(key, "*")) {
			continue
		}
		if len(key) > len(bestKey) {
			bestKey, best = key, entry
		}
	}
	return bestKey, best, bestKey != ""
}

// Trigger is the context size at which OMP auto-compacts provider/model on a
// window of the given size; 0 means it cannot be determined (compaction off,
// or no window and no token setting to fall back on).
func (p CompactionPolicy) Trigger(provider, model string, window int64) int64 {
	if !p.Enabled {
		return 0
	}
	percent, tokens, base := p.ThresholdPercent, p.ThresholdTokens, int64(0)
	if _, entry, ok := p.MatchModelThreshold(provider, model); ok {
		switch {
		case entry.Tokens > 0 && !entry.Fixed:
			tokens, base = -1, entry.Tokens
		case entry.Fixed:
			percent, tokens = -1, entry.Tokens
		default:
			percent, tokens = entry.Percent, -1
		}
	}
	if tokens > 0 {
		if window <= 0 {
			return tokens
		}
		if tokens >= window {
			return p.promptBudget(window)
		}
		return min(window-1, tokens)
	}
	if base > 0 && (window <= 0 || base < window) {
		window = base
	}
	if window <= 0 {
		return 0
	}
	if percent > 0 {
		clamped := math.Min(99, math.Max(1, percent))
		return int64(math.Floor(float64(window) * clamped / 100))
	}
	return p.promptBudget(window)
}

// promptBudget mirrors OMP's promptBudgetTokens: the window less its reserve.
func (p CompactionPolicy) promptBudget(window int64) int64 {
	return max(0, min(window-1, window-p.budgetReserve(window)))
}

// budgetReserve mirrors OMP's resolveBudgetReserveTokens.
func (p CompactionPolicy) budgetReserve(window int64) int64 {
	proportional := max(1, window*15/100)
	floor := int64(defaultReserveTokens)
	if p.ReserveTokens != nil {
		floor = *p.ReserveTokens
	}
	reserve := max(window*15/100, floor)
	defaultImpossible := p.ReserveTokens == nil && reserve >= window-proportional
	if defaultImpossible || reserve >= window {
		return proportional
	}
	return reserve
}
