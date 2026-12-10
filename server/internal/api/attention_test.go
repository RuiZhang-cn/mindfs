package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

func setupAttentionTestApp(t *testing.T) (*AppContext, *HTTPHandler, fs.RootInfo, *session.Manager) {
	t.Helper()
	registry := fs.NewRegistry(filepath.Join(t.TempDir(), "registry.json"))
	root, err := registry.Upsert(t.TempDir())
	if err != nil {
		t.Fatalf("registry.Upsert: %v", err)
	}
	app := &AppContext{Dirs: registry}
	manager, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatalf("GetSessionManager: %v", err)
	}
	t.Cleanup(func() {
		_ = manager.Shutdown()
	})
	handler := &HTTPHandler{AppContext: app}
	return app, handler, root, manager
}

func connectAttentionWSClient(t *testing.T, hub *StreamHub, clientID string) (*websocket.Conn, func()) {
	t.Helper()
	ready := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		hub.RegisterClient(clientID, conn)
		defer hub.UnregisterClient(clientID, conn)
		ready <- struct{}{}
		<-release
	}))
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		server.Close()
		t.Fatalf("dial ws: %v", err)
	}
	<-ready
	cleanup := func() {
		_ = conn.Close()
		close(release)
		server.Close()
	}
	return conn, cleanup
}

func readNextAttentionFrame(t *testing.T, conn *websocket.Conn) map[string]any {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		var frame struct {
			Type    string         `json:"type"`
			Payload map[string]any `json:"payload"`
		}
		if err := conn.ReadJSON(&frame); err != nil {
			t.Fatalf("ReadJSON waiting for session.attention: %v", err)
		}
		if frame.Type == "session.attention" {
			return frame.Payload
		}
	}
}

