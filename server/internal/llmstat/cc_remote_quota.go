package llmstat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	ccRemoteQuotaBinEnv       = "MINDFS_CC_REMOTE_BIN"
	providerCCRemote          = "cc-remote"
	ccRemoteQuotaAutoInterval = 15 * time.Minute
	ccRemoteQuotaCmdTimeout   = 30 * time.Second
)

// DefaultCCRemoteQuotaCommand locates the cc-remote executable for quota polling.
func DefaultCCRemoteQuotaCommand() string {
	if p := strings.TrimSpace(os.Getenv(ccRemoteQuotaBinEnv)); p != "" {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		name := "cc-remote"
		if runtime.GOOS == "windows" {
			name = "cc-remote.exe"
		}
		candidate := filepath.Join(home, "bin", name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	if resolved, err := exec.LookPath("cc-remote"); err == nil && strings.TrimSpace(resolved) != "" {
		return resolved
	}
	return ""
}

// SetCCRemoteQuotaCommand overrides the cc-remote executable path used to
// capture remote Claude subscription usage.
func (s *Store) SetCCRemoteQuotaCommand(path string) {
	if s == nil {
		return
	}
	s.quotaMu.Lock()
	s.ccRemoteQuotaBin = strings.TrimSpace(path)
	s.quotaMu.Unlock()
}

// HasCCRemoteDataSource reports whether a cc-remote quota source is configured.
func (s *Store) HasCCRemoteDataSource() bool {
	if s == nil {
		return false
	}
	s.quotaMu.Lock()
	hasSource := s.ccRemoteQuotaRunner != nil || s.ccRemoteQuotaBin != ""
	s.quotaMu.Unlock()
	return hasSource
}

// TryRefreshCCRemoteQuota starts an asynchronous cc-remote quota capture unless
// one is already running.
func (s *Store) TryRefreshCCRemoteQuota() (started bool, available bool) {
	if s == nil || s.db == nil {
		return false, false
	}
	s.quotaMu.Lock()
	runner := s.ccRemoteQuotaRunner
	binPath := s.ccRemoteQuotaBin
	if runner == nil && binPath == "" {
		s.quotaMu.Unlock()
		return false, false
	}
	if s.ccRemoteQuotaRunning {
		s.quotaMu.Unlock()
		return false, true
	}
	s.ccRemoteQuotaRunning = true
	s.ccRemoteQuotaLastErr = ""
	s.ccRemoteQuotaLastAttempt = s.now().UTC().UnixMilli()
	bg := s.bgCtx
	if bg == nil {
		bg = context.Background()
	}
	s.quotaMu.Unlock()

	go func() {
		runCtx, cancel := context.WithTimeout(bg, ccRemoteQuotaCmdTimeout)
		defer cancel()
		if runner == nil {
			runner = func(ctx context.Context) (ClaudeQuotaCapture, error) {
				return runCCRemoteQuotaCommand(ctx, binPath)
			}
		}
		err := s.refreshCCRemoteQuotaOnce(runCtx, runner)
		s.quotaMu.Lock()
		s.ccRemoteQuotaRunning = false
		if err != nil {
			s.ccRemoteQuotaLastErr = sanitizeErrorText(err.Error())
			logf("cc_remote_quota.refresh_error err=%v", err)
		}
		s.quotaMu.Unlock()
	}()
	return true, true
}

func (s *Store) refreshCCRemoteQuotaOnce(ctx context.Context, runner func(context.Context) (ClaudeQuotaCapture, error)) error {
	capture, err := runner(ctx)
	if err != nil {
		return err
	}
	if len(capture.Windows) == 0 {
		return errors.New("cc-remote quota capture returned no windows")
	}
	if capture.CapturedAtMS <= 0 {
		capture.CapturedAtMS = s.now().UTC().UnixMilli()
	}
	return s.InsertCCRemoteQuotaSnapshot(ctx, capture)
}

func runCCRemoteQuotaCommand(ctx context.Context, binPath string) (ClaudeQuotaCapture, error) {
	cmd := exec.CommandContext(ctx, binPath, "quota", "--json")
	configureAgyQuotaCommand(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail != "" {
			return ClaudeQuotaCapture{}, fmt.Errorf("%s: %s", filepath.Base(binPath), detail)
		}
		return ClaudeQuotaCapture{}, err
	}
	var capture ClaudeQuotaCapture
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &capture); err != nil {
		return ClaudeQuotaCapture{}, fmt.Errorf("decode %s output: %w", filepath.Base(binPath), err)
	}
	return capture, nil
}

// InsertCCRemoteQuotaSnapshot stores one cc-remote quota capture, one row per window.
func (s *Store) InsertCCRemoteQuotaSnapshot(ctx context.Context, capture ClaudeQuotaCapture) error {
	if s == nil {
		return nil
	}
	return insertQuotaSnapshotRows(ctx, s.db, tableCCRemoteQuota, capture)
}

func (s *Store) maybeAutoRefreshCCRemoteQuota(ctx context.Context) {
	if s == nil || s.db == nil {
		return
	}
	s.quotaMu.Lock()
	hasSource := s.ccRemoteQuotaRunner != nil || s.ccRemoteQuotaBin != ""
	running := s.ccRemoteQuotaRunning
	lastAttempt := s.ccRemoteQuotaLastAttempt
	s.quotaMu.Unlock()
	if !hasSource || running {
		return
	}
	var lastSnapMS int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(ts_ms), 0) FROM `+tableCCRemoteQuota).Scan(&lastSnapMS); err != nil {
		return
	}
	last := max(lastSnapMS, lastAttempt)
	if last > 0 && s.now().UTC().UnixMilli()-last < ccRemoteQuotaAutoInterval.Milliseconds() {
		return
	}
	s.TryRefreshCCRemoteQuota()
}

// CCRemoteQuota returns the latest cc-remote subscription snapshot and trend.
func (s *Store) CCRemoteQuota(ctx context.Context, f Filter) (ClaudeQuotaResponse, error) {
	from, to, err := s.effectiveRange(f)
	if err != nil {
		return ClaudeQuotaResponse{}, err
	}
	s.quotaMu.Lock()
	resp := ClaudeQuotaResponse{
		CanRefresh: s.ccRemoteQuotaRunner != nil || s.ccRemoteQuotaBin != "",
		InProgress: s.ccRemoteQuotaRunning,
		LastError:  s.ccRemoteQuotaLastErr,
		Latest:     []ClaudeQuotaWindow{},
		History:    []ClaudeQuotaPoint{},
	}
	s.quotaMu.Unlock()

	return loadQuotaResponse(ctx, s.db, tableCCRemoteQuota, resp, from, to)
}
