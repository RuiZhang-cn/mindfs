package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"

	"mindfs/server/internal/api/usecase"
)

func (h *HTTPHandler) handleOpenInIDEA(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Root   string `json:"root"`
		Path   string `json:"path"`
		Line   int    `json:"line"`
		Column int    `json:"column"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16*1024)
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&input); err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		respondError(w, http.StatusBadRequest, errors.New("invalid request body"))
		return
	}
	out, err := h.service().OpenInIDEA(r.Context(), usecase.OpenInIDEAInput{
		RootID: input.Root,
		Path:   input.Path,
		Line:   input.Line,
		Column: input.Column,
	})
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, os.ErrNotExist):
			status = http.StatusNotFound
		case errors.Is(err, usecase.ErrIDEANotFound):
			status = http.StatusServiceUnavailable
		}
		respondError(w, status, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"path":   out.Path,
		"line":   out.Line,
		"column": out.Column,
	})
}