func TestSessionAttentionLifecyclePermissionAskUserAndAck(t *testing.T) {
	app, handler, root, manager := setupAttentionTestApp(t)
	sess, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Agent: "omp",
		Name:  "Attention Flow",
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	hub := app.GetSessionStreamHub()
	conn, cleanup := connectAttentionWSClient(t, hub, "client-attention-1")
	defer cleanup()

	// 1. Start turn -> running (pending: true)
	app.BroadcastSessionUserMessageAt(root.ID, sess.Key, sess.Type, sess.Name, "omp", "", "", "", "", false, "run checks", time.Now().UTC())
	if got := hub.SessionAttentionState(sess.Key); got != session.AttentionRunning {
		t.Fatalf("after start state = %q, want running", got)
	}
	if !hub.SessionPending(sess.Key) {
		t.Fatal("expected SessionPending=true during active turn")
	}
	frame := readNextAttentionFrame(t, conn)
	if frame["attention_state"] != "running" || frame["pending"] != true {
		t.Fatalf("start attention frame = %#v, want running/pending=true", frame)
	}

	// 2. AskUser tool_call -> waiting_input
	app.BroadcastSessionUpdate(root.ID, sess.Key, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID: "ask-1",
			Kind:   agenttypes.ToolKindAskUser,
			Title:  "ask_question",
			Status: "running",
		},
	})
	if got := hub.SessionAttentionState(sess.Key); got != session.AttentionWaitingInput {
		t.Fatalf("after ask_user tool_call state = %q, want waiting_input", got)
	}
	frame = readNextAttentionFrame(t, conn)
	if frame["attention_state"] != "waiting_input" || frame["pending"] != true {
		t.Fatalf("ask_user frame = %#v, want waiting_input/pending=true", frame)
	}

	// 3. ToolUpdate (mapped to "tool_call_update" by updateToEvent) resolves AskUser -> running
	app.BroadcastSessionUpdate(root.ID, sess.Key, agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{
			CallID: "ask-1",
			Kind:   agenttypes.ToolKindAskUser,
			Title:  "ask_question",
			Status: "complete",
		},
	})
	if got := hub.SessionAttentionState(sess.Key); got != session.AttentionRunning {
		t.Fatalf("after ask_user tool_call_update state = %q, want running", got)
	}
	frame = readNextAttentionFrame(t, conn)
	if frame["attention_state"] != "running" {
		t.Fatalf("after ask_user resolved frame = %#v, want running", frame)
	}

	// 4. Permission approval tool_call -> waiting_input, then update WITHOUT meta flag -> running
	app.BroadcastSessionUpdate(root.ID, sess.Key, agenttypes.Event{
		Type: agenttypes.EventTypeToolCall,
		Data: agenttypes.ToolCall{
			CallID: "perm-1",
			Kind:   agenttypes.ToolKindExecute,
			Title:  "bash",
			Status: "pending",
			Meta:   map[string]any{"permission_request": true},
		},
	})
	if got := hub.SessionAttentionState(sess.Key); got != session.AttentionWaitingInput {
		t.Fatalf("after permission_request state = %q, want waiting_input", got)
	}
	frame = readNextAttentionFrame(t, conn)
	if frame["attention_state"] != "waiting_input" {
		t.Fatalf("permission frame = %#v, want waiting_input", frame)
	}

	app.BroadcastSessionUpdate(root.ID, sess.Key, agenttypes.Event{
		Type: agenttypes.EventTypeToolUpdate,
		Data: agenttypes.ToolCall{
			CallID: "perm-1",
			Kind:   agenttypes.ToolKindExecute,
			Title:  "bash",
			Status: "running",
		},
	})
	if got := hub.SessionAttentionState(sess.Key); got != session.AttentionRunning {
		t.Fatalf("after permission approved tool_update state = %q, want running", got)
	}
	frame = readNextAttentionFrame(t, conn)
	if frame["attention_state"] != "running" {
		t.Fatalf("after permission resolved frame = %#v, want running", frame)
	}

	// 5. Turn completes normally -> done_unread (pending: false)
	app.BroadcastSessionDone(root.ID, sess.Key, "req-1")
	if got := hub.SessionAttentionState(sess.Key); got != session.AttentionDoneUnread {
		t.Fatalf("after BroadcastSessionDone state = %q, want done_unread", got)
	}
	if hub.SessionPending(sess.Key) {
		t.Fatal("expected SessionPending=false after done")
	}
	frame = readNextAttentionFrame(t, conn)
	if frame["attention_state"] != "done_unread" || frame["pending"] != false {
		t.Fatalf("done frame = %#v, want done_unread/pending=false", frame)
	}

	// 6. GET /api/sessions returns attention_state=done_unread and pending=false
	router := handler.Routes()
	listRec := httptest.NewRecorder()
	router.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/sessions?root="+root.ID, nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/sessions status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listResp.Items) != 1 || listResp.Items[0]["attention_state"] != "done_unread" || listResp.Items[0]["pending"] != false {
		t.Fatalf("list items = %#v", listResp.Items)
	}

	// 7. POST /api/sessions/{key}/ack resets done_unread -> idle and broadcasts
	ackRec := httptest.NewRecorder()
	router.ServeHTTP(ackRec, httptest.NewRequest(http.MethodPost, "/api/sessions/"+sess.Key+"/ack?root="+root.ID, nil))
	if ackRec.Code != http.StatusOK {
		t.Fatalf("POST ack status=%d body=%s", ackRec.Code, ackRec.Body.String())
	}
	var ackResp map[string]any
	if err := json.Unmarshal(ackRec.Body.Bytes(), &ackResp); err != nil {
		t.Fatalf("decode ack: %v", err)
	}
	if ackResp["attention_state"] != "idle" || ackResp["pending"] != false {
		t.Fatalf("ack response = %#v", ackResp)
	}
	frame = readNextAttentionFrame(t, conn)
	if frame["attention_state"] != "idle" || frame["pending"] != false {
		t.Fatalf("ack ws frame = %#v, want idle/pending=false", frame)
	}
}

