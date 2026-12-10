package gitview

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const fakeSvnStatusXML = `<?xml version="1.0" encoding="UTF-8"?>
<status>
<target path=".">
<entry path="src\app.go"><wc-status item="modified" props="none" revision="12"><commit revision="10"><author>someone</author><date>2026-12-01T10:00:00.000000Z</date></commit></wc-status></entry>
<entry path="docs\added.md"><wc-status item="added" props="none" revision="-1"></wc-status></entry>
<entry path="old.txt"><wc-status item="deleted" props="none" revision="12"></wc-status></entry>
<entry path="notes.txt"><wc-status item="unversioned" props="none"></wc-status></entry>
<entry path="gone.txt"><wc-status item="missing" props="none" revision="12"></wc-status></entry>
<entry path="clash.txt"><wc-status item="conflicted" props="none" revision="12"></wc-status></entry>
<entry path="props-only"><wc-status item="normal" props="modified" revision="12"></wc-status></entry>
<entry path="ignored.log"><wc-status item="ignored" props="none"></wc-status></entry>
<entry path="newdir"><wc-status item="unversioned" props="none"></wc-status></entry>
<entry path=".mindfs\state.json"><wc-status item="unversioned" props="none"></wc-status></entry>
</target>
<changelist name="wip">
<entry path="cl.txt"><wc-status item="modified" props="none" revision="12"></wc-status></entry>
</changelist>
</status>`

const fakeSvnWorkingDiff = "Index: src\\app.go\r\n" +
	"===================================================================\r\n" +
	"--- src/app.go\t(revision 12)\r\n" +
	"+++ src/app.go\t(working copy)\r\n" +
	"@@ -1,3 +1,4 @@\n" +
	" package main\n" +
	"-var a = 1\n" +
	"+var a = 2\n" +
	"+var b = 3\n" +
	" func main() {}\n" +
	"Index: clash.txt\r\n" +
	"===================================================================\r\n" +
	"--- clash.txt\t(revision 12)\r\n" +
	"+++ clash.txt\t(working copy)\r\n" +
	"@@ -1 +1 @@\n" +
	"-x\n" +
	"+y\n" +
	"\n" +
	"Property changes on: clash.txt\r\n" +
	"___________________________________________________________________\r\n" +
	"Added: svn:eol-style\r\n" +
	"## -0,0 +1 ##\r\n" +
	"+native\r\n"

const fakeSvnLogXML = `<?xml version="1.0" encoding="UTF-8"?>
<log>
<logentry revision="12"><author>dev.person</author><date>2026-12-05T08:30:00.123456Z</date><paths>
<path action="M" kind="file">/trunk/src/app.go</path>
<path action="A" kind="file" copyfrom-path="/trunk/old.txt" copyfrom-rev="11">/trunk/docs/added.md</path>
<path action="D" kind="file">/trunk/old.txt</path>
<path action="A" kind="dir">/trunk/docs</path>
<path action="M" kind="file">/branches/x/outside.txt</path>
</paths><msg>fix: second change
details line</msg></logentry>
<logentry revision="11"><author>dev.person</author><date>2026-12-04T08:30:00.000000Z</date><paths><path action="M" kind="file">/trunk/src/app.go</path></paths><msg>first</msg></logentry>
<logentry revision="10"><author>dev.person</author><date>2026-12-03T08:30:00.000000Z</date><paths><path action="M" kind="file">/trunk/src/app.go</path></paths><msg></msg></logentry>
</log>`

const fakeSvnCommitDiff = "Index: src/app.go\n" +
	"===================================================================\n" +
	"--- src/app.go\t(revision 11)\n" +
	"+++ src/app.go\t(revision 12)\n" +
	"@@ -1,2 +1,2 @@\n" +
	" package main\n" +
	"-var a = 0\n" +
	"+var a = 1\n" +
	"Index: old.txt\n" +
	"===================================================================\n" +
	"--- old.txt\t(revision 11)\n" +
	"+++ old.txt\t(nonexistent)\n" +
	"@@ -1,2 +0,0 @@\n" +
	"-gone 1\n" +
	"-gone 2\n"

type fakeSvn struct {
	wcRoot  string
	calls   atomic.Int32
	notWC   bool
	logArgs []string
}

