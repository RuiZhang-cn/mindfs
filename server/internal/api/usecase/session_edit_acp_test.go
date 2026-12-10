package usecase

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"mindfs/server/internal/agent"
	rootfs "mindfs/server/internal/fs"
	"mindfs/server/internal/session"
)

// Runs as an isolated ACP subprocess for TestEditForksACPSessionWithoutEditedTurn.
func TestEditForkACPHelper(t *testing.T) {
	if os.Getenv("MINDFS_EDIT_FORK_HELPER") != "1" {
		return
	}
	scanner := bufio.NewScanner(os.Stdin)
	encoder := json.NewEncoder(os.Stdout)
	respond := func(id, result any) { _ = encoder.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result}) }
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
			caps := map[string]any{"loadSession": true, "sessionCapabilities": map[string]any{"fork": map[string]any{}}}
			if os.Getenv("MINDFS_EDIT_FORK_SUPPORTED") == "1" {
				caps["_meta"] = map[string]any{"omp.forkDropUserTurns": true}
			}
			respond(req.ID, map[string]any{"protocolVersion": 1, "agentCapabilities": caps})
		case "session/new":
			respond(req.ID, map[string]any{"sessionId": "fresh"})
		case "session/fork":
			_ = os.WriteFile(os.Getenv("MINDFS_EDIT_FORK_LOG"), req.Params, 0o600)
			respond(req.ID, map[string]any{"sessionId": "forked"})
		default:
			if req.ID != nil {
				respond(req.ID, map[string]any{})
			}
		}
	}
	os.Exit(0)
}

func TestEditForksACPSessionWithoutEditedTurn(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		supported bool
		wantID    string
		wantSeq   int
	}{
		{"omp fork extension", true, "forked", 2},
		{"plain ACP agent", false, "fresh", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := rootfs.NewRootInfo("edit", "edit", t.TempDir())
			m := newSessionManager(t, root)
			s, err := m.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "omp"})
			if err != nil {
				t.Fatal(err)
			}
			for i, text := range []string{"first", "answer", "wrong", "reply"} {
				role := "user"
				if i%2 == 1 {
					role = "agent"
				}
				if err := m.AddExchangeForAgent(ctx, s, role, text, "omp", "", "", ""); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.UpdateAgentState(ctx, s, "omp", 4, "native"); err != nil {
				t.Fatal(err)
			}
			forkLog := filepath.Join(t.TempDir(), "fork.json")
			supported := "0"
			if tc.supported {
				supported = "1"
			}
			pool := agent.NewPool(agent.Config{Agents: []agent.Definition{{
				Name: "omp", Protocol: agent.ProtocolACP, Command: executable,
				Args: []string{"-test.run=^TestEditForkACPHelper$"},
				Env:  map[string]string{"MINDFS_EDIT_FORK_HELPER": "1", "MINDFS_EDIT_FORK_SUPPORTED": supported, "MINDFS_EDIT_FORK_LOG": forkLog},
			}}})
			defer pool.CloseAll()
			uc := Service{Registry: &editTestRegistry{commandTestRegistry: &commandTestRegistry{root: root, manager: m}, pool: pool}}
			target := s.Exchanges[2]
			updated, _, err := uc.PrepareEditedSession(ctx, EditSessionMessageInput{RootID: root.ID, Key: s.Key, Seq: target.Seq, OriginalContent: target.Content, OriginalTimestamp: target.Timestamp})
			if err != nil {
				t.Fatal(err)
			}
			binding, err := m.FindAgentBinding(ctx, s.Key, "omp")
			if err != nil || binding == nil || binding.AgentSessionID != tc.wantID || binding.AgentCtxSeq != tc.wantSeq {
				t.Fatalf("binding=%+v err=%v", binding, err)
			}
			if tc.supported {
				var params struct {
					SessionID string         `json:"sessionId"`
					Meta      map[string]any `json:"_meta"`
				}
				raw, err := os.ReadFile(forkLog)
				if err != nil || json.Unmarshal(raw, &params) != nil || params.SessionID != "native" || params.Meta["omp.forkDropUserTurns"] != float64(1) {
					t.Fatalf("fork request %s: %v", raw, err)
				}
			}
			// A forked agent already holds the kept history: the next prompt must not
			// ask it to re-read the exchange log.
			hint := prependSwitchHint(BuildPromptInput{Session: updated, Manager: m, Agent: "omp"}, "next") != "next"
			if hint != !tc.supported {
				t.Fatalf("context recovery hint present=%v", hint)
			}
		})
	}
}
