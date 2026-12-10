package gitview

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// SubRepoInfo describes a direct depth-1 child Git/SVN repository under a
// non-VCS wrapper directory (such as a multi-project parent folder).
type SubRepoInfo struct {
	Name          string `json:"name"`
	Path          string `json:"path"`
	VcsKind       string `json:"vcs_kind"`
	IsGitRepo     bool   `json:"is_git_repo"`
	IsSvnRepo     bool   `json:"is_svn_repo"`
	IsGitWorktree bool   `json:"is_git_worktree,omitempty"`
}

const (
	subRepoCacheTTL      = 60 * time.Second
	maxSubRepoCandidates = 24
)

type subRepoCacheEntry struct {
	items   []SubRepoInfo
	modTime time.Time
	expiry  time.Time
}

var subRepoProbeCache sync.Map // cleanRoot -> subRepoCacheEntry

func isSkippedSubRepoDirName(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") {
		return true
	}
	switch strings.ToLower(name) {
	case "node_modules", "vendor", "__pycache__", "bower_components":
		return true
	default:
		return false
	}
}

func isUserHomeOrRoot(cleanPath string) bool {
	if cleanPath == "" || cleanPath == "." {
		return true
	}
	if filepath.Dir(cleanPath) == cleanPath {
		return true
	}
	homeDir, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" {
		return false
	}
	cleanHome := normalizeProbeRoot(homeDir)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(cleanPath, cleanHome)
	}
	return cleanPath == cleanHome
}

func cloneSubRepos(items []SubRepoInfo) []SubRepoInfo {
	if len(items) == 0 {
		return nil
	}
	out := make([]SubRepoInfo, len(items))
	copy(out, items)
	return out
}

// DiscoverSubRepos inspects direct depth-1 child directories of rootPath to
// find child Git repositories or SVN working copies. Callers should only invoke
// this when rootPath itself is neither a Git repo nor an SVN working copy.
// It never stats, reads, or traverses .svn directories.
func DiscoverSubRepos(ctx context.Context, rootPath string) []SubRepoInfo {
	cleanRoot := normalizeProbeRoot(rootPath)
	if isUserHomeOrRoot(cleanRoot) {
		return nil
	}
	rootInfo, err := os.Stat(cleanRoot)
	if err != nil || !rootInfo.IsDir() {
		return nil
	}

	now := time.Now()
	if value, ok := subRepoProbeCache.Load(cleanRoot); ok {
		if entry, ok := value.(subRepoCacheEntry); ok && now.Before(entry.expiry) && entry.modTime.Equal(rootInfo.ModTime()) {
			return cloneSubRepos(entry.items)
		}
		subRepoProbeCache.Delete(cleanRoot)
	}

	entries, err := os.ReadDir(cleanRoot)
	if err != nil {
		return nil
	}

	results := make([]SubRepoInfo, 0)
	checked := 0
	for _, entry := range entries {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		if isSkippedSubRepoDirName(name) {
			continue
		}
		if checked >= maxSubRepoCandidates {
			break
		}
		checked++

		childPath := filepath.Join(cleanRoot, name)
		// Since the parent root is not a Git repository, a child Git repo must
		// contain a direct .git entry (dir for standard repos, file for worktrees).
		if _, err := os.Stat(filepath.Join(childPath, ".git")); err == nil {
			if ok, err := HasRepo(ctx, childPath); err == nil && ok {
				isWt, _ := IsWorktree(childPath)
				results = append(results, SubRepoInfo{
					Name:          name,
					Path:          name,
					VcsKind:       VcsKindGit,
					IsGitRepo:     true,
					IsGitWorktree: isWt,
				})
				continue
			}
		}
		// Never stat .svn; rely on cached `svn info` probing via HasSvnWorkingCopy.
		if HasSvnWorkingCopy(ctx, childPath) {
			results = append(results, SubRepoInfo{
				Name:      name,
				Path:      name,
				VcsKind:   VcsKindSvn,
				IsSvnRepo: true,
			})
		}
	}

	subRepoProbeCache.Store(cleanRoot, subRepoCacheEntry{
		items:   cloneSubRepos(results),
		modTime: rootInfo.ModTime(),
		expiry:  now.Add(subRepoCacheTTL),
	})
	return cloneSubRepos(results)
}