func (f *fakeSvn) run(_ context.Context, dir string, args ...string) ([]byte, error) {
	f.calls.Add(1)
	if f.notWC {
		return nil, errors.New("exit status 1: svn: E155007: '" + dir + "' is not a working copy")
	}
	joined := strings.Join(args, " ")
	switch {
	case strings.HasPrefix(joined, "info --show-item wc-root"):
		return []byte(f.wcRoot + "\n"), nil
	case strings.HasPrefix(joined, "info --show-item relative-url"):
		return []byte("^/trunk\n"), nil
	case strings.HasPrefix(joined, "status -q --xml"), strings.HasPrefix(joined, "status --xml"):
		return []byte(fakeSvnStatusXML), nil
	case strings.HasPrefix(joined, "diff -c 12"):
		return []byte(fakeSvnCommitDiff), nil
	case strings.HasPrefix(joined, "diff --non-interactive --internal-diff -- "):
		target := filepath.ToSlash(args[len(args)-1])
		section := extractSvnDiffSection(normalizeSvnDiff(fakeSvnWorkingDiff), target)
		return []byte(strings.Replace(section, "diff --git a/"+target+" b/"+target, "Index: "+target+"\n===================================================================", 1)), nil
	case strings.HasPrefix(joined, "diff --non-interactive --internal-diff"):
		return []byte(fakeSvnWorkingDiff), nil
	case strings.HasPrefix(joined, "log --xml -v -r 12"):
		return []byte(`<?xml version="1.0"?><log>` + fakeSvnLogXML[strings.Index(fakeSvnLogXML, `<logentry revision="12">`):strings.Index(fakeSvnLogXML, `<logentry revision="11">`)] + `</log>`), nil
	case strings.HasPrefix(joined, "log --xml"):
		f.logArgs = append([]string{}, args...)
		return []byte(fakeSvnLogXML), nil
	}
	return nil, errors.New("unexpected svn args: " + joined)
}

// markNotGitRepo seeds the git probe-miss cache so tests exercise only the SVN
// path regardless of how the host git behaves in temp directories.
func markNotGitRepo(t *testing.T, root string) {
	t.Helper()
	key := normalizeProbeRoot(root)
	gitProbeMisses.Store(key, time.Now().Add(time.Hour))
	t.Cleanup(func() { gitProbeMisses.Delete(key) })
}

