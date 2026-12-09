package llmstat

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	configpkg "mindfs/server/internal/config"

	"gopkg.in/yaml.v3"
)

// providerMetaFileName is the optional per-user overlay for display names,
// site links, price groups, and notes. It lives next to the other MindFS config.
const providerMetaFileName = "provider-meta.yml"

// ProviderMeta is the dashboard-facing description of one upstream provider.
// The JSON keys are the shape the usage page reads.
type ProviderMeta struct {
	Name         string   `json:"name"`
	SiteURL      string   `json:"site_url"`
	Group        string   `json:"group"`
	Note         string   `json:"note"`
	API          string   `json:"api"`
	BaseURL      string   `json:"base_url"`
	HasKey       bool     `json:"has_key"`
	Subscription bool     `json:"subscription,omitempty"`
	MonthlyCost  float64  `json:"monthly_cost,omitempty"`
	Models       []string `json:"models"`
}

// modelsMetaDocument is the subset of OMP's models.yml this package needs.
type modelsMetaDocument struct {
	Providers map[string]modelsMetaProvider `yaml:"providers"`
}

type modelsMetaProvider struct {
	BaseURL  string `yaml:"baseUrl"`
	APIKey   string `yaml:"apiKey"`
	API      string `yaml:"api"`
	Disabled bool   `yaml:"disabled"`
	Enabled  *bool  `yaml:"enabled"`
	Models   []struct {
		ID            string `yaml:"id"`
		Name          string `yaml:"name"`
		ContextWindow int64  `yaml:"contextWindow"`
	} `yaml:"models"`
}

// providerMetaOverride is one entry of the optional override file.
// MonthlyCost replaces a subscription provider's monthly fee.
type providerMetaOverride struct {
	Name        string  `yaml:"name"`
	Site        string  `yaml:"site"`
	Group       string  `yaml:"group"`
	Note        string  `yaml:"note"`
	MonthlyCost float64 `yaml:"monthly_cost"`
}

// LoadProviderMeta reads OMP's models.yml and applies the optional override
// file from the MindFS config directory.
func LoadProviderMeta(modelsFile string) (map[string]ProviderMeta, error) {
	return LoadProviderMetaAt(modelsFile, providerMetaOverridePath())
}

// LoadProviderMetaAt is LoadProviderMeta with both paths injected so tests can
// avoid the real home directory. A missing override file, or one that does not
// parse, degrades to the models.yml values without failing the call.
func LoadProviderMetaAt(modelsFile, metaFile string) (map[string]ProviderMeta, error) {
	meta := map[string]ProviderMeta{}
	payload, err := os.ReadFile(modelsFile)
	if err != nil {
		if os.IsNotExist(err) {
			return meta, nil
		}
		return nil, fmt.Errorf("read OMP models.yml: %w", err)
	}
	var doc modelsMetaDocument
	if err := yaml.Unmarshal(payload, &doc); err != nil {
		return nil, fmt.Errorf("parse OMP models.yml: %w", err)
	}
	for rawName, entry := range doc.Providers {
		name := strings.TrimSpace(rawName)
		if name == "" || entry.Disabled || (entry.Enabled != nil && !*entry.Enabled) {
			continue
		}
		baseURL := strings.TrimSpace(entry.BaseURL)
		provider := ProviderMeta{
			Name:    name,
			SiteURL: siteURLFromBase(baseURL),
			API:     strings.TrimSpace(entry.API),
			BaseURL: baseURL,
			HasKey:  strings.TrimSpace(entry.APIKey) != "",
			Models:  make([]string, 0, len(entry.Models)),
		}
		for _, model := range entry.Models {
			id := strings.TrimSpace(model.ID)
			if id == "" {
				id = strings.TrimSpace(model.Name)
			}
			if id == "" {
				continue
			}
			provider.Models = append(provider.Models, id)
		}
		meta[name] = provider
	}
	applyProviderMetaOverrides(meta, metaFile)
	return meta, nil
}

// Providers lists every provider that appears in stored requests, so a gateway
// removed from models.yml still shows up in the dashboard.
func (s *Store) Providers(ctx context.Context) ([]string, error) {
	providers := []string{}
	if s == nil || s.db == nil {
		return providers, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT provider FROM llm_requests WHERE provider <> '' ORDER BY provider`)
	if err != nil {
		return nil, fmt.Errorf("query providers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var provider string
		if err := rows.Scan(&provider); err != nil {
			return nil, fmt.Errorf("scan provider: %w", err)
		}
		if provider = strings.TrimSpace(provider); provider != "" {
			providers = append(providers, provider)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate providers: %w", err)
	}
	return providers, nil
}

// providerMonthlyCostOverride returns monthly_cost for provider from the
// override file, or 0 when the file or entry is absent.
func providerMonthlyCostOverride(metaFile, provider string) float64 {
	overrides := loadProviderMetaOverrides(metaFile)
	for rawName, override := range overrides {
		if strings.EqualFold(strings.TrimSpace(rawName), strings.TrimSpace(provider)) {
			return override.MonthlyCost
		}
	}
	return 0
}

func loadProviderMetaOverrides(metaFile string) map[string]providerMetaOverride {
	if strings.TrimSpace(metaFile) == "" {
		return nil
	}
	payload, err := os.ReadFile(metaFile)
	if err != nil {
		return nil
	}
	var overrides map[string]providerMetaOverride
	if err := yaml.Unmarshal(payload, &overrides); err != nil {
		log.Printf("[llmstat] ignoring provider meta overrides: %v", err)
		return nil
	}
	return overrides
}

func applyProviderMetaOverrides(meta map[string]ProviderMeta, metaFile string) {
	for rawName, override := range loadProviderMetaOverrides(metaFile) {
		name := strings.TrimSpace(rawName)
		provider, ok := meta[name]
		if !ok {
			continue
		}
		if value := strings.TrimSpace(override.Name); value != "" {
			provider.Name = value
		}
		if value := strings.TrimSpace(override.Site); value != "" {
			provider.SiteURL = value
		}
		if value := strings.TrimSpace(override.Group); value != "" {
			provider.Group = value
		}
		if value := strings.TrimSpace(override.Note); value != "" {
			provider.Note = value
		}
		if override.MonthlyCost > 0 {
			provider.MonthlyCost = override.MonthlyCost
		}
		meta[name] = provider
	}
}

// providerMetaOverridePath resolves ~/.config/mindfs/provider-meta.yml. A blank
// result simply skips the overlay.
func providerMetaOverridePath() string {
	dir, err := configpkg.MindFSConfigDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return ""
	}
	return filepath.Join(dir, providerMetaFileName)
}

// siteURLFromBase keeps the origin of an API base URL, which is what a gateway
// dashboard link is built from.
func siteURLFromBase(baseURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}
