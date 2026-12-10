package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/gitview"
)

// handleGitSvnBackup snapshots locally modified/added files of an SVN working
// copy into <root>/.tmp/svn-backups/svn-backup-<ts>.zip.
func (h *HTTPHandler) handleGitSvnBackup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RootID  string `json:"root"`
		SubRepo string `json:"subrepo"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, errInvalidRequest("invalid json body"))
		return
	}
	rootID := strings.TrimSpace(req.RootID)
	if rootID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root required"))
		return
	}
	root, err := h.AppContext.GetRoot(rootID)
	if err != nil {
		respondError(w, http.StatusNotFound, err)
		return
	}
	targetRoot, cleanSub, err := usecase.ResolveSubRepoRoot(root, req.SubRepo)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	result, err := gitview.CreateSvnBackup(r.Context(), targetRoot.RootPath)
	if err != nil {
		respondError(w, svnBackupErrorStatus(err), err)
		return
	}
	if cleanSub != "" && result.Path != "" {
		result.Path = cleanSub + "/" + result.Path
	}
	respondJSON(w, http.StatusOK, result)
}

func (h *HTTPHandler) handleGitSvnBackupList(w http.ResponseWriter, r *http.Request) {
	rootID := strings.TrimSpace(r.URL.Query().Get("root"))
	subrepo := strings.TrimSpace(r.URL.Query().Get("subrepo"))
	if rootID == "" {
		respondError(w, http.StatusBadRequest, errInvalidRequest("root required"))
		return
	}
	root, err := h.AppContext.GetRoot(rootID)
	if err != nil {
		respondError(w, http.StatusNotFound, err)
		return
	}
	targetRoot, cleanSub, err := usecase.ResolveSubRepoRoot(root, subrepo)
	if err != nil {
		respondError(w, http.StatusBadRequest, err)
		return
	}
	result, err := gitview.ListSvnBackups(r.Context(), targetRoot.RootPath)
	if err != nil {
		respondError(w, svnBackupErrorStatus(err), err)
		return
	}
	if cleanSub != "" {
		for i := range result.Items {
			if result.Items[i].Path != "" {
				result.Items[i].Path = cleanSub + "/" + result.Items[i].Path
			}
		}
	}
	respondJSON(w, http.StatusOK, result)
}

func svnBackupErrorStatus(err error) int {
	switch {
	case errors.Is(err, gitview.ErrNotSvnWorkingCopy), errors.Is(err, gitview.ErrSvnBackupEmpty):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}