func setupFakeSvnRoot(t *testing.T) (string, *fakeSvn) {
	t.Helper()
	root := t.TempDir()
	markNotGitRepo(t, root)
	mustWrite := func(rel, content string) {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("src/app.go", "package main\nvar a = 2\nvar b = 3\nfunc main() {}\n")
	mustWrite("docs/added.md", "# title\nbody\n")
	mustWrite("notes.txt", "line1\nline2\nline3")
	mustWrite("clash.txt", "y\n")
	mustWrite("cl.txt", "changelist\n")
	mustWrite("newdir/a.txt", "a\n")
	mustWrite("newdir/sub/b.txt", "b\n")
	mustWrite("newdir/.svn/wc.db", "must never be packed")
	fake := &fakeSvn{wcRoot: root}
	restore := SetSvnRunnerForTest(fake.run)
	t.Cleanup(restore)
	return root, fake
}

func TestParseSvnStatusXMLMapsCodes(t *testing.T) {
	records, err := parseSvnStatusXML([]byte(fakeSvnStatusXML))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, record := range records {
		got[record.Path] = record.Status
	}
	want := map[string]string{
		"src/app.go":    "M",
		"docs/added.md": "A",
		"old.txt":       "D",
		"gone.txt":      "!",
		"clash.txt":     "U",
		"props-only":    "M",
		"cl.txt":        "M",
	}
	for path, code := range want {
		if got[path] != code {
			t.Errorf("status[%s] = %q, want %q", path, got[path], code)
		}
	}
	for _, hidden := range []string{"ignored.log", "notes.txt", "newdir", ".mindfs/state.json"} {
		if _, ok := got[hidden]; ok {
			t.Errorf("entry %s must be skipped (tracked-only SVN view)", hidden)
		}
	}
}

func TestInspectStatusFallsBackToSvn(t *testing.T) {
	root, _ := setupFakeSvnRoot(t)
	status, err := InspectStatus(context.Background(), root)
	if err != nil {
		t.Fatalf("InspectStatus: %v", err)
	}
	if !status.Available || status.VcsKind != VcsKindSvn || status.Branch != "^/trunk" {
		t.Fatalf("unexpected status header: %+v", status)
	}
	byPath := map[string]StatusItem{}
	for _, item := range status.Items {
		if item.Staged {
			t.Errorf("svn items must never be staged: %+v", item)
		}
		byPath[item.Path] = item
	}
	if _, ok := byPath[".mindfs/state.json"]; ok {
		t.Errorf(".mindfs entries must be ignored")
	}
	for _, unversioned := range []string{"notes.txt", "newdir", "ignored.log"} {
		if _, ok := byPath[unversioned]; ok {
			t.Errorf("unversioned/ignored entry %s must not appear in status", unversioned)
		}
	}
	if item := byPath["src/app.go"]; item.Additions != 2 || item.Deletions != 1 {
		t.Errorf("src/app.go stats = +%d -%d, want +2 -1", item.Additions, item.Deletions)
	}
	if item := byPath["clash.txt"]; item.Status != "U" || item.Additions != 1 || item.Deletions != 1 {
		t.Errorf("clash.txt = %+v, property section must not be counted", item)
	}
	if item := byPath["docs/added.md"]; item.Status != "A" || item.Additions != 2 {
		t.Errorf("docs/added.md = %+v, want status A with +2 lines", item)
	}
	if status.DirtyCount != len(status.Items) {
		t.Errorf("dirty count mismatch")
	}
	if ok, _ := HasRepo(context.Background(), root); ok {
		t.Errorf("HasRepo must stay git-only")
	}
	if kind := DetectVCS(context.Background(), root); kind != VcsKindSvn {
		t.Errorf("DetectVCS = %q", kind)
	}
}

func TestReadDiffSvnTrackedAndAdded(t *testing.T) {
	root, _ := setupFakeSvnRoot(t)
	diff, err := ReadDiff(context.Background(), root, "src/app.go")
	if err != nil {
		t.Fatalf("ReadDiff tracked: %v", err)
	}
	if diff.VcsKind != VcsKindSvn || diff.Status != "M" || diff.Additions != 2 || diff.Deletions != 1 {
		t.Fatalf("tracked diff = %+v", diff)
	}
	if !strings.HasPrefix(diff.Content, "diff --git a/src/app.go b/src/app.go\n--- ") || strings.Contains(diff.Content, "=====") || strings.Contains(diff.Content, "\r") {
		t.Fatalf("tracked diff not normalized: %q", diff.Content)
	}

	added, err := ReadDiff(context.Background(), root, "docs/added.md")
	if err != nil {
		t.Fatalf("ReadDiff added: %v", err)
	}
	wantContent := "diff --git a/docs/added.md b/docs/added.md\nnew file\n--- /dev/null\n+++ b/docs/added.md\n@@ -0,0 +1,2 @@\n+# title\n+body"
	if added.Content != wantContent || added.Additions != 2 || added.Deletions != 0 || added.Status != "A" {
		t.Fatalf("added diff = %+v", added)
	}

	if _, err := ReadDiff(context.Background(), root, "notes.txt"); err == nil {
		t.Fatalf("expected error for unversioned path")
	}
	if _, err := ReadDiff(context.Background(), root, "not-changed.txt"); err == nil {
		t.Fatalf("expected error for unchanged path")
	}
}

func TestListHistorySvnMapsRevisionsWithoutAuthors(t *testing.T) {
	root, fake := setupFakeSvnRoot(t)
	history, err := ListHistory(context.Background(), root, 2, "", "")
	if err != nil {
		t.Fatalf("ListHistory: %v", err)
	}
	if history.VcsKind != VcsKindSvn || !history.Available || !history.HasMore || len(history.Items) != 2 {
		t.Fatalf("history = %+v", history)
	}
	first := history.Items[0]
	if first.Hash != "r12" || first.Message != "fix: second change" || first.CommitTime != "2026-12-05T08:30:00Z" || !first.Remote {
		t.Fatalf("first item = %+v", first)
	}
	encoded, _ := json.Marshal(history)
	if strings.Contains(string(encoded), "dev.person") || strings.Contains(string(encoded), "@") {
		t.Fatalf("history must not expose authors: %s", encoded)
	}
	joined := strings.Join(fake.logArgs, " ")
	if !strings.Contains(joined, "-l 3") || !strings.Contains(joined, "-v") || !strings.Contains(joined, "--non-interactive") {
		t.Fatalf("unexpected log args: %v", fake.logArgs)
	}

	if _, err := ListHistory(context.Background(), root, 10, "r12", ""); err != nil {
		t.Fatal(err)
	}
	if joined := strings.Join(fake.logArgs, " "); !strings.Contains(joined, "-r 11:1") {
		t.Fatalf("before_commit should page older revisions: %v", fake.logArgs)
	}
	after, err := ListHistory(context.Background(), root, 10, "", "r11")
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Items) != 1 || after.Items[0].Hash != "r12" {
		t.Fatalf("after_commit items = %+v", after.Items)
	}
	missing, err := ListHistory(context.Background(), root, 10, "deadbeef", "")
	if err != nil || !missing.CommitMissing {
		t.Fatalf("invalid revision should be commit_missing: %+v %v", missing, err)
	}
}

