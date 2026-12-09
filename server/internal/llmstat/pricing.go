package llmstat

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	configpkg "mindfs/server/internal/config"

	"gopkg.in/yaml.v3"
)

// providerPricesFileName is the optional per-user price table overlay. It lives
// next to the other MindFS config.
const providerPricesFileName = "provider-prices.yml"

// ModelPrice is a list price in USD per million tokens.
type ModelPrice struct {
	Input        float64 `yaml:"input"`
	Output       float64 `yaml:"output"`
	CacheRead    float64 `yaml:"cache_read"`
	CacheWrite5m float64 `yaml:"cache_write_5m"`
	CacheWrite1h float64 `yaml:"cache_write_1h"`
}

// modelPriceRule prices every model whose normalized id contains Match.
type modelPriceRule struct {
	Match string `yaml:"match"`
	ModelPrice `yaml:",inline"`
}

// defaultClaudePrices is Anthropic's API list price for the models Claude Code
// runs, most specific match first. claude-opus-5-5 is the rate Claude Code's own
// cost-state reports for that model. Unknown models fall back to the opus-5
// family rate (fallbackClaudePrice).
var defaultClaudePrices = []modelPriceRule{
	{"opus-5-5", ModelPrice{Input: 4, Output: 20, CacheRead: 0.2, CacheWrite5m: 5, CacheWrite1h: 8}},
	{"haiku-5", ModelPrice{Input: 0.1, Output: 0.5, CacheRead: 0.01, CacheWrite5m: 0.125, CacheWrite1h: 0.2}},
	{"opus-4-1", ModelPrice{Input: 15, Output: 75, CacheRead: 1.5, CacheWrite5m: 18.75, CacheWrite1h: 30}},
	{"opus-4-0", ModelPrice{Input: 15, Output: 75, CacheRead: 1.5, CacheWrite5m: 18.75, CacheWrite1h: 30}},
	{"opus-4-2025", ModelPrice{Input: 15, Output: 75, CacheRead: 1.5, CacheWrite5m: 18.75, CacheWrite1h: 30}},
	{"opus", ModelPrice{Input: 5, Output: 25, CacheRead: 0.5, CacheWrite5m: 6.25, CacheWrite1h: 10}},
	{"sonnet", ModelPrice{Input: 3, Output: 15, CacheRead: 0.3, CacheWrite5m: 3.75, CacheWrite1h: 6}},
	{"haiku-3-5", ModelPrice{Input: 0.8, Output: 4, CacheRead: 0.08, CacheWrite5m: 1, CacheWrite1h: 1.6}},
	{"haiku", ModelPrice{Input: 1, Output: 5, CacheRead: 0.1, CacheWrite5m: 1.25, CacheWrite1h: 2}},
}

var fallbackClaudePrice = ModelPrice{Input: 5, Output: 25, CacheRead: 0.5, CacheWrite5m: 6.25, CacheWrite1h: 10}

// providerPricesDocument is the shape of provider-prices.yml:
//
//	models:
//	  - match: opus-5-5      # substring of the model id ("." reads as "-")
//	    input: 4             # USD per 1M tokens
//	    output: 20
//	    cache_read: 0.2      # default 0.1 x input
//	    cache_write_5m: 5    # default 1.25 x input
//	    cache_write_1h: 8    # default 2 x input
//
// Override rules are tried before the built-in table.
type providerPricesDocument struct {
	Models []modelPriceRule `yaml:"models"`
}

// PriceTable resolves API-equivalent prices for Claude models.
type PriceTable struct {
	rules []modelPriceRule
}

// DefaultPriceTable is the built-in table without any user override.
func DefaultPriceTable() PriceTable {
	return PriceTable{rules: defaultClaudePrices}
}

// LoadPriceTable applies the optional override file at path on top of the
// built-in table. A missing or unparsable file degrades to the defaults.
func LoadPriceTable(path string) PriceTable {
	table := DefaultPriceTable()
	if strings.TrimSpace(path) == "" {
		return table
	}
	payload, err := os.ReadFile(path)
	if err != nil {
		return table
	}
	var doc providerPricesDocument
	if err := yaml.Unmarshal(payload, &doc); err != nil {
		log.Printf("[llmstat] ignoring provider prices %s: %v", path, err)
		return table
	}
	overrides := make([]modelPriceRule, 0, len(doc.Models)+len(table.rules))
	for _, rule := range doc.Models {
		rule.Match = normalizeModelID(rule.Match)
		if rule.Match == "" || rule.Input <= 0 {
			continue
		}
		if rule.CacheRead <= 0 {
			rule.CacheRead = rule.Input * 0.1
		}
		if rule.CacheWrite5m <= 0 {
			rule.CacheWrite5m = rule.Input * 1.25
		}
		if rule.CacheWrite1h <= 0 {
			rule.CacheWrite1h = rule.Input * 2
		}
		overrides = append(overrides, rule)
	}
	table.rules = append(overrides, table.rules...)
	return table
}

// providerPricesPath resolves the override file in the MindFS config directory.
func providerPricesPath() string {
	dir, err := configpkg.MindFSConfigDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return ""
	}
	return filepath.Join(dir, providerPricesFileName)
}

// PriceFor returns the first rule matching model, or the opus-5 family rate.
func (t PriceTable) PriceFor(model string) ModelPrice {
	id := normalizeModelID(model)
	for _, rule := range t.rules {
		if strings.Contains(id, rule.Match) {
			return rule.ModelPrice
		}
	}
	return fallbackClaudePrice
}

// ApplyAPIEquivalentCost fills the cost columns of req with what its tokens
// would cost at list price. Cache writes without a 5m/1h split count as 5m,
// the API default TTL.
func (t PriceTable) ApplyAPIEquivalentCost(req *Request, write5m, write1h int64) {
	price := t.PriceFor(req.Model)
	if write5m+write1h == 0 {
		write5m = req.CacheWriteTokens
	}
	const perToken = 1e-6
	req.CostInput = float64(req.InputTokens) * price.Input * perToken
	req.CostOutput = float64(req.OutputTokens) * price.Output * perToken
	req.CostCacheRead = float64(req.CacheReadTokens) * price.CacheRead * perToken
	req.CostCacheWrite = (float64(write5m)*price.CacheWrite5m + float64(write1h)*price.CacheWrite1h) * perToken
	req.CostTotal = req.CostInput + req.CostOutput + req.CostCacheRead + req.CostCacheWrite
}

func normalizeModelID(model string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(model)), ".", "-")
}