func TestSessionAttentionErrorUnreadGetAckAndUserCancelNoNoise(t *testing.T) {
	app, handler, root, manager := setupAttentionTestApp(t)
	errSess, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Agent: "omp",
		Name:  "Error Flow",
	})
	if err != nil {
		t.Fatalf("Create errSess: %v", err)
	}
	cancelSess, err := manager.Create(context.Background(), session.CreateInput{
		Type:  session.TypeChat,
		Agent: "omp",
		Name:  "Cancel Flow",
	})
	if err != nil {
		t.Fatalf("Create cancelSess: %v", err)
	}
	hub := app.GetSessionStreamHub()
	conn, cleanup := connectAttentionWSClient(t, hub, "client-attention-2")
	defer cleanup()

	// Error turn -> error_unread
	app.BroadcastSessionUserMessageAt(root.ID, errSess.Key, errSess.Type, errSess.Name, "omp", "", "", "", "", false, "boom", time.Now().UTC())
	_ = readNextAttentionFrame(t, conn) // running
	app.BroadcastSessionError(root.ID, errSess.Key, "upstream timeout")
	app.BroadcastSessionDone(root.ID, errSess.Key, "req-err")
	if got := hub.SessionAttentionState(errSess.Key); got != session.AttentionErrorUnread {
		t.Fatalf("errored turn state = %q, want error_unread", got)
	}
	frame := readNextAttentionFrame(t, conn)
	if frame["attention_state"] != "error_unread" {
		t.Fatalf("error done frame = %#v, want error_unread", frame)
	}

	// Opening session with GET /api/sessions/{key}?ack=1 clears error_unread -> idle and broadcasts
	router := handler.Routes()
	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/sessions/"+errSess.Key+"?root="+root.ID+"&ack=1", nil))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET session ack=1 status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	var getResp map[string]any
	if err := json.Unmarshal(getRec.Body.Bytes(), &getResp); err != nil {
		t.Fatalf("decode getResp: %v", err)
	}
	if getResp["attention_state"] != "idle" {
		t.Fatalf("GET session ack=1 attention_state = %v, want idle", getResp["attention_state"])
	}
	frame = readNextAttentionFrame(t, conn)
	if frame["session_key"] != errSess.Key || frame["attention_state"] != "idle" {
		t.Fatalf("GET ack=1 ws frame = %#v, want idle for %s", frame, errSess.Key)
	}

	// User-canceled turn (even if error observed) -> idle (no unread dot!)
	app.BroadcastSessionUserMessageAt(root.ID, cancelSess.Key, cancelSess.Type, cancelSess.Name, "omp", "", "", "", "", false, "stop me", time.Now().UTC())
	_ = readNextAttentionFrame(t, conn) // running
	app.BroadcastSessionError(root.ID, cancelSess.Key, "context canceled")
	app.BroadcastSessionDoneQuiet(root.ID, cancelSess.Key, "req-cancel")
	if got := hub.SessionAttentionState(cancelSess.Key); got != session.AttentionIdle {
		t.Fatalf("user-canceled turn state = %q, want idle", got)
	}
	frame = readNextAttentionFrame(t, conn)
	if frame["session_key"] != cancelSess.Key || frame["attention_state"] != "idle" {
		t.Fatalf("user-canceled ws frame = %#v, want idle", frame)
	}

	// Multi-root list returns attention_state and pending
	app.BroadcastSessionUserMessageAt(root.ID, cancelSess.Key, cancelSess.Type, cancelSess.Name, "omp", "", "", "", "", false, "finish", time.Now().UTC())
	_ = readNextAttentionFrame(t, conn) // running
	app.BroadcastSessionDone(root.ID, cancelSess.Key, "req-done-del")
	_ = readNextAttentionFrame(t, conn) // done_unread

	multiRec := httptest.NewRecorder()
	router.ServeHTTP(multiRec, httptest.NewRequest(http.MethodGet, "/api/sessions?multi_root=1", nil))
	if multiRec.Code != http.StatusOK {
		t.Fatalf("GET multi_root status=%d body=%s", multiRec.Code, multiRec.Body.String())
	}
	var multiResp struct {
		Groups []struct {
			RootID string           `json:"root_id"`
			Items  []map[string]any `json:"items"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(multiRec.Body.Bytes(), &multiResp); err != nil {
		t.Fatalf("decode multi_root: %v", err)
	}
	foundUnread := false
	for _, g := range multiResp.Groups {
		for _, item := range g.Items {
			if item["key"] == cancelSess.Key && item["attention_state"] == "done_unread" && item["pending"] == false {
				foundUnread = true
			}
		}
	}
	if !foundUnread {
		t.Fatalf("expected cancelSess done_unread in multi_root response: %#v", multiResp.Groups)
	}

	// ClearSessionAttention removes lingering attention state (invoked on session delete)
	hub.ClearSessionAttention(cancelSess.Key)
	if got := hub.SessionAttentionState(cancelSess.Key); got != session.AttentionIdle {
		t.Fatalf("cleared session attention state = %q, want idle", got)
	}
}