func TestSvnCommitFilesAndDiff(t *testing.T) {
	root, _ := setupFakeSvnRoot(t)
	files, err := ListCommitFiles(context.Background(), root, "r12")
	if err != nil {
		t.Fatalf("ListCommitFiles: %v", err)
	}
	if files.Commit != "r12" || files.VcsKind != VcsKindSvn {
		t.Fatalf("files header = %+v", files)
	}
	got := map[string]StatusItem{}
	for _, item := range files.Items {
		got[item.Path] = item
	}
	if len(files.Items) != 3 {
		t.Fatalf("expected 3 in-root file changes, got %+v", files.Items)
	}
	if got["src/app.go"].Status != "M" || got["src/app.go"].Additions != 1 || got["src/app.go"].Deletions != 1 {
		t.Errorf("src/app.go = %+v", got["src/app.go"])
	}
	if got["docs/added.md"].Status != "A" || got["docs/added.md"].OldPath != "old.txt" {
		t.Errorf("docs/added.md = %+v", got["docs/added.md"])
	}
	if got["old.txt"].Status != "D" || got["old.txt"].Deletions != 2 {
		t.Errorf("old.txt = %+v", got["old.txt"])
	}

	diff, err := ReadCommitDiff(context.Background(), root, "r12", "old.txt")
	if err != nil {
		t.Fatalf("ReadCommitDiff: %v", err)
	}
	if diff.VcsKind != VcsKindSvn || diff.Status != "D" || diff.Deletions != 2 || !strings.HasPrefix(diff.Content, "diff --git a/old.txt b/old.txt") || strings.Contains(diff.Content, "src/app.go") {
		t.Fatalf("commit diff = %+v", diff)
	}
	if _, err := ReadCommitDiff(context.Background(), root, "r12", "outside.txt"); err == nil {
		t.Fatalf("paths outside root must not resolve")
	}
}

func TestSvnProbeMissIsCached(t *testing.T) {
	root := t.TempDir()
	markNotGitRepo(t, root)
	fake := &fakeSvn{wcRoot: root, notWC: true}
	restore := SetSvnRunnerForTest(fake.run)
	defer restore()
	for i := 0; i < 3; i++ {
		if HasSvnWorkingCopy(context.Background(), root) {
			t.Fatal("expected non-svn directory")
		}
	}
	if calls := fake.calls.Load(); calls != 1 {
		t.Fatalf("svn probe spawned %d times, want 1 (miss cache)", calls)
	}
	status, err := InspectStatus(context.Background(), root)
	if err != nil || status.Available {
		t.Fatalf("plain dir status = %+v, %v", status, err)
	}
}

