package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"mindfs/server/internal/agent"
	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/e2ee"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

func TestSteerClaimHandlerSecurityAndE2EEBypass(t *testing.T) {
	handler := &HTTPHandler{
		LocalCLIToken: "steer-secret",
		AppContext: &AppContext{
			E2EE: e2ee.NewManager(e2ee.Config{
				Enabled:       true,
				NodeID:        "node-1",
				PairingSecret: "pairing-secret",
			}),
		},
	}
	router := handler.Routes()

	t.Run("rejects non-loopback address (E2EE 401 and plaintext 403)", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/steer/claim", strings.NewReader(`{"agent":"antigravity"}`))
		req.RemoteAddr = "192.0.2.5:12345"
		req.Header.Set(localCLIHeaderName, "steer-secret")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("E2EE status = %d, want 401", w.Code)
		}

		plainRouter := (&HTTPHandler{
			LocalCLIToken: "steer-secret",
			AppContext:    &AppContext{},
		}).Routes()
		plainReq := httptest.NewRequest(http.MethodPost, "/api/sessions/steer/claim", strings.NewReader(`{"agent":"antigravity"}`))
		plainReq.RemoteAddr = "192.0.2.5:12345"
		plainReq.Header.Set(localCLIHeaderName, "steer-secret")
		plainW := httptest.NewRecorder()
		plainRouter.ServeHTTP(plainW, plainReq)
		if plainW.Code != http.StatusForbidden {
			t.Fatalf("plaintext non-loopback status = %d, want 403", plainW.Code)
		}
	})

	t.Run("rejects proxied loopback header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/steer/claim", strings.NewReader(`{"agent":"antigravity"}`))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set(localCLIHeaderName, "steer-secret")
		req.Header.Set("X-MindFS-Relayed", "1")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", w.Code)
		}
	})

	t.Run("rejects wrong token even from loopback", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/steer/claim", strings.NewReader(`{"agent":"antigravity"}`))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set(localCLIHeaderName, "wrong-token")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", w.Code)
		}
	})

	t.Run("allows valid loopback CLI token with E2EE enabled and returns empty messages when idle", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/steer/claim", strings.NewReader(`{"agent":"antigravity","agent_session_id":"conv-missing"}`))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set(localCLIHeaderName, "steer-secret")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s, want 200", w.Code, w.Body.String())
		}
		if w.Header().Get(e2eeHeaderName) != "" {
			t.Fatal("expected plaintext JSON for local CLI steer claim")
		}
		var payload struct {
			Messages []steerClaimMessage `json:"messages"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if len(payload.Messages) != 0 {
			t.Fatalf("messages = %#v, want empty", payload.Messages)
		}
	})
}

func TestStreamHubSteerQueueLifecycle(t *testing.T) {
	hub := NewStreamHub(nil)
	hub.reserveOrQueueSessionMessage("root", "sess-1", "Chat", QueuedUserMessage{
		ID: "orig",
		PendingUserMessage: PendingUserMessage{
			Content:   "start",
			Timestamp: time.Now().UTC(),
		},
	})
	if hub.HasSteerableQueuedMessages("sess-1") {
		t.Fatal("expected empty queue not steerable")
	}

	hub.EnqueueSessionMessage("root", "sess-1", "Chat", QueuedUserMessage{
		ID: "q-1",
		PendingUserMessage: PendingUserMessage{
			Content:   "first supplement",
			Timestamp: time.Now().UTC(),
		},
	})
	hub.EnqueueSessionMessage("root", "sess-1", "Chat", QueuedUserMessage{
		ID: "q-2",
		PendingUserMessage: PendingUserMessage{
			Content:   "second supplement",
			Timestamp: time.Now().UTC(),
		},
	})

	rootID, peeked, ok := hub.PeekSteerableQueuedMessages("sess-1")
	if !ok || rootID != "root" || len(peeked) != 2 {
		t.Fatalf("Peek = (%q, %#v, %t)", rootID, peeked, ok)
	}

	committed, remaining, ok := hub.CommitSteeredQueuedMessage("sess-1", "q-1")
	if !ok || committed.ID != "q-1" || len(remaining) != 1 || remaining[0].ID != "q-2" {
		t.Fatalf("Commit = (%#v, %#v, %t)", committed, remaining, ok)
	}
	if !hub.IsSessionReplying("sess-1") {
		t.Fatal("steered dequeue must keep session turn active")
	}

	_, claimed, left, ok := hub.ClaimAllSteerableQueuedMessages("sess-1")
	if !ok || len(claimed) != 1 || claimed[0].ID != "q-2" || len(left) != 0 {
		t.Fatalf("ClaimAll = (%#v, %#v, %t)", claimed, left, ok)
	}
	if !hub.IsSessionReplying("sess-1") {
		t.Fatal("claim-all must keep session turn active")
	}

	// Frozen queue must block steering and claims.
	hub.EnqueueSessionMessage("root", "sess-1", "Chat", QueuedUserMessage{ID: "q-3"})
	hub.FreezeQueuedSessionMessages("sess-1")
	if hub.HasSteerableQueuedMessages("sess-1") {
		t.Fatal("frozen queue should not be steerable")
	}
	if _, _, _, ok := hub.ClaimAllSteerableQueuedMessages("sess-1"); ok {
		t.Fatal("frozen queue should block ClaimAll")
	}
}

func TestUpdateToEventMapsSteerMessage(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	ev := updateToEvent(agenttypes.Event{
		Type:      agenttypes.EventTypeSteerMessage,
		SessionID: "s-1",
		Data: agenttypes.SteeredUserMessage{
			ID:        "steer-1",
			Content:   "check logs too",
			Timestamp: now,
		},
	})
	if ev == nil || ev.Type != "steer_message" {
		t.Fatalf("ev = %#v, want type steer_message", ev)
	}
}

// Helper ACP process for TestSteerEndToEndNativeAndClaimFallback.
func TestSteerACPProcess(t *testing.T) {
	if os.Getenv("MINDFS_STEER_ACP_HELPER") != "1" {
		return
	}
	mode := os.Getenv("MINDFS_STEER_HELPER_MODE")
	scanner := bufio.NewScanner(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	nextID := 0
	var activePromptID any
	var activeSessionID string
	respond := func(id, result any) {
		_ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	emitUpdate := func(sessionID string, update map[string]any) {
		_ = encoder.Encode(map[string]any{
			"jsonrpc": "2.0",
			"method":  "session/update",
			"params":  map[string]any{"sessionId": sessionID, "update": update},
		})
	}

	for scanner.Scan() {
		var req struct {
			ID     any             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			caps := map[string]any{"loadSession": true}
			result := map[string]any{"protocolVersion": 1, "agentCapabilities": caps}
			if mode == "native" {
				result["_meta"] = map[string]any{"steering": map[string]any{"supported": true}}
			}
			respond(req.ID, result)
		case "session/new":
			nextID++
			respond(req.ID, map[string]any{"sessionId": fmt.Sprintf("steer-acp-%d", nextID)})
		case "session/prompt":
			var params struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(req.Params, &params)
			activePromptID = req.ID
			activeSessionID = params.SessionID
			emitUpdate(params.SessionID, map[string]any{
				"sessionUpdate": "agent_thought_chunk",
				"content":       map[string]any{"type": "text", "text": "thinking before steer"},
			})
			_ = os.WriteFile(os.Getenv("MINDFS_STEER_PROMPT_READY"), []byte(params.SessionID), 0600)
			if mode == "claim" {
				// Simulate a synchronous hook claim cycle (like Antigravity PreInvocation/Stop) once trigger file is removed or wait briefly.
				continue
			}
		case "_session/steering":
			var params struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(req.Params, &params)
			if mode == "native" && activePromptID != nil {
				steeredText := ""
				if len(params.Prompt) > 0 {
					steeredText = params.Prompt[0].Text
				}
				respond(req.ID, map[string]any{"outcome": "injected"})
				emitUpdate(activeSessionID, map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": "Handled steer: " + steeredText},
				})
				respond(activePromptID, map[string]any{"stopReason": "end_turn"})
				activePromptID = nil
			} else {
				respond(req.ID, map[string]any{"outcome": "promptRequired"})
			}
		case "session/cancel":
			if activePromptID != nil {
				respond(activePromptID, map[string]any{"stopReason": "cancelled"})
				activePromptID = nil
			}
		default:
			if req.ID != nil {
				respond(req.ID, map[string]any{})
			}
		}
	}
	os.Exit(0)
}

func TestSteerEndToEndNativeAndClaimFallback(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("native _session/steering consumes queue mid-turn and persists aux steer + thought", func(t *testing.T) {
		registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
		root, err := registry.Upsert(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		readyPath := filepath.Join(t.TempDir(), "prompt-ready")
		pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{
			Name:     "steer-native",
			Protocol: agent.ProtocolACP,
			Command:  executable,
			Args:     []string{"-test.run=^TestSteerACPProcess$"},
			Env: map[string]string{
				"MINDFS_STEER_ACP_HELPER":  "1",
				"MINDFS_STEER_HELPER_MODE": "native",
				"MINDFS_STEER_PROMPT_READY": readyPath,
			},
		}}})
		defer pool.CloseAll()

		app := &AppContext{Dirs: registry, Agents: pool}
		manager, err := app.GetSessionManager(root.ID)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			deadline := time.Now().Add(3 * time.Second)
			for app.GetSessionStreamHub().IsSessionReplying("missing") && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			pool.CloseAll()
			_ = manager.CloseDB()
		})
		sess, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Agent: "steer-native"})
		if err != nil {
			t.Fatal(err)
		}
		hub := app.GetSessionStreamHub()

		wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, upgradeErr := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if upgradeErr != nil {
				return
			}
			defer conn.Close()
			hub.RegisterClient("client-1", conn)
			defer hub.UnregisterClient("client-1", conn)
			hub.BindSessionClient(sess.Key, "client-1")
			for {
				if _, _, readErr := conn.ReadMessage(); readErr != nil {
					return
				}
			}
		}))
		defer wsServer.Close()

		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		ws := &WSHandler{AppContext: app}
		ts := time.Now().UTC()
		if queued := ws.submitSessionMessage(sessionMessageJob{
			RootID: root.ID, Key: sess.Key, RequestID: "turn-1", SessionType: session.TypeChat,
			User: PendingUserMessage{Agent: "steer-native", Content: "initial prompt", Timestamp: ts},
		}); queued {
			t.Fatal("initial turn should not be queued")
		}

		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, statErr := os.Stat(readyPath); statErr == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for active ACP turn")
			}
			time.Sleep(20 * time.Millisecond)
		}

		if queued := ws.submitSessionMessage(sessionMessageJob{
			RootID: root.ID, Key: sess.Key, RequestID: "steer-req-1", SessionType: session.TypeChat,
			User: PendingUserMessage{Agent: "steer-native", Content: "mid-turn supplement", Timestamp: ts.Add(time.Second)},
		}); !queued {
			t.Fatal("expected second message during active turn to enter queue/steer pipeline")
		}

		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		sawSteerStream := false
		for {
			var frame struct {
				Type    string         `json:"type"`
				Payload map[string]any `json:"payload"`
			}
			if err := conn.ReadJSON(&frame); err != nil {
				t.Fatalf("read ws frame: %v", err)
			}
			if frame.Type == "session.stream" {
				if ev, ok := frame.Payload["event"].(map[string]any); ok && ev["type"] == "steer_message" {
					sawSteerStream = true
				}
			}
			if frame.Type == "session.done" {
				break
			}
		}
		if !sawSteerStream {
			t.Fatal("expected steer_message stream broadcast before session.done")
		}

		// Queue should have been drained mid-turn rather than starting a second turn.
		_, queueLeft, _ := hub.queueSnapshot(sess.Key)
		if len(queueLeft) != 0 {
			t.Fatalf("expected empty queue after native steer, got %#v", queueLeft)
		}

		// Verify persisted history kept thought + steer without duplicating a second user exchange.
		deadline = time.Now().Add(5 * time.Second)
		var loaded *session.Session
		var auxMap map[int][]session.ExchangeAux
		for time.Now().Before(deadline) {
			loaded, err = manager.Get(context.Background(), sess.Key, 0)
			if err == nil && loaded != nil && len(loaded.Exchanges) == 2 {
				auxMap, _ = manager.GetExchangeAux(context.Background(), sess.Key, 0)
				if len(auxMap[2]) >= 2 {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		if loaded == nil || len(loaded.Exchanges) != 2 {
			t.Fatalf("exchanges = %#v, want 2 (1 user + 1 agent)", loaded)
		}
		if !strings.Contains(loaded.Exchanges[1].Content, "Handled steer: mid-turn supplement") {
			t.Fatalf("agent reply = %q", loaded.Exchanges[1].Content)
		}
		var sawThought, sawSteerAux bool
		for _, item := range auxMap[2] {
			compacted, kept := session.CompactExchangeAux(item)
			if !kept {
				continue
			}
			if compacted.Thought == "thinking before steer" {
				sawThought = true
			}
			if compacted.Steer != nil && compacted.Steer.Content == "mid-turn supplement" {
				sawSteerAux = true
			}
		}
		if !sawThought || !sawSteerAux {
			t.Fatalf("expected compacted aux to keep thought (%t) and steer (%t), got %#v", sawThought, sawSteerAux, auxMap[2])
		}
		waitIdle := time.Now().Add(3 * time.Second)
		for app.GetSessionStreamHub().IsSessionReplying(sess.Key) && time.Now().Before(waitIdle) {
			time.Sleep(10 * time.Millisecond)
		}
		pool.CloseAll()
		_ = manager.CloseDB()
	})

	t.Run("hook steer claim endpoint atomically claims queued message by agent_session_id", func(t *testing.T) {
		registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
		root, err := registry.Upsert(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		readyPath := filepath.Join(t.TempDir(), "prompt-ready-claim")
		pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{
			Name:     "antigravity",
			Protocol: agent.ProtocolACP,
			Command:  executable,
			Args:     []string{"-test.run=^TestSteerACPProcess$"},
			Env: map[string]string{
				"MINDFS_STEER_ACP_HELPER":   "1",
				"MINDFS_STEER_HELPER_MODE":  "claim",
				"MINDFS_STEER_PROMPT_READY": readyPath,
			},
		}}})
		defer pool.CloseAll()

		app := &AppContext{Dirs: registry, Agents: pool}
		manager, err := app.GetSessionManager(root.ID)
		if err != nil {
			t.Fatal(err)
		}
		sess, err := manager.Create(context.Background(), session.CreateInput{Type: session.TypeChat, Agent: "antigravity"})
		if err != nil {
			t.Fatal(err)
		}
		ws := &WSHandler{AppContext: app}
		ws.submitSessionMessage(sessionMessageJob{
			RootID: root.ID, Key: sess.Key, RequestID: "claim-turn-1", SessionType: session.TypeChat,
			User: PendingUserMessage{Agent: "antigravity", Content: "start task", Timestamp: time.Now().UTC()},
		})

		var agentSessBytes []byte
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			agentSessBytes, err = os.ReadFile(readyPath)
			if err == nil && len(agentSessBytes) > 0 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		agentSessID := strings.TrimSpace(string(agentSessBytes))
		if agentSessID == "" {
			t.Fatal("timed out waiting for agent session id")
		}

		if queued := ws.submitSessionMessage(sessionMessageJob{
			RootID: root.ID, Key: sess.Key, RequestID: "claim-q-1", SessionType: session.TypeChat,
			User: PendingUserMessage{Agent: "antigravity", Content: "hook injected follow-up", Timestamp: time.Now().UTC()},
		}); !queued {
			t.Fatal("expected second message to queue")
		}

		handler := &HTTPHandler{LocalCLIToken: "hook-token", AppContext: app}
		reqBody, _ := json.Marshal(map[string]any{
			"agent":            "antigravity",
			"agent_session_id": agentSessID,
			"cwd":              root.RootPath,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/sessions/steer/claim", strings.NewReader(string(reqBody)))
		req.RemoteAddr = "127.0.0.1:45678"
		req.Header.Set(localCLIHeaderName, "hook-token")
		w := httptest.NewRecorder()
		handler.Routes().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("claim status = %d, body = %s", w.Code, w.Body.String())
		}
		var claimResp struct {
			Messages []steerClaimMessage `json:"messages"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &claimResp); err != nil {
			t.Fatal(err)
		}
		if len(claimResp.Messages) != 1 || claimResp.Messages[0].Content != "hook injected follow-up" {
			t.Fatalf("claimed messages = %#v", claimResp.Messages)
		}
		_, queueLeft, _ := app.GetSessionStreamHub().queueSnapshot(sess.Key)
		if len(queueLeft) != 0 {
			t.Fatalf("expected queue empty after claim, got %#v", queueLeft)
		}

		// Cleanly cancel the helper turn so pool.CloseAll shuts down promptly.
		_ = (&HTTPHandler{AppContext: app}).service().CancelSessionTurn(context.Background(), usecase.CancelSessionTurnInput{
			RootID: root.ID,
			Key:    sess.Key,
		})
		waitDone := time.Now().Add(5 * time.Second)
		for app.GetSessionStreamHub().IsSessionReplying(sess.Key) && time.Now().Before(waitDone) {
			time.Sleep(10 * time.Millisecond)
		}
		pool.CloseAll()
		_ = manager.CloseDB()
	})
}
