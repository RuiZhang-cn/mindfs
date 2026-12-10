package llmstat

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

const (
	maxCompactionModelLen = 256
	maxCompactionTokens   = 100_000_000
)

var (
	// ErrInvalidCompactionModel reports an empty or malformed provider/model key.
	ErrInvalidCompactionModel = errors.New("compaction apply: invalid model selector (expected provider/model)")
	// ErrInvalidCompactionThreshold reports an invalid threshold expression.
	ErrInvalidCompactionThreshold = errors.New("compaction apply: invalid threshold format (expected f<tokens>, <tokens>, or <percent>%)")
	// ErrInvalidCompactionConfig reports an OMP config.yml whose compaction section is not a YAML mapping.
	ErrInvalidCompactionConfig = errors.New("compaction apply: OMP config.yml compaction structure is invalid")

	intEntryPattern = regexp.MustCompile(`^\d+$`)
	ompConfigMu     sync.Mutex
)

// CompactionApplyResult summarizes a successful writeback to OMP config.yml
// without exposing host filesystem paths or secrets.
type CompactionApplyResult struct {
	OK        bool   `json:"ok"`
	Model     string `json:"model"`
	Threshold string `json:"threshold"`
	Previous  string `json:"previous,omitempty"`
	BackedUp  bool   `json:"backed_up"`
}

// ValidateCompactionModel checks that raw is a clean "provider/model" selector.
func ValidateCompactionModel(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > maxCompactionModelLen {
		return "", ErrInvalidCompactionModel
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", ErrInvalidCompactionModel
		}
	}
	provider, model, ok := strings.Cut(trimmed, "/")
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	if !ok || provider == "" || model == "" {
		return "", ErrInvalidCompactionModel
	}
	if strings.EqualFold(provider, "codex") {
		return "", ErrInvalidCompactionModel
	}
	return provider + "/" + model, nil
}

// ValidateCompactionThreshold validates one OMP compaction.modelThresholds
// value: "f321000" (fixed trigger), "400000" (token base), or "80%" (percent).
func ValidateCompactionThreshold(raw string) (normalized string, isInt bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false, ErrInvalidCompactionThreshold
	}
	if match := fixedEntryPattern.FindStringSubmatch(trimmed); match != nil {
		tokens, parseErr := strconv.ParseInt(match[1], 10, 64)
		if parseErr != nil || tokens <= 0 || tokens > maxCompactionTokens {
			return "", false, ErrInvalidCompactionThreshold
		}
		return "f" + strconv.FormatInt(tokens, 10), false, nil
	}
	if match := percentEntryPattern.FindStringSubmatch(trimmed); match != nil {
		percent, parseErr := strconv.ParseFloat(match[1], 64)
		if parseErr != nil || percent <= 0 || percent > 100 {
			return "", false, ErrInvalidCompactionThreshold
		}
		return trimmed, false, nil
	}
	if intEntryPattern.MatchString(trimmed) {
		tokens, parseErr := strconv.ParseInt(trimmed, 10, 64)
		if parseErr != nil || tokens <= 0 || tokens > maxCompactionTokens {
			return "", false, ErrInvalidCompactionThreshold
		}
		return strconv.FormatInt(tokens, 10), true, nil
	}
	return "", false, ErrInvalidCompactionThreshold
}

// ApplyCompactionThreshold backs up configPath (when present) and updates or
// inserts compaction.modelThresholds[model] = threshold while preserving the
// remaining YAML configuration and comments.
func ApplyCompactionThreshold(configPath, model, threshold string) (CompactionApplyResult, error) {
	if strings.TrimSpace(configPath) == "" {
		return CompactionApplyResult{}, errors.New("compaction apply: config path required")
	}
	cleanModel, err := ValidateCompactionModel(model)
	if err != nil {
		return CompactionApplyResult{}, err
	}
	cleanThreshold, isInt, err := ValidateCompactionThreshold(threshold)
	if err != nil {
		return CompactionApplyResult{}, err
	}

	ompConfigMu.Lock()
	defer ompConfigMu.Unlock()

	var (
		orig     []byte
		origMode os.FileMode = 0o600
		existed  bool
	)
	if info, statErr := os.Stat(configPath); statErr == nil {
		existed = true
		origMode = info.Mode().Perm()
		if origMode == 0 {
			origMode = 0o600
		}
		orig, err = os.ReadFile(configPath)
		if err != nil {
			return CompactionApplyResult{}, fmt.Errorf("read config: %w", err)
		}
	} else if !os.IsNotExist(statErr) {
		return CompactionApplyResult{}, fmt.Errorf("stat config: %w", statErr)
	}

	updated, previous, err := patchCompactionThresholdYAML(orig, cleanModel, cleanThreshold, isInt)
	if err != nil {
		return CompactionApplyResult{}, err
	}

	// Verify the patched YAML parses cleanly before modifying the file on disk.
	var checkDoc ompConfigDocument
	if err := yaml.Unmarshal(updated, &checkDoc); err != nil {
		return CompactionApplyResult{}, fmt.Errorf("verify updated yaml: %w", err)
	}
	if _, ok := parseModelThreshold(checkDoc.Compaction.ModelThresholds[cleanModel]); !ok {
		return CompactionApplyResult{}, errors.New("verify updated yaml: applied entry not parsed back")
	}

	dir := filepath.Dir(configPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return CompactionApplyResult{}, fmt.Errorf("mkdir config dir: %w", err)
	}

	if existed {
		backupPath := configPath + ".bak"
		if err := os.WriteFile(backupPath, orig, origMode); err != nil {
			return CompactionApplyResult{}, fmt.Errorf("write backup: %w", err)
		}
	}

	if err := writeFileAtomically(configPath, updated, origMode); err != nil {
		return CompactionApplyResult{}, err
	}

	return CompactionApplyResult{
		OK:        true,
		Model:     cleanModel,
		Threshold: cleanThreshold,
		Previous:  previous,
		BackedUp:  existed,
	}, nil
}