func TestCreateSvnBackupPacksDirtyFilesWithLimits(t *testing.T) {
	root, _ := setupFakeSvnRoot(t)
	svnBackupNow = func() time.Time { return time.Date(2026, 12, 10, 9, 8, 7, 0, time.Local) }
	defer func() { svnBackupNow = time.Now }()
	// Pre-existing backup inside the unversioned tree must never be re-packed.
	backupDir := filepath.Join(root, ".tmp", "svn-backups")
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatal(err)
	}

	result, err := CreateSvnBackup(context.Background(), root)
	if err != nil {
		t.Fatalf("CreateSvnBackup: %v", err)
	}
	if result.Path != ".tmp/svn-backups/svn-backup-20261210-090807.zip" || result.VcsKind != VcsKindSvn {
		t.Fatalf("result = %+v", result)
	}
	reader, err := zip.OpenReader(filepath.Join(root, filepath.FromSlash(result.Path)))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	names := map[string]*zip.File{}
	for _, file := range reader.File {
		names[file.Name] = file
	}
	for _, want := range []string{"src/app.go", "docs/added.md", "clash.txt", "cl.txt", "manifest.json"} {
		if names[want] == nil {
			t.Errorf("zip missing %s (have %v)", want, keys(names))
		}
	}
	for name := range names {
		if strings.Contains(name, ".svn") || strings.HasPrefix(name, "old.txt") || strings.HasPrefix(name, "gone.txt") || strings.HasPrefix(name, ".mindfs") || name == "notes.txt" || strings.HasPrefix(name, "newdir/") {
			t.Errorf("zip must not contain %s", name)
		}
	}
	if result.FileCount != 4 || len(result.Files) != 4 {
		t.Fatalf("file count = %d (files=%+v)", result.FileCount, result.Files)
	}
	rc, err := names["manifest.json"].Open()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(rc)
	rc.Close()
	var manifest svnBackupManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.FileCount != 4 || manifest.Branch != "^/trunk" || manifest.VcsKind != VcsKindSvn {
		t.Fatalf("manifest = %+v", manifest)
	}

	// Same second: name must not collide.
	second, err := CreateSvnBackup(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if second.Name != "svn-backup-20261210-090807-2.zip" {
		t.Fatalf("second name = %s", second.Name)
	}
	list, err := ListSvnBackups(context.Background(), root)
	if err != nil || len(list.Items) != 2 || list.Items[0].Name != second.Name {
		t.Fatalf("list = %+v, %v", list, err)
	}
}

