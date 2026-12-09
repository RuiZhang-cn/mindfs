package session

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	rootfs "mindfs/server/internal/fs"
)

func TestManagerListSessionBindingsSkipsMissingDBAndReturnsJoinedRows(t *testing.T) {
	emptyDir := t.TempDir()
	emptyMgr := NewManager(rootfs.NewRootInfo("empty", "empty", emptyDir))
	items, err := emptyMgr.ListSessionBindings(context.Background())
	if err != nil {
		t.Fatalf("empty ListSessionBindings: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("empty items = %d, want 0", len(items))
	}
	if _, err := os.Stat(filepath.Join(emptyDir, ".mindfs")); !os.IsNotExist(err) {
		t.Fatalf("ListSessionBindings should not create .mindfs on empty root, stat err = %v", err)
	}

	rootDir := t.TempDir()
	mgr := NewManager(rootfs.NewRootInfo("proj", "proj", rootDir))
	t.Cleanup(func() { _ = mgr.Shutdown() })

	s1, err := mgr.Create(context.Background(), CreateInput{Type: TypeChat, Agent: "omp", Name: "Session One", TaskID: "task_1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.UpsertAgentBinding(context.Background(), AgentBinding{
		SessionKey:     s1.Key,
		Agent:          "omp",
		AgentSessionID: "omp-uuid-1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.UpsertAgentBinding(context.Background(), AgentBinding{
		SessionKey:     s1.Key,
		Agent:          "antigravity",
		AgentSessionID: "agy-uuid-1",
	}); err != nil {
		t.Fatal(err)
	}
	// Session without any agent_session_id binding must not appear.
	if _, err := mgr.Create(context.Background(), CreateInput{Type: TypeChat, Agent: "omp", Name: "Unbound"}); err != nil {
		t.Fatal(err)
	}

	got, err := mgr.ListSessionBindings(context.Background())
	if err != nil {
		t.Fatalf("ListSessionBindings: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2: %#v", len(got), got)
	}
	byAgent := map[string]SessionBindingInfo{}
	for _, item := range got {
		byAgent[item.Agent] = item
	}
	if byAgent["omp"].SessionName != "Session One" || byAgent["omp"].TaskID != "task_1" || byAgent["omp"].AgentSessionID != "omp-uuid-1" {
		t.Fatalf("unexpected omp binding: %#v", byAgent["omp"])
	}
	if byAgent["antigravity"].SessionKey != s1.Key || byAgent["antigravity"].AgentSessionID != "agy-uuid-1" {
		t.Fatalf("unexpected antigravity binding: %#v", byAgent["antigravity"])
	}
}
