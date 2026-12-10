package gitview

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	SvnBackupDir           = ".tmp/svn-backups"
	SvnBackupMaxFileBytes  = int64(50 << 20)
	SvnBackupMaxTotalBytes = int64(200 << 20)
	svnBackupPrefix        = "svn-backup-"
	svnBackupManifestName  = "manifest.json"
)

// ErrSvnBackupEmpty is returned when there are no local changes to back up.
var ErrSvnBackupEmpty = errors.New("no modified or added files to back up")

// svnBackupNow is replaceable in tests.
var svnBackupNow = time.Now

type SvnBackupFile struct {
	Path   string `json:"path"`
	Status string `json:"status"`
	Size   int64  `json:"size"`
}

type SvnBackupSkipped struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	Size   int64  `json:"size,omitempty"`
}

type SvnBackupResult struct {
	VcsKind    string             `json:"vcs_kind"`
	Path       string             `json:"path"`
	Name       string             `json:"name"`
	Branch     string             `json:"branch,omitempty"`
	CreatedAt  string             `json:"created_at"`
	FileCount  int                `json:"file_count"`
	TotalBytes int64              `json:"total_bytes"`
	Files      []SvnBackupFile    `json:"files"`
	Skipped    []SvnBackupSkipped `json:"skipped,omitempty"`
}

type SvnBackupListItem struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	CreatedAt string `json:"created_at"`
}

type SvnBackupListResult struct {
	VcsKind string              `json:"vcs_kind"`
	Items   []SvnBackupListItem `json:"items"`
}

type svnBackupManifest struct {
	VcsKind    string             `json:"vcs_kind"`
	Branch     string             `json:"branch,omitempty"`
	CreatedAt  string             `json:"created_at"`
	FileCount  int                `json:"file_count"`
	TotalBytes int64              `json:"total_bytes"`
	Files      []SvnBackupFile    `json:"files"`
	Skipped    []SvnBackupSkipped `json:"skipped,omitempty"`
}

type svnBackupCandidate struct {
	rel    string
	status string
	abs    string
	size   int64
}

func isSvnBackupExcluded(rel string) bool {
	rel = filepath.ToSlash(rel)
	if hasSvnMetaSegment(rel) || shouldIgnoreStatusPath(rel) {
		return true
	}
	return rel == SvnBackupDir || strings.HasPrefix(rel, SvnBackupDir+"/")
}

func safeBackupRelPath(rel string) (string, bool) {
	rel = filepath.ToSlash(filepath.Clean(filepath.FromSlash(rel)))
	if rel == "." || rel == "" || filepath.IsAbs(filepath.FromSlash(rel)) || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	if strings.Contains(rel, ":") {
		return "", false
	}
	return rel, true
}

// collectSvnBackupCandidates expands modified/added/unversioned/conflicted
// status entries into regular files. Directories are walked without ever
// entering .svn, and symlinks/special files are ignored.
func (s svnContext) collectSvnBackupCandidates(ctx context.Context) ([]svnBackupCandidate, error) {
	out, err := runSvn(ctx, s.rootPath, "status", "--xml", "--non-interactive")
	if err != nil {
		return nil, err
	}
	records, err := parseSvnStatusXML(out)
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	candidates := make([]svnBackupCandidate, 0)
	add := func(rel, status, abs string, size int64) {
		if _, ok := seen[rel]; ok {
			return
		}
		seen[rel] = struct{}{}
		candidates = append(candidates, svnBackupCandidate{rel: rel, status: status, abs: abs, size: size})
	}
	for _, record := range records {
		switch record.Status {
		case "M", "A", "?", "U":
		default:
			continue
		}
		rel, ok := safeBackupRelPath(record.Path)
		if !ok || isSvnBackupExcluded(rel) {
			continue
		}
		abs := filepath.Join(s.rootPath, filepath.FromSlash(rel))
		info, err := os.Lstat(abs)
		if err != nil {
			continue
		}
		if info.Mode().IsRegular() {
			add(rel, record.Status, abs, info.Size())
			continue
		}
		if !info.IsDir() {
			continue
		}
		walkErr := filepath.WalkDir(abs, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.IsDir() && d.Name() == ".svn" {
				return filepath.SkipDir
			}
			childRel, relErr := filepath.Rel(s.rootPath, path)
			if relErr != nil {
				return nil
			}
			childRel = filepath.ToSlash(childRel)
			if isSvnBackupExcluded(childRel) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			childInfo, err := d.Info()
			if err != nil {
				return nil
			}
			add(childRel, record.Status, path, childInfo.Size())
			return nil
		})
		if walkErr != nil {
			return nil, walkErr
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].rel < candidates[j].rel })
	return candidates, nil
}

func nextSvnBackupName(dir string, now time.Time) string {
	base := svnBackupPrefix + now.Format("20060102-150405")
	name := base + ".zip"
	for i := 2; ; i++ {
		if _, err := os.Stat(filepath.Join(dir, name)); os.IsNotExist(err) {
			return name
		}
		name = fmt.Sprintf("%s-%d.zip", base, i)
	}
}