func TestCreateSvnBackupSkipsOversizedFiles(t *testing.T) {
	root, _ := setupFakeSvnRoot(t)
	big := filepath.Join(root, "cl.txt")
	f, err := os.OpenFile(big, os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(SvnBackupMaxFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	result, err := CreateSvnBackup(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, skipped := range result.Skipped {
		if skipped.Path == "cl.txt" && skipped.Reason == "file_too_large" {
			found = true
		}
	}
	if !found {
		t.Fatalf("oversized file should be skipped: %+v", result.Skipped)
	}
	for _, file := range result.Files {
		if file.Path == "cl.txt" {
			t.Fatalf("oversized file packed")
		}
	}
}

func TestCreateSvnBackupRejectsNonSvn(t *testing.T) {
	root := t.TempDir()
	markNotGitRepo(t, root)
	fake := &fakeSvn{wcRoot: root, notWC: true}
	restore := SetSvnRunnerForTest(fake.run)
	defer restore()
	if _, err := CreateSvnBackup(context.Background(), root); !errors.Is(err, ErrNotSvnWorkingCopy) {
		t.Fatalf("err = %v", err)
	}
}

func TestSvnPercentEncodedRelativeURL(t *testing.T) {
	root := t.TempDir()
	markNotGitRepo(t, root)
	restore := SetSvnRunnerForTest(func(_ context.Context, dir string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(joined, "info --show-item wc-root"):
			return []byte(root + "\n"), nil
		case strings.HasPrefix(joined, "info --show-item relative-url"):
			return []byte("^/trunk/Ai%E6%99%BA%E8%BF%90\n"), nil
		case strings.HasPrefix(joined, "log --xml -v -r 12"):
			return []byte(`<?xml version="1.0"?><log><logentry revision="12"><date>2026-12-05T08:30:00Z</date><paths><path action="M" kind="file">/trunk/Ai智运/public/index.html</path></paths><msg>update html</msg></logentry></log>`), nil
		case strings.HasPrefix(joined, "diff -c 12"):
			return []byte("Index: public/index.html\n===================================================================\n--- public/index.html\t(revision 11)\n+++ public/index.html\t(revision 12)\n@@ -1 +1 @@\n-old\n+new\n"), nil
		}
		return nil, errors.New("unexpected svn args: " + joined)
	})
	defer restore()

	svn, ok := loadSvnContext(context.Background(), root)
	if !ok {
		t.Fatal("expected svn context")
	}
	if svn.relURL != "^/trunk/Ai智运" {
		t.Fatalf("decoded relURL = %q, want %q", svn.relURL, "^/trunk/Ai智运")
	}
	files, err := ListCommitFiles(context.Background(), root, "r12")
	if err != nil {
		t.Fatalf("ListCommitFiles: %v", err)
	}
	if len(files.Items) != 1 || files.Items[0].Path != "public/index.html" {
		t.Fatalf("files = %+v", files.Items)
	}
}

func TestDiscoverSubReposDepthOne(t *testing.T) {
	parent := t.TempDir()
	mustMkdir := func(rel string) string {
		dir := filepath.Join(parent, filepath.FromSlash(rel))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	hdDir := mustMkdir("hd")
	qdDir := mustMkdir("qd")
	releaseDir := mustMkdir("release")
	nestedDir := mustMkdir("release/nested-svn")
	dotDir := mustMkdir(".mindfs")
	gitChildDir := mustMkdir("frontend-git")
	if err := os.MkdirAll(filepath.Join(gitChildDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitChildDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	markNotGitRepo(t, parent)
	markNotGitRepo(t, hdDir)
	markNotGitRepo(t, qdDir)
	markNotGitRepo(t, releaseDir)
	markNotGitRepo(t, nestedDir)
	markNotGitRepo(t, dotDir)

	var probeCount atomic.Int32
	cleanHd := normalizeProbeRoot(hdDir)
	cleanQd := normalizeProbeRoot(qdDir)
	restoreSvn := SetSvnRunnerForTest(func(_ context.Context, dir string, args ...string) ([]byte, error) {
		probeCount.Add(1)
		joined := strings.Join(args, " ")
		cleanDir := normalizeProbeRoot(dir)
		if cleanDir == cleanHd || cleanDir == cleanQd {
			if strings.HasPrefix(joined, "info --show-item wc-root") {
				return []byte(dir + "\n"), nil
			}
			if strings.HasPrefix(joined, "info --show-item relative-url") {
				if cleanDir == cleanHd {
					return []byte("^/trunk/aizhiyun\n"), nil
				}
				return []byte("^/trunk/Ai%E6%99%BA%E8%BF%90\n"), nil
			}
		}
		return nil, errors.New("exit status 1: svn: E155007: '" + dir + "' is not a working copy")
	})
	defer restoreSvn()

	// Point git probe for frontend-git at a valid bare-minimum fake? Wait: HasRepo invokes real `git -C frontend-git rev-parse --show-toplevel`, which fails if .git only has HEAD without objects/refs. Instead of handcrafting .git internals, mark gitChildDir not a git repo here? No, test real git child if git works, or only test SVN + release + nested + cache! Let's check with an empty objects/refs or test SVN + non-VCS + depth-2 ignore cleanly without requiring `git` objects. Let's create valid minimal `.git` dirs (`objects` and `refs`).
	for _, sub := range []string{".git/objects", ".git/refs"} {
		if err := os.MkdirAll(filepath.Join(gitChildDir, filepath.FromSlash(sub)), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	found := DiscoverSubRepos(context.Background(), parent)
	byName := map[string]SubRepoInfo{}
	for _, item := range found {
		byName[item.Name] = item
	}
	if !byName["hd"].IsSvnRepo || byName["hd"].VcsKind != VcsKindSvn {
		t.Fatalf("missing hd svn subrepo: %+v", found)
	}
	if !byName["qd"].IsSvnRepo || byName["qd"].VcsKind != VcsKindSvn {
		t.Fatalf("missing qd svn subrepo: %+v", found)
	}
	if !byName["frontend-git"].IsGitRepo || byName["frontend-git"].VcsKind != VcsKindGit {
		t.Fatalf("missing frontend-git subrepo: %+v", found)
	}
	if _, ok := byName["release"]; ok {
		t.Fatalf("non-vcs release dir should be excluded: %+v", found)
	}
	if _, ok := byName["nested-svn"]; ok {
		t.Fatalf("depth-2 subdir must not be scanned: %+v", found)
	}
	if _, ok := byName[".mindfs"]; ok {
		t.Fatalf("dot-dir .mindfs must be excluded: %+v", found)
	}

	firstCount := probeCount.Load()
	foundAgain := DiscoverSubRepos(context.Background(), parent)
	if len(foundAgain) != len(found) {
		t.Fatalf("cached subrepos mismatch: %+v vs %+v", foundAgain, found)
	}
	if probeCount.Load() != firstCount {
		t.Fatalf("expected cached DiscoverSubRepos, svn calls grew %d -> %d", firstCount, probeCount.Load())
	}
}

func keys(m map[string]*zip.File) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
