package api

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"mindfs/server/internal/clipboard"
	"mindfs/server/internal/e2ee"
)

func TestHandleClipboardFilesSecurityAndEncoding(t *testing.T) {
	t.Run("rejects non-loopback remote addr", func(t *testing.T) {
		called := false
		handler := (&HTTPHandler{
			AppContext: &AppContext{},
			ClipboardReader: func(context.Context) ([]clipboard.File, error) {
				called = true
				return nil, nil
			},
		}).Routes()

		req := httptest.NewRequest(http.MethodPost, "/api/clipboard/files", nil)
		req.RemoteAddr = "192.168.1.10:54321"
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", resp.Code)
		}
		if called {
			t.Fatal("ClipboardReader must not run for non-loopback requests")
		}
	})

	t.Run("rejects relayed headers even from loopback", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			header string
			value  string
		}{
			{"relayed", "X-MindFS-Relayed", "1"},
			{"forwarded_host", "X-Forwarded-Host", "relay.example.com"},
			{"forwarded_for", "X-Forwarded-For", "10.0.0.1"},
			{"forwarded_proto", "X-Forwarded-Proto", "https"},
			{"forwarded_origin", "X-Forwarded-Origin", "https://relay.example.com"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				called := false
				handler := (&HTTPHandler{
					AppContext: &AppContext{},
					ClipboardReader: func(context.Context) ([]clipboard.File, error) {
						called = true
						return nil, nil
					},
				}).Routes()

				req := httptest.NewRequest(http.MethodPost, "/api/clipboard/files", nil)
				req.RemoteAddr = "127.0.0.1:50000"
				req.Header.Set(tc.header, tc.value)
				resp := httptest.NewRecorder()
				handler.ServeHTTP(resp, req)
				if resp.Code != http.StatusForbidden {
					t.Fatalf("status = %d, want 403", resp.Code)
				}
				if called {
					t.Fatal("ClipboardReader must not run when forwarded/relayed headers are set")
				}
			})
		}
	})

	t.Run("empty clipboard returns 204", func(t *testing.T) {
		handler := (&HTTPHandler{
			AppContext: &AppContext{},
			ClipboardReader: func(context.Context) ([]clipboard.File, error) {
				return nil, nil
			},
		}).Routes()

		req := httptest.NewRequest(http.MethodPost, "/api/clipboard/files", nil)
		req.RemoteAddr = "127.0.0.1:50000"
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", resp.Code)
		}
	})

	t.Run("direct loopback returns MFCF stream", func(t *testing.T) {
		want := []clipboard.File{
			{Name: "wechat_rdp.dat", ModTime: 1700000000123, Data: []byte{0x89, 0x50, 0x4e, 0x47}},
			{Name: "合同.pdf", ModTime: 0, Data: []byte("%PDF-1.7")},
		}
		handler := (&HTTPHandler{
			AppContext: &AppContext{},
			ClipboardReader: func(context.Context) ([]clipboard.File, error) {
				return want, nil
			},
		}).Routes()

		req := httptest.NewRequest(http.MethodPost, "/api/clipboard/files", nil)
		req.RemoteAddr = "[::1]:50000"
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s, want 200", resp.Code, resp.Body.String())
		}
		if ct := resp.Header().Get("Content-Type"); ct != clipboard.ContentType {
			t.Fatalf("Content-Type = %q, want %q", ct, clipboard.ContentType)
		}

		var wantBuf bytes.Buffer
		if err := clipboard.WriteEncodedFiles(&wantBuf, want); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(resp.Body.Bytes(), wantBuf.Bytes()) {
			t.Fatalf("body mismatch: got %x, want %x", resp.Body.Bytes(), wantBuf.Bytes())
		}
	})

	t.Run("maps error statuses", func(t *testing.T) {
		for _, tc := range []struct {
			err  error
			want int
		}{
			{clipboard.ErrFileTooLarge, http.StatusRequestEntityTooLarge},
			{clipboard.ErrTooManyFiles, http.StatusBadRequest},
			{errors.New("clipboard open failed"), http.StatusBadGateway},
		} {
			handler := (&HTTPHandler{
				AppContext: &AppContext{},
				ClipboardReader: func(context.Context) ([]clipboard.File, error) {
					return nil, tc.err
				},
			}).Routes()
			req := httptest.NewRequest(http.MethodPost, "/api/clipboard/files", nil)
			req.RemoteAddr = "127.0.0.1:50000"
			resp := httptest.NewRecorder()
			handler.ServeHTTP(resp, req)
			if resp.Code != tc.want {
				t.Fatalf("err=%v status=%d, want %d", tc.err, resp.Code, tc.want)
			}
		}
	})

	t.Run("enforces E2EE proof when enabled", func(t *testing.T) {
		clientID := "web-test"
		key := []byte("0123456789abcdef0123456789abcdef")
		manager := e2ee.NewManager(e2ee.Config{
			Enabled:       true,
			NodeID:        "node",
			PairingSecret: "secret",
		})
		if _, err := manager.OpenSessionForClient(clientID, e2ee.DerivedKey{Transport: key}); err != nil {
			t.Fatalf("OpenSessionForClient: %v", err)
		}
		handler := (&HTTPHandler{
			AppContext: &AppContext{E2EE: manager},
			ClipboardReader: func(context.Context) ([]clipboard.File, error) {
				return []clipboard.File{{Name: "a.txt", Data: []byte("ok")}}, nil
			},
		}).Routes()

		reqNoProof := httptest.NewRequest(http.MethodPost, "/api/clipboard/files", nil)
		reqNoProof.RemoteAddr = "127.0.0.1:50000"
		respNoProof := httptest.NewRecorder()
		handler.ServeHTTP(respNoProof, reqNoProof)
		if respNoProof.Code != http.StatusUnauthorized {
			t.Fatalf("no proof status = %d, want 401", respNoProof.Code)
		}

		ts := time.Now().UTC().Format(time.RFC3339)
		proof := e2ee.BuildRequestProof(key, http.MethodPost, "/api/clipboard/files", ts, clientID)
		reqProof := httptest.NewRequest(http.MethodPost, "/api/clipboard/files", nil)
		reqProof.RemoteAddr = "127.0.0.1:50000"
		reqProof.Header.Set(clientIDHeaderName, clientID)
		reqProof.Header.Set(e2eeTSHeaderName, ts)
		reqProof.Header.Set(e2eeProofHeaderName, proof)
		respProof := httptest.NewRecorder()
		handler.ServeHTTP(respProof, reqProof)
		if respProof.Code != http.StatusOK {
			t.Fatalf("valid proof status = %d, body = %s, want 200", respProof.Code, respProof.Body.String())
		}
		raw := respProof.Body.Bytes()
		if len(raw) < 9 || string(raw[:4]) != "MFCF" || binary.BigEndian.Uint32(raw[5:9]) != 1 {
			t.Fatalf("unexpected encoded body: %x", raw)
		}
	})
}
