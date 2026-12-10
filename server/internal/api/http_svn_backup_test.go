package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/gitview"
)

const httpSvnBackupStatusXML = `<?xml version="1.0" encoding="UTF-8"?>
<status><target path=".">
<entry path="src\main.go"><wc-status item="modified" props="none" revision="3"></wc-status></entry>
<entry path="docs\new.md"><wc-status item="added" props="none" revision="-1"></wc-status></entry>
<entry path="todo.txt"><wc-status item="unversioned" props="none"></wc-status></entry>
<entry path="removed.txt"><wc-status item="deleted" props="none" revision="3"></wc-status></entry>
</target></status>`

func TestHTTPSvnBackup(t *testing.T) {
	svnDir := t.TempDir()
	plainDir := t.TempDir()
	for rel, content := range map[string]string{
		"src/main.go":   "package main\n",
		"docs/new.md":   "# new\n",
		"todo.txt":      "remember\n",
		".svn/wc.db":    "never read",
		"untouched.txt": "clean\n",
	} {
		path := filepath.Join(svnDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	svnRoot, err := registry.Upsert(svnDir)
	if err != nil {
		t.Fatal(err)
	}
	plainRoot, err := registry.Upsert(plainDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gitview.MarkNotGitRepoForTest(svnRoot.RootPath))
	t.Cleanup(gitview.MarkNotGitRepoForTest(plainRoot.RootPath))

	svnClean := filepath.Clean(svnRoot.RootPath)
	if resolved, err := filepath.EvalSymlinks(svnClean); err == nil {
		svnClean = filepath.Clean(resolved)
	}
	restore := gitview.SetSvnRunnerForTest(func(_ context.Context, dir string, args ...string) ([]byte, error) {
		if filepath.Clean(dir) != svnClean {
			return nil, errors.New("exit status 1: svn: E155007: '" + dir + "' is not a working copy")
		}
		joined := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(joined, "info --show-item wc-root"):
			return []byte(dir + "\n"), nil
		case strings.HasPrefix(joined, "info --show-item relative-url"):
			return []byte("^/trunk\n"), nil
		case strings.HasPrefix(joined, "status -q --xml"), strings.HasPrefix(joined, "status --xml"):
			return []byte(httpSvnBackupStatusXML), nil
		}
		return nil, errors.New("unexpected svn args: " + joined)
	})
	t.Cleanup(restore)

	handler := (&HTTPHandler{AppContext: &AppContext{Dirs: registry}}).Routes()
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/git/svn-backup", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "127.0.0.1:50000"
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		return resp
	}

	resp := post(`{"root":"` + svnRoot.ID + `"}`)
	if resp.Code != http.StatusOK {
		t.Fatalf("backup status = %d, body = %s", resp.Code, resp.Body.String())
	}
	var result gitview.SvnBackupResult
	if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.VcsKind != "svn" || result.FileCount != 2 || !strings.HasPrefix(result.Path, ".tmp/svn-backups/svn-backup-") || !strings.HasSuffix(result.Path, ".zip") {
		t.Fatalf("unexpected result: %+v", result)
	}
	archive, err := zip.OpenReader(filepath.Join(svnRoot.RootPath, filepath.FromSlash(result.Path)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	names := map[string]bool{}
	for _, file := range archive.File {
		names[file.Name] = true
	}
	archive.Close()
	for _, want := range []string{"src/main.go", "docs/new.md", "manifest.json"} {
		if !names[want] {
			t.Errorf("zip missing %s: %v", want, names)
		}
	}
	for name := range names {
		if strings.Contains(name, ".svn") || name == "untouched.txt" || name == "removed.txt" || name == "todo.txt" {
			t.Errorf("zip must not contain %s", name)
		}
	}

	listReq := httptest.NewRequest(http.MethodGet, "/api/git/svn-backups?root="+svnRoot.ID, nil)
	listReq.RemoteAddr = "127.0.0.1:50000"
	listResp := httptest.NewRecorder()
	handler.ServeHTTP(listResp, listReq)
	if listResp.Code != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", listResp.Code, listResp.Body.String())
	}
	var list gitview.SvnBackupListResult
	if err := json.Unmarshal(listResp.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].Path != result.Path {
		t.Fatalf("unexpected list: %+v", list)
	}

	if resp := post(`{"root":""}`); resp.Code != http.StatusBadRequest {
		t.Fatalf("missing root status = %d", resp.Code)
	}
	if resp := post(`not json`); resp.Code != http.StatusBadRequest {
		t.Fatalf("invalid body status = %d", resp.Code)
	}
	if resp := post(`{"root":"` + plainRoot.ID + `"}`); resp.Code != http.StatusBadRequest {
		t.Fatalf("non-svn root status = %d, body = %s", resp.Code, resp.Body.String())
	}
}

func TestHTTPSubRepoDiscoveryAndRouting(t *testing.T) {
	wrapperDir := t.TempDir()
	for rel, content := range map[string]string{
		"hd/src/main.go": "package main\n",
		"qd/index.html":  "<html></html>\n",
		"release/note":   "plain\n",
	} {
		path := filepath.Join(wrapperDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	hdDir := filepath.Join(wrapperDir, "hd")
	qdDir := filepath.Join(wrapperDir, "qd")
	releaseDir := filepath.Join(wrapperDir, "release")

	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	wrapperRoot, err := registry.Upsert(wrapperDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gitview.MarkNotGitRepoForTest(wrapperRoot.RootPath))
	t.Cleanup(gitview.MarkNotGitRepoForTest(hdDir))
	t.Cleanup(gitview.MarkNotGitRepoForTest(qdDir))
	t.Cleanup(gitview.MarkNotGitRepoForTest(releaseDir))

	norm := func(p string) string {
		c := filepath.Clean(p)
		if r, err := filepath.EvalSymlinks(c); err == nil {
			return filepath.Clean(r)
		}
		return c
	}
	hdNorm := norm(hdDir)
	qdNorm := norm(qdDir)

	restore := gitview.SetSvnRunnerForTest(func(_ context.Context, dir string, args ...string) ([]byte, error) {
		cleanDir := norm(dir)
		joined := strings.Join(args, " ")
		if cleanDir != hdNorm && cleanDir != qdNorm {
			return nil, errors.New("exit status 1: svn: E155007: '" + dir + "' is not a working copy")
		}
		switch {
		case strings.HasPrefix(joined, "info --show-item wc-root"):
			return []byte(dir + "\n"), nil
		case strings.HasPrefix(joined, "info --show-item relative-url"):
			if cleanDir == hdNorm {
				return []byte("^/trunk/aizhiyun\n"), nil
			}
			return []byte("^/trunk/Ai%E6%99%BA%E8%BF%90\n"), nil
		case strings.HasPrefix(joined, "status -q --xml"), strings.HasPrefix(joined, "status --xml"):
			if cleanDir == hdNorm {
				return []byte(`<?xml version="1.0"?><status><target path="."><entry path="src\main.go"><wc-status item="modified" props="none" revision="1"></wc-status></entry></target></status>`), nil
			}
			return []byte(`<?xml version="1.0"?><status><target path="."><entry path="index.html"><wc-status item="modified" props="none" revision="2"></wc-status></entry></target></status>`), nil
		case strings.HasPrefix(joined, "diff --non-interactive --internal-diff"):
			if cleanDir == hdNorm {
				return []byte("Index: src/main.go\n===================================================================\n--- src/main.go\t(revision 1)\n+++ src/main.go\t(working copy)\n@@ -1 +1 @@\n-old\n+new\n"), nil
			}
			return nil, nil
		}
		return nil, errors.New("unexpected svn args: " + joined)
	})
	t.Cleanup(restore)

	handler := (&HTTPHandler{AppContext: &AppContext{Dirs: registry}}).Routes()
	doReq := func(method, url, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, url, bytes.NewBufferString(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.RemoteAddr = "127.0.0.1:50000"
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		return resp
	}

	dirsResp := doReq(http.MethodGet, "/api/dirs", "")
	if dirsResp.Code != http.StatusOK {
		t.Fatalf("/api/dirs status = %d, body = %s", dirsResp.Code, dirsResp.Body.String())
	}
	var dirsPayload []struct {
		ID       string                `json:"id"`
		IsGit    bool                  `json:"is_git_repo"`
		IsSvn    bool                  `json:"is_svn_repo"`
		SubRepos []gitview.SubRepoInfo `json:"sub_repos"`
	}
	if err := json.Unmarshal(dirsResp.Body.Bytes(), &dirsPayload); err != nil {
		t.Fatal(err)
	}
	if len(dirsPayload) != 1 || dirsPayload[0].IsGit || dirsPayload[0].IsSvn || len(dirsPayload[0].SubRepos) != 2 {
		t.Fatalf("unexpected /api/dirs payload: %+v", dirsPayload)
	}

	statusResp := doReq(http.MethodGet, "/api/git/status?root="+wrapperRoot.ID+"&subrepo=hd", "")
	if statusResp.Code != http.StatusOK {
		t.Fatalf("subrepo status = %d, body = %s", statusResp.Code, statusResp.Body.String())
	}
	var statusPayload gitview.StatusResult
	if err := json.Unmarshal(statusResp.Body.Bytes(), &statusPayload); err != nil {
		t.Fatal(err)
	}
	if !statusPayload.Available || statusPayload.Branch != "^/trunk/aizhiyun" || len(statusPayload.Items) != 1 || statusPayload.Items[0].Path != "src/main.go" {
		t.Fatalf("unexpected subrepo status payload: %+v", statusPayload)
	}

	diffResp := doReq(http.MethodGet, "/api/git/diff?root="+wrapperRoot.ID+"&subrepo=hd&path=src/main.go", "")
	if diffResp.Code != http.StatusOK {
		t.Fatalf("subrepo diff = %d, body = %s", diffResp.Code, diffResp.Body.String())
	}
	var diffPayload gitview.DiffResult
	if err := json.Unmarshal(diffResp.Body.Bytes(), &diffPayload); err != nil {
		t.Fatal(err)
	}
	if diffPayload.Path != "src/main.go" || diffPayload.DisplayPath != "hd/src/main.go" {
		t.Fatalf("unexpected subrepo diff payload: %+v", diffPayload)
	}

	backupResp := doReq(http.MethodPost, "/api/git/svn-backup", `{"root":"`+wrapperRoot.ID+`","subrepo":"hd"}`)
	if backupResp.Code != http.StatusOK {
		t.Fatalf("subrepo backup = %d, body = %s", backupResp.Code, backupResp.Body.String())
	}
	var backupPayload gitview.SvnBackupResult
	if err := json.Unmarshal(backupResp.Body.Bytes(), &backupPayload); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(backupPayload.Path, "hd/.tmp/svn-backups/svn-backup-") {
		t.Fatalf("expected prefixed backup path, got %+v", backupPayload)
	}

	for _, bad := range []string{"../evil", ".svn", "hd/src", "missing"} {
		badResp := doReq(http.MethodGet, "/api/git/status?root="+wrapperRoot.ID+"&subrepo="+bad, "")
		if badResp.Code != http.StatusBadRequest {
			t.Fatalf("bad subrepo %q should return 400, got %d (%s)", bad, badResp.Code, badResp.Body.String())
		}
	}
}
