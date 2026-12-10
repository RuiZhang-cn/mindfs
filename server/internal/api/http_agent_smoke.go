package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"mindfs/server/internal/agent"
)

type agentSmokeRequest struct {
	Agent string `json:"agent"`
}

func (h *HTTPHandler) handleAgentSmoke(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.AppContext == nil || h.AppContext.GetAgentPool() == nil {
		respondError(w, http.StatusServiceUnavailable, errInvalidRequest("agent pool not configured"))
		return
	}

	var req agentSmokeRequest
	if r.Body != nil {
		dec := json.NewDecoder(io.LimitReader(r.Body, maxJSONRequestBytes))
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			respondError(w, http.StatusBadRequest, errInvalidRequest("invalid request body"))
			return
		}
	}

	pool := h.AppContext.GetAgentPool()
	prober := h.AppContext.GetProber()
	agentName := strings.TrimSpace(req.Agent)

	smokeAll := agentName == ""
	if !smokeAll && strings.EqualFold(agentName, "all") {
		if _, exists := pool.Config().GetAgent(agentName); !exists {
			smokeAll = true
		}
	}

	if smokeAll {
		summary := pool.SmokeAllACP(r.Context(), prober, agent.DefaultACPSmokeTimeout)
		for _, item := range summary.Results {
			h.AppContext.BroadcastAgentStatusChanged(item.Agent)
		}
		respondJSON(w, http.StatusOK, summary)
		return
	}

	result, err := pool.SmokeACP(r.Context(), agentName, prober, agent.DefaultACPSmokeTimeout)
	if err != nil {
		status := http.StatusBadRequest
		if !errors.Is(err, agent.ErrAgentNotConfigured) && !errors.Is(err, agent.ErrAgentNotACP) {
			status = http.StatusServiceUnavailable
		}
		respondError(w, status, err)
		return
	}
	h.AppContext.BroadcastAgentStatusChanged(agentName)
	respondJSON(w, http.StatusOK, result)
}
