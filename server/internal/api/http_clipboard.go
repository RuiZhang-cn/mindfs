package api

import (
	"errors"
	"net"
	"net/http"
	"strings"

	"mindfs/server/internal/clipboard"
)

func isDirectLoopbackRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	for _, header := range []string{
		"X-MindFS-Relayed",
		"X-Forwarded-For",
		"X-Forwarded-Host",
		"X-Forwarded-Proto",
		"X-Forwarded-Origin",
	} {
		if strings.TrimSpace(r.Header.Get(header)) != "" {
			return false
		}
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (h *HTTPHandler) handleClipboardFiles(w http.ResponseWriter, r *http.Request) {
	if !isDirectLoopbackRequest(r) {
		respondError(w, http.StatusForbidden, errors.New("clipboard endpoint requires direct loopback access"))
		return
	}
	if _, err := h.requireRequestProof(r); err != nil {
		respondError(w, http.StatusUnauthorized, err)
		return
	}

	reader := h.ClipboardReader
	if reader == nil {
		reader = clipboard.ReadVirtualFiles
	}
	files, err := reader(r.Context())
	if err != nil {
		switch {
		case errors.Is(err, clipboard.ErrFileTooLarge):
			respondError(w, http.StatusRequestEntityTooLarge, err)
		case errors.Is(err, clipboard.ErrTooManyFiles):
			respondError(w, http.StatusBadRequest, err)
		default:
			respondError(w, http.StatusBadGateway, err)
		}
		return
	}
	if len(files) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	w.Header().Set("Content-Type", clipboard.ContentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = clipboard.WriteEncodedFiles(w, files)
}
