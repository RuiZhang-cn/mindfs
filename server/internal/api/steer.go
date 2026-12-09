package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
)

// TrySteerSessionQueue attempts lossless mid-turn delivery of queued messages for
// runtimes implementing agenttypes.TurnSteerer (`omp`, `cc-remote`, `codex`).
// Unconsumed messages stay in StreamHub.Queue for later tool-boundary retries or
// automatic post-turn dispatch.
func (s *AppContext) TrySteerSessionQueue(rootID, sessionKey string) {
	if s == nil || blank(rootID) || blank(sessionKey) {
		return
	}
	streamHub := s.GetSessionStreamHub()
	if !streamHub.HasSteerableQueuedMessages(sessionKey) {
		return
	}
	steerer, steerMu, recordSteer, ok := usecase.ActiveTurnSteerSession(rootID, sessionKey)
	if !ok || steerer == nil || steerMu == nil {
		return
	}
	steerMu.Lock()
	defer steerMu.Unlock()

	for {
		_, queue, peekOK := streamHub.PeekSteerableQueuedMessages(sessionKey)
		if !peekOK || len(queue) == 0 {
			return
		}
		item := queue[0]
		prompt := usecase.BuildSteerPrompt(item.Content, item.ClientCtx)
		steered, err := steerer.SteerMessage(context.Background(), prompt)
		if err != nil {
			log.Printf("[steer] direct.error root=%s session=%s queue=%s err=%v", rootID, sessionKey, item.ID, err)
			return
		}
		if !steered {
			return
		}
		committed, nextQueue, committedOK := streamHub.CommitSteeredQueuedMessage(sessionKey, item.ID)
		if !committedOK {
			return
		}
		streamHub.BroadcastSessionQueueUpdated(rootID, sessionKey, nextQueue)
		if recordSteer != nil {
			recordSteer(agenttypes.SteeredUserMessage{
				ID:        committed.ID,
				Content:   committed.Content,
				Timestamp: committed.Timestamp,
			})
		}
	}
}

type steerClaimRequest struct {
	Agent          string `json:"agent"`
	AgentSessionID string `json:"agent_session_id"`
	Cwd            string `json:"cwd"`
}

type steerClaimMessage struct {
	ID        string    `json:"id"`
	Content   string    `json:"content"`
	Timestamp time.Time `json:"timestamp"`
}

// handleSessionSteerClaim lets local lifecycle hooks/shims (Antigravity hooks,
// cclaude PowerShell shim) atomically claim queued mid-turn supplements over
// loopback without polling idle sessions or consuming LLM tokens.
func (h *HTTPHandler) handleSessionSteerClaim(w http.ResponseWriter, r *http.Request) {
	if !isDirectLoopbackRequest(r) {
		respondError(w, http.StatusForbidden, errors.New("steer claim endpoint requires direct loopback access"))
		return
	}
	if token := strings.TrimSpace(h.LocalCLIToken); token != "" &&
		subtle.ConstantTimeCompare([]byte(strings.TrimSpace(r.Header.Get(localCLIHeaderName))), []byte(token)) != 1 {
		respondError(w, http.StatusUnauthorized, errInvalidRequest("invalid local cli token"))
		return
	}

	var req steerClaimRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := decoder.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		respondError(w, http.StatusBadRequest, errInvalidRequest(err.Error()))
		return
	}
	if h.AppContext == nil {
		respondJSON(w, http.StatusOK, map[string]any{"messages": []steerClaimMessage{}})
		return
	}

	rootID, sessionKey, steerMu, recordSteer, ok := usecase.FindActiveTurnForSteerClaim(req.Agent, req.AgentSessionID, req.Cwd)
	if !ok || steerMu == nil {
		respondJSON(w, http.StatusOK, map[string]any{"messages": []steerClaimMessage{}})
		return
	}
	steerMu.Lock()
	defer steerMu.Unlock()

	streamHub := h.AppContext.GetSessionStreamHub()
	claimedRootID, claimed, remaining, claimedOK := streamHub.ClaimAllSteerableQueuedMessages(sessionKey)
	if !claimedOK || len(claimed) == 0 {
		respondJSON(w, http.StatusOK, map[string]any{"messages": []steerClaimMessage{}})
		return
	}
	if strings.TrimSpace(claimedRootID) != "" {
		rootID = claimedRootID
	}
	streamHub.BroadcastSessionQueueUpdated(rootID, sessionKey, remaining)

	out := make([]steerClaimMessage, 0, len(claimed))
	for _, item := range claimed {
		out = append(out, steerClaimMessage{
			ID:        item.ID,
			Content:   usecase.BuildSteerPrompt(item.Content, item.ClientCtx),
			Timestamp: item.Timestamp,
		})
		if recordSteer != nil {
			recordSteer(agenttypes.SteeredUserMessage{
				ID:        item.ID,
				Content:   item.Content,
				Timestamp: item.Timestamp,
			})
		}
	}
	respondJSON(w, http.StatusOK, map[string]any{"messages": out})
}
