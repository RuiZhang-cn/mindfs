package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"mindfs/server/internal/fs"
)

func TestHandleOpenInIDEA(t *testing.T) {
	dir := t.TempDir()
	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	root, err := registry.Upsert(dir)
	if err != nil {
		t.Fatal(err)
	}
	targetFile := filepath.Join(dir, "Demo.java")
	if err := os.WriteFile(targetFile, []byte("class Demo {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeIDEA := filepath.Join(t.TempDir(), "fake-idea.cmd")
	if err := os.WriteFile(fakeIDEA, []byte("@echo off\r\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	app := &AppContext{Dirs: registry}
	t.Cleanup(func() {
		for _, ctx := range app.roots {
			if ctx.Watcher != nil {
				ctx.Watcher.Close()
			}
		}
	})
	handler := (&HTTPHandler{AppContext: app}).Routes()

	post := func(payload map[string]any) (int, map[string]any) {
		t.Helper()
		body, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/file/open-in-idea", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		var decoded map[string]any
		if err := json.Unmarshal(resp.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("invalid json response (%d): %s (%v)", resp.Code, resp.Body.String(), err)
		}
		return resp.Code, decoded
	}

	t.Run("missing path returns 400", func(t *testing.T) {
		status, _ := post(map[string]any{"root": root.ID, "path": ""})
		if status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", status)
		}
	})

	t.Run("missing file returns 404", func(t *testing.T) {
		t.Setenv("MINDFS_IDEA_BIN", fakeIDEA)
		status, _ := post(map[string]any{"root": root.ID, "path": "Missing.java"})
		if status != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", status)
		}
	})

	t.Run("unavailable IDEA returns 503", func(t *testing.T) {
		t.Setenv("MINDFS_IDEA_BIN", filepath.Join(t.TempDir(), "nonexistent.exe"))
		t.Setenv("PATH", "")
		t.Setenv("ProgramFiles", "")
		t.Setenv("LOCALAPPDATA", "")
		status, _ := post(map[string]any{"root": root.ID, "path": "Demo.java"})
		if status != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", status)
		}
	})

	t.Run("valid request returns 200", func(t *testing.T) {
		t.Setenv("MINDFS_IDEA_BIN", fakeIDEA)
		status, payload := post(map[string]any{
			"root": root.ID,
			"path": "Demo.java",
			"line": 12,
		})
		if status != http.StatusOK {
			t.Fatalf("status = %d, payload = %v, want 200", status, payload)
		}
		if ok, _ := payload["ok"].(bool); !ok {
			t.Fatalf("expected ok=true, got %v", payload)
		}
		if gotPath, _ := payload["path"].(string); gotPath != filepath.ToSlash(targetFile) {
			t.Fatalf("path = %q, want %q", gotPath, filepath.ToSlash(targetFile))
		}
		if gotLine, _ := payload["line"].(float64); gotLine != 12 {
			t.Fatalf("line = %v, want 12", payload["line"])
		}
	})
}