func patchCompactionThresholdYAML(orig []byte, model, threshold string, isInt bool) ([]byte, string, error) {
	useCRLF := bytes.Contains(orig, []byte("\r\n"))
	normalizedOrig := bytes.ReplaceAll(orig, []byte("\r\n"), []byte("\n"))
	indent := detectYAMLIndent(normalizedOrig)

	var doc yaml.Node
	if len(bytes.TrimSpace(normalizedOrig)) > 0 {
		if err := yaml.Unmarshal(normalizedOrig, &doc); err != nil {
			return nil, "", fmt.Errorf("%w: %v", ErrInvalidCompactionConfig, err)
		}
	}

	var (
		prefixComments []byte
		root           *yaml.Node
	)
	if doc.Kind == 0 || len(doc.Content) == 0 {
		// Empty or comment-only file: keep any existing comment lines intact.
		if len(normalizedOrig) > 0 {
			prefixComments = append([]byte(nil), normalizedOrig...)
			if !bytes.HasSuffix(prefixComments, []byte("\n")) {
				prefixComments = append(prefixComments, '\n')
			}
		}
		root = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}}
	} else {
		root = doc.Content[0]
		if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
			root.Kind = yaml.MappingNode
			root.Tag = "!!map"
			root.Value = ""
		} else if root.Kind != yaml.MappingNode {
			return nil, "", ErrInvalidCompactionConfig
		}
	}

	compactionNode, err := ensureMappingChild(root, "compaction")
	if err != nil {
		return nil, "", err
	}
	thresholdsNode, err := ensureMappingChild(compactionNode, "modelThresholds")
	if err != nil {
		return nil, "", err
	}

	previous := upsertThresholdEntry(thresholdsNode, model, threshold, isInt)

	var buf bytes.Buffer
	if len(prefixComments) > 0 {
		buf.Write(prefixComments)
	}
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(indent)
	if err := enc.Encode(&doc); err != nil {
		_ = enc.Close()
		return nil, "", err
	}
	if err := enc.Close(); err != nil {
		return nil, "", err
	}

	out := buf.Bytes()
	if useCRLF {
		out = bytes.ReplaceAll(out, []byte("\n"), []byte("\r\n"))
	}
	return out, previous, nil
}

func ensureMappingChild(parent *yaml.Node, key string) (*yaml.Node, error) {
	for i := 0; i+1 < len(parent.Content); i += 2 {
		if parent.Content[i].Value == key {
			val := parent.Content[i+1]
			if val.Kind == yaml.ScalarNode && val.Tag == "!!null" {
				val.Kind = yaml.MappingNode
				val.Tag = "!!map"
				val.Value = ""
				val.Style = 0
				return val, nil
			}
			if val.Kind != yaml.MappingNode {
				return nil, fmt.Errorf("%w: %s must be a mapping", ErrInvalidCompactionConfig, key)
			}
			return val, nil
		}
	}
	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	valNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	parent.Content = append(parent.Content, keyNode, valNode)
	return valNode, nil
}

func upsertThresholdEntry(thresholds *yaml.Node, model, threshold string, isInt bool) string {
	valTag := "!!str"
	var valStyle yaml.Style
	if isInt {
		valTag = "!!int"
	} else if strings.HasSuffix(threshold, "%") {
		valStyle = yaml.DoubleQuotedStyle
	}

	for i := 0; i+1 < len(thresholds.Content); i += 2 {
		if strings.TrimSpace(thresholds.Content[i].Value) == model {
			valNode := thresholds.Content[i+1]
			prev := strings.TrimSpace(valNode.Value)
			valNode.Kind = yaml.ScalarNode
			valNode.Tag = valTag
			valNode.Value = threshold
			valNode.Style = valStyle
			return prev
		}
	}

	keyNode := &yaml.Node{
		Kind:  yaml.ScalarNode,
		Tag:   "!!str",
		Value: model,
		Style: yaml.DoubleQuotedStyle,
	}
	valNode := &yaml.Node{
		Kind:  yaml.ScalarNode,
		Tag:   valTag,
		Value: threshold,
		Style: valStyle,
	}
	thresholds.Content = append(thresholds.Content, keyNode, valNode)
	return ""
}

func detectYAMLIndent(content []byte) int {
	for _, line := range strings.Split(string(content), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		spaces := 0
		for _, ch := range line {
			if ch == ' ' {
				spaces++
			} else {
				break
			}
		}
		if spaces >= 2 && spaces <= 8 {
			return spaces
		}
	}
	return 2
}

func writeFileAtomically(target string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(target), ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	_ = os.Chmod(tmpName, perm)
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("replace config: %w", err)
	}
	cleanup = false
	return nil
}
