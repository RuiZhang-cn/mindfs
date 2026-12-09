package llmstat

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
)

const metaTestModels = `providers:
  nexav:
    baseUrl: https://www.nexavlinks.com/v1
    apiKey: sk-test
    api: openai-completions
    models:
      - id: deepseek-v4.1-flash
        name: DeepSeek V4.1 Flash
      - id: gpt-6.1-sol
  hualong:
    baseUrl: https://api-fast.hualong.online
    apiKey: ""
    api: anthropic-messages
    models:
      - id: claude-opus-5-5
  nosite:
    api: openai-completions
    models: []
  retired:
    baseUrl: https://retired.example.com/v1
    apiKey: sk-old
    disabled: true
    models:
      - id: legacy-model
  disabled:
    baseUrl: https://disabled.example.com/v1
    apiKey: sk-off
    enabled: false
    models:
      - id: off-model
`

func metaTestFiles(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	modelsFile := filepath.Join(dir, "models.yml")
	writeFile(t, modelsFile, metaTestModels)
	return modelsFile, filepath.Join(dir, "provider-meta.yml")
}

func TestLoadProviderMetaAtIncludesConfiguredProviders(t *testing.T) {
	modelsFile, metaFile := metaTestFiles(t)

	metas, err := LoadProviderMetaAt(modelsFile, metaFile)
	if err != nil {
		t.Fatalf("LoadProviderMetaAt: %v", err)
	}
	if len(metas) != 3 {
		t.Fatalf("got %d providers, want 3: %v", len(metas), metas)
	}
	nexav, ok := metas["nexav"]
	if !ok {
		t.Fatal("nexav missing")
	}
	if nexav.Name != "nexav" {
		t.Errorf("name = %q, want %q", nexav.Name, "nexav")
	}
	if nexav.SiteURL != "https://www.nexavlinks.com" {
		t.Errorf("site_url = %q", nexav.SiteURL)
	}
	if nexav.API != "openai-completions" {
		t.Errorf("api = %q", nexav.API)
	}
	if nexav.BaseURL != "https://www.nexavlinks.com/v1" {
		t.Errorf("base_url = %q", nexav.BaseURL)
	}
	if !nexav.HasKey {
		t.Error("has_key = false, want true")
	}
	if want := []string{"deepseek-v4.1-flash", "gpt-6.1-sol"}; !reflect.DeepEqual(nexav.Models, want) {
		t.Errorf("models = %v, want %v", nexav.Models, want)
	}

	hualong, ok := metas["hualong"]
	if !ok {
		t.Fatal("hualong missing")
	}
	if hualong.HasKey {
		t.Error("hualong has_key = true, want false")
	}
	if !reflect.DeepEqual(hualong.Models, []string{"claude-opus-5-5"}) {
		t.Errorf("hualong models = %v", hualong.Models)
	}

	nosite, ok := metas["nosite"]
	if !ok {
		t.Fatal("nosite missing")
	}
	if nosite.SiteURL != "" || nosite.BaseURL != "" {
		t.Errorf("nosite urls = %q/%q, want empty", nosite.SiteURL, nosite.BaseURL)
	}
	if nosite.Models == nil || len(nosite.Models) != 0 {
		t.Errorf("nosite models = %#v, want empty non-nil", nosite.Models)
	}

	for _, name := range []string{"retired", "disabled"} {
		if _, ok := metas[name]; ok {
			t.Errorf("%s should be skipped", name)
		}
	}
}

func TestLoadProviderMetaAtAppliesOverrides(t *testing.T) {
	modelsFile, metaFile := metaTestFiles(t)
	writeFile(t, metaFile, `nexav:
  name: NexaVlinks
  site: https://www.nexavlinks.com/console
  group: "#29 恒峰价"
  note: role:smol
unknown:
  name: Nobody
`)

	metas, err := LoadProviderMetaAt(modelsFile, metaFile)
	if err != nil {
		t.Fatalf("LoadProviderMetaAt: %v", err)
	}
	nexav := metas["nexav"]
	if nexav.Name != "NexaVlinks" {
		t.Errorf("name = %q, want NexaVlinks", nexav.Name)
	}
	if nexav.SiteURL != "https://www.nexavlinks.com/console" {
		t.Errorf("site_url = %q", nexav.SiteURL)
	}
	if nexav.Group != "#29 恒峰价" {
		t.Errorf("group = %q", nexav.Group)
	}
	if nexav.Note != "role:smol" {
		t.Errorf("note = %q", nexav.Note)
	}
	if want := []string{"deepseek-v4.1-flash", "gpt-6.1-sol"}; !reflect.DeepEqual(nexav.Models, want) {
		t.Errorf("models = %v, want %v", nexav.Models, want)
	}
	if _, ok := metas["unknown"]; ok {
		t.Error("override for an unknown provider must not create an entry")
	}
	if hualong := metas["hualong"]; hualong.Name != "hualong" {
		t.Errorf("hualong name = %q, want untouched", hualong.Name)
	}
}

func TestLoadProviderMetaAtWithoutOverrideFile(t *testing.T) {
	modelsFile, metaFile := metaTestFiles(t)

	metas, err := LoadProviderMetaAt(modelsFile, metaFile)
	if err != nil {
		t.Fatalf("LoadProviderMetaAt: %v", err)
	}
	nexav := metas["nexav"]
	if nexav.Name != "nexav" || nexav.SiteURL != "https://www.nexavlinks.com" {
		t.Errorf("missing override file changed the base values: %+v", nexav)
	}
	if nexav.Group != "" || nexav.Note != "" {
		t.Errorf("group/note = %q/%q, want empty", nexav.Group, nexav.Note)
	}
}

func TestLoadProviderMetaAtIgnoresBrokenOverrideFile(t *testing.T) {
	modelsFile, metaFile := metaTestFiles(t)
	writeFile(t, metaFile, "nexav: [unclosed\n  group: broken\n")

	metas, err := LoadProviderMetaAt(modelsFile, metaFile)
	if err != nil {
		t.Fatalf("LoadProviderMetaAt: %v", err)
	}
	nexav, ok := metas["nexav"]
	if !ok {
		t.Fatal("nexav missing after a broken override file")
	}
	if nexav.Name != "nexav" || nexav.SiteURL != "https://www.nexavlinks.com" {
		t.Errorf("base values = %+v, want models.yml values", nexav)
	}
	if nexav.Group != "" {
		t.Errorf("group = %q, want empty", nexav.Group)
	}
}

func TestLoadProviderMetaAtMissingModelsFile(t *testing.T) {
	dir := t.TempDir()

	metas, err := LoadProviderMetaAt(filepath.Join(dir, "missing.yml"), filepath.Join(dir, "meta.yml"))
	if err != nil {
		t.Fatalf("missing models.yml must not fail: %v", err)
	}
	if len(metas) != 0 {
		t.Fatalf("got %d providers, want none", len(metas))
	}
}

func TestStoreProviders(t *testing.T) {
	store, sessions := newTestStore(t)
	writeFile(t, filepath.Join(sessions, "session.jsonl"), fixture(""))
	if _, err := store.Ingest(context.Background()); err != nil {
		t.Fatalf("Ingest: %v", err)
	}

	providers, err := store.Providers(context.Background())
	if err != nil {
		t.Fatalf("Providers: %v", err)
	}
	if want := []string{"deepseek", "nexav", "nexav-gpt"}; !reflect.DeepEqual(providers, want) {
		t.Fatalf("providers = %v, want %v", providers, want)
	}
}