// CreateSvnBackup zips the locally modified/added files of the SVN working
// copy at rootPath into <root>/.tmp/svn-backups/svn-backup-<ts>.zip.
func CreateSvnBackup(ctx context.Context, rootPath string) (SvnBackupResult, error) {
	svn, ok := loadSvnContext(ctx, rootPath)
	if !ok {
		return SvnBackupResult{}, ErrNotSvnWorkingCopy
	}
	candidates, err := svn.collectSvnBackupCandidates(ctx)
	if err != nil {
		return SvnBackupResult{}, err
	}
	files := make([]SvnBackupFile, 0, len(candidates))
	selected := make([]svnBackupCandidate, 0, len(candidates))
	skipped := make([]SvnBackupSkipped, 0)
	var total int64
	for _, candidate := range candidates {
		if candidate.size > SvnBackupMaxFileBytes {
			skipped = append(skipped, SvnBackupSkipped{Path: candidate.rel, Reason: "file_too_large", Size: candidate.size})
			continue
		}
		if total+candidate.size > SvnBackupMaxTotalBytes {
			skipped = append(skipped, SvnBackupSkipped{Path: candidate.rel, Reason: "total_limit_exceeded", Size: candidate.size})
			continue
		}
		total += candidate.size
		selected = append(selected, candidate)
		files = append(files, SvnBackupFile{Path: candidate.rel, Status: candidate.status, Size: candidate.size})
	}
	if len(selected) == 0 {
		return SvnBackupResult{}, ErrSvnBackupEmpty
	}

	now := svnBackupNow()
	backupDir := filepath.Join(svn.rootPath, filepath.FromSlash(SvnBackupDir))
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return SvnBackupResult{}, err
	}
	name := nextSvnBackupName(backupDir, now)
	finalPath := filepath.Join(backupDir, name)
	tmp, err := os.CreateTemp(backupDir, ".svn-backup-*.partial")
	if err != nil {
		return SvnBackupResult{}, err
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	writer := zip.NewWriter(tmp)
	// Re-check sizes while copying: files may change between status and zip.
	written := make([]SvnBackupFile, 0, len(selected))
	var writtenTotal int64
	for i, candidate := range selected {
		n, err := addFileToZip(writer, candidate.rel, candidate.abs, now)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				skipped = append(skipped, SvnBackupSkipped{Path: candidate.rel, Reason: "vanished"})
				continue
			}
			return SvnBackupResult{}, err
		}
		file := files[i]
		file.Size = n
		writtenTotal += n
		written = append(written, file)
	}
	if len(written) == 0 {
		return SvnBackupResult{}, ErrSvnBackupEmpty
	}
	manifest := svnBackupManifest{
		VcsKind:    VcsKindSvn,
		Branch:     svn.relURL,
		CreatedAt:  now.Format(time.RFC3339),
		FileCount:  len(written),
		TotalBytes: writtenTotal,
		Files:      written,
		Skipped:    skipped,
	}
	manifestName := svnBackupManifestName
	for _, file := range written {
		if file.Path == manifestName {
			manifestName = "_mindfs_" + svnBackupManifestName
			break
		}
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return SvnBackupResult{}, err
	}
	header := &zip.FileHeader{Name: manifestName, Method: zip.Deflate}
	header.Modified = now
	mw, err := writer.CreateHeader(header)
	if err != nil {
		return SvnBackupResult{}, err
	}
	if _, err := mw.Write(manifestBytes); err != nil {
		return SvnBackupResult{}, err
	}
	if err := writer.Close(); err != nil {
		return SvnBackupResult{}, err
	}
	if err := tmp.Close(); err != nil {
		return SvnBackupResult{}, err
	}
	if err := os.Rename(tmpName, finalPath); err != nil {
		return SvnBackupResult{}, err
	}
	committed = true
	return SvnBackupResult{
		VcsKind:    VcsKindSvn,
		Path:       SvnBackupDir + "/" + name,
		Name:       name,
		Branch:     svn.relURL,
		CreatedAt:  manifest.CreatedAt,
		FileCount:  len(written),
		TotalBytes: writtenTotal,
		Files:      written,
		Skipped:    skipped,
	}, nil
}

func addFileToZip(writer *zip.Writer, rel, abs string, modified time.Time) (int64, error) {
	src, err := os.Open(abs)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return 0, err
	}
	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return 0, err
	}
	header.Name = rel
	header.Method = zip.Deflate
	if header.Modified.IsZero() {
		header.Modified = modified
	}
	dst, err := writer.CreateHeader(header)
	if err != nil {
		return 0, err
	}
	// Never write more than the per-file cap even if the file grew meanwhile.
	return io.Copy(dst, io.LimitReader(src, SvnBackupMaxFileBytes))
}

// ListSvnBackups lists existing backup archives, newest first.
func ListSvnBackups(ctx context.Context, rootPath string) (SvnBackupListResult, error) {
	svn, ok := loadSvnContext(ctx, rootPath)
	if !ok {
		return SvnBackupListResult{}, ErrNotSvnWorkingCopy
	}
	dir := filepath.Join(svn.rootPath, filepath.FromSlash(SvnBackupDir))
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return SvnBackupListResult{VcsKind: VcsKindSvn, Items: []SvnBackupListItem{}}, nil
		}
		return SvnBackupListResult{}, err
	}
	items := make([]SvnBackupListItem, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasPrefix(name, svnBackupPrefix) || !strings.HasSuffix(name, ".zip") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		items = append(items, SvnBackupListItem{
			Name:      name,
			Path:      SvnBackupDir + "/" + name,
			Size:      info.Size(),
			CreatedAt: info.ModTime().UTC().Format(time.RFC3339),
		})
	}
	// Compare without ".zip" so "...-090807-2" sorts after "...-090807".
	sort.Slice(items, func(i, j int) bool {
		return strings.TrimSuffix(items[i].Name, ".zip") > strings.TrimSuffix(items[j].Name, ".zip")
	})
	return SvnBackupListResult{VcsKind: VcsKindSvn, Items: items}, nil
}
