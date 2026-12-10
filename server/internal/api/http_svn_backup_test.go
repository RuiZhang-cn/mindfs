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
<entry path="todo.txt"><wc-status item="unversioned" props="none"></wc-status></entry>
<entry path="removed.txt"><wc-status item="deleted" props="none" revision="3"></wc-status></entry>
</target></status>`

func TestHTTPSvnBackup(t *testing.T) {
	svnDir := t.TempDir()
	plainDir := t.TempDir()
	for rel, content := range map[string]string{
		"src/main.go":   "package main\n",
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
		case strings.HasPrefix(joined, "status --xml"):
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
	for _, want := range []string{"src/main.go", "todo.txt", "manifest.json"} {
		if !names[want] {
			t.Errorf("zip missing %s: %v", want, names)
		}
	}
	for name := range names {
		if strings.Contains(name, ".svn") || name == "untouched.txt" || name == "removed.txt" {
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
