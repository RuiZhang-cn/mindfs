package llmstat

import (
	"context"
	"database/sql"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func pbTag(field int, wt int) []byte {
	var buf [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(buf[:], uint64((field<<3)|wt))
	return buf[:n]
}

func pbVarint(field int, v uint64) []byte {
	var buf [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(buf[:], v)
	return append(pbTag(field, 0), buf[:n]...)
}

func pbBytes(field int, data []byte) []byte {
	var lenBuf [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(lenBuf[:], uint64(len(data)))
	out := make([]byte, 0, len(pbTag(field, 2))+n+len(data))
	out = append(out, pbTag(field, 2)...)
	out = append(out, lenBuf[:n]...)
	out = append(out, data...)
	return out
}

func pbStr(field int, s string) []byte {
	return pbBytes(field, []byte(s))
}

func pbMsg(field int, parts ...[]byte) []byte {
	var body []byte
	for _, p := range parts {
		body = append(body, p...)
	}
	return pbBytes(field, body)
}

func pbTS(sec, nanos int64) []byte {
	var out []byte
	out = append(out, pbVarint(1, uint64(sec))...)
	out = append(out, pbVarint(2, uint64(nanos))...)
	return out
}

func createSyntheticAgyDB(t *testing.T, dir, convID string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, convID+".db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for _, ddl := range []string{
		`CREATE TABLE trajectory_meta (trajectory_id TEXT PRIMARY KEY, cascade_id TEXT, trajectory_type INTEGER, source INTEGER)`,
		`CREATE TABLE trajectory_metadata_blob (id TEXT PRIMARY KEY, data BLOB)`,
		`CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER NOT NULL DEFAULT 0, status INTEGER NOT NULL DEFAULT 0, has_subtrajectory NUMERIC NOT NULL DEFAULT false, metadata BLOB, error_details BLOB, permissions BLOB, task_details BLOB, render_info BLOB, step_payload BLOB, step_format INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE gen_metadata (idx INTEGER PRIMARY KEY, data BLOB, size INTEGER NOT NULL DEFAULT 0)`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatal(err)
		}
	}

	// Workspace: probe path first, real workspace second (must pick real workspace).
	tBlob := append(
		pbStr(7, "file:///C:/Users/admin/AppData/Local/Temp/mindfs-agent-probe/antigravity"),
		pbStr(7, "file:///C:/xiangmu/MindFS-OMP")...,
	)
	if _, err := db.Exec(`INSERT INTO trajectory_metadata_blob (id, data) VALUES ('main', ?)`, tBlob); err != nil {
		t.Fatal(err)
	}

	// Step 1: assistant response linked to bot-1 at sec 1795080500.
	step1Meta := append(
		pbBytes(1, pbTS(1795080500, 0)),
		append(
			pbBytes(6, pbTS(1795080501, 200_000_000)),
			append(
				pbBytes(7, pbTS(1795080503, 500_000_000)),
				pbBytes(9, pbStr(7, "bot-1"))...,
			)...,
		)...,
	)
	if _, err := db.Exec(`INSERT INTO steps (idx, step_type, status, metadata) VALUES (1, 15, 3, ?)`, step1Meta); err != nil {
		t.Fatal(err)
	}

	// Step 2: tool failure (step_type=132, status=7) must NOT count as LLM error.
	toolErrMeta := pbBytes(1, pbTS(1795080510, 0))
	if _, err := db.Exec(`INSERT INTO steps (idx, step_type, status, metadata, error_details) VALUES (2, 132, 7, ?, ?)`,
		toolErrMeta, pbStr(2, "file does not exist")); err != nil {
		t.Fatal(err)
	}

	// Step 3: consumed error step paired with gen_metadata idx=1 (last_step_index=2).
	errMeta3 := pbBytes(1, pbTS(1795080520, 0))
	errPayload3 := pbMsg(24, pbMsg(3, pbStr(1, "There was a network issue connecting to the server.")))
	if _, err := db.Exec(`INSERT INTO steps (idx, step_type, status, metadata, step_payload) VALUES (3, 17, 3, ?, ?)`,
		errMeta3, errPayload3); err != nil {
		t.Fatal(err)
	}

	// Step 4: standalone unconsumed LLM stream interruption (step_type=17).
	errMeta4 := pbBytes(1, pbTS(1795080530, 0))
	errPayload4 := pbMsg(24, pbMsg(3, pbStr(2, "API error (attempt 1): The stream was interrupted.")))
	if _, err := db.Exec(`INSERT INTO steps (idx, step_type, status, metadata, step_payload) VALUES (4, 17, 3, ?, ?)`,
		errMeta4, errPayload4); err != nil {
		t.Fatal(err)
	}

	// gen_metadata 0: successful turn with input=11183, output=815, cacheRead=45000, reasoning=744.
	gen0Inner := append(
		pbMsg(4,
			pbVarint(1, 1537), // model enum (NOT cacheRead!)
			pbVarint(2, 11183),
			pbVarint(3, 815),
			pbVarint(5, 45000),
			pbStr(7, "bot-1"),
			pbVarint(9, 744),
		),
		append(
			pbBytes(11, pbTS(1, 200_000_000)),
			append(
				pbBytes(12, pbTS(2, 300_000_000)),
				pbStr(19, "gemini-pro-orchestrator-neon")...,
			)...,
		)...,
	)
	if _, err := db.Exec(`INSERT INTO gen_metadata (idx, data) VALUES (0, ?)`, pbBytes(1, gen0Inner)); err != nil {
		t.Fatal(err)
	}

	// gen_metadata 1: TLS timeout error referencing last_step_index=2 (consumes step 3).
	gen1Inner := append(
		pbStr(19, "gemini-pro-orchestrator-neon"),
		append(
			pbMsg(20, pbStr(1, "last_step_index"), pbStr(2, "2")),
			pbMsg(17, pbStr(3, `request failed: net/http: TLS handshake timeout with Bearer sk-secret-123456789`))...,
		)...,
	)
	if _, err := db.Exec(`INSERT INTO gen_metadata (idx, data) VALUES (1, ?)`, pbBytes(1, gen1Inner)); err != nil {
		t.Fatal(err)
	}

	return dbPath
}

func TestIngestAntigravityAndSubscriptionSemantics(t *testing.T) {
	store, _ := newTestStore(t)
	agyDir := filepath.Join(t.TempDir(), "agy-convs")
	store.SetAgyConversationsDir(agyDir)
	convID := "e31412a3-d067-4044-80e2-32d18b83062b"
	createSyntheticAgyDB(t, agyDir, convID)
	store.now = func() time.Time { return time.Unix(1795080600, 0).UTC() }

	res, err := store.Ingest(context.Background())
	if err != nil {
		t.Fatalf("Ingest: %v", err)
	}
	// 1 success + 1 gen error + 1 unconsumed step_type=17 error = 3 (step 3 consumed, tool step 2 ignored).
	if res.Inserted != 3 {
		t.Fatalf("inserted = %d, want 3", res.Inserted)
	}
	// Second pass must be idempotent.
	again, err := store.Ingest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if again.Inserted != 0 {
		t.Fatalf("second pass inserted = %d, want 0", again.Inserted)
	}

	from := time.Unix(1795080000, 0).UTC()
	to := time.Unix(1795081000, 0).UTC()
	ov, err := store.Overview(context.Background(), Filter{From: from, To: to})
	if err != nil {
		t.Fatal(err)
	}
	if ov.Overall.Requests != 3 || ov.Overall.Errors != 2 || ov.Overall.Timeouts != 1 {
		t.Fatalf("overall = %+v, want 3 req / 2 err / 1 timeout", ov.Overall)
	}
	if ov.Overall.Unpriced != 0 {
		t.Fatalf("antigravity must not count as unpriced: got %d", ov.Overall.Unpriced)
	}
	if ov.Overall.Tokens.Input != 11183 || ov.Overall.Tokens.Output != 815 || ov.Overall.Tokens.CacheRead != 45000 {
		t.Fatalf("tokens = %+v", ov.Overall.Tokens)
	}
	if len(ov.ByProvider) != 1 || !ov.ByProvider[0].Subscription {
		t.Fatalf("ByProvider = %+v, want Subscription=true", ov.ByProvider)
	}
	if ov.ByProvider[0].TTFTMsP50 != 1200 || ov.ByProvider[0].DurationMsP50 != 3500 {
		t.Fatalf("ttft/dur = %d/%d, want 1200/3500", ov.ByProvider[0].TTFTMsP50, ov.ByProvider[0].DurationMsP50)
	}

	// status=unpriced must NOT return antigravity rows.
	unpricedRows, _, err := store.Requests(context.Background(), RequestQuery{
		Filter: Filter{From: from, To: to},
		Status: "unpriced",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(unpricedRows) != 0 {
		t.Fatalf("unpriced filter returned %d antigravity rows, want 0", len(unpricedRows))
	}

	// Verify folder skipped probe path and secret was redacted.
	allRows, _, err := store.Requests(context.Background(), RequestQuery{Filter: Filter{From: from, To: to}})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range allRows {
		if r.Folder != `C:\xiangmu\MindFS-OMP` {
			t.Fatalf("folder = %q, want C:\\xiangmu\\MindFS-OMP", r.Folder)
		}
		if r.ID == "agy:"+convID+":gen:1" && r.ErrorMessage != "request failed: net/http: TLS handshake timeout with ***" {
			t.Fatalf("error message = %q", r.ErrorMessage)
		}
	}

	// Verify CompactionAdvice ignores source='antigravity'.
	rows, _, err := store.loadAdviceRows(context.Background(), from.UnixMilli(), to.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("CompactionAdvice loaded %d antigravity rows, want 0", len(rows))
	}
}

func TestSessionsResolutionForksSubagentsAndMixedAgents(t *testing.T) {
	store, sessions := newTestStore(t)
	store.now = func() time.Time { return time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC) }

	// 1. Edit-fork chain: ancestor A (unbound) -> child B (bound to MindFS session "s-edit").
	uuidA := "01a1e000-0000-7000-8000-000000000001"
	uuidB := "01a1e000-0000-7000-8000-000000000002"
	// 2. Explicit fork: B -> C, where C IS bound to a separate MindFS session "s-fork".
	uuidC := "01a1e000-0000-7000-8000-000000000003"
	// 3. Title rename temp session (must be hidden by default).
	uuidTitle := "01a1e000-0000-7000-8000-000000000004"
	// 4. External CLI session (unbound).
	uuidExt := "01a1e000-0000-7000-8000-000000000005"

	writeFile(t, filepath.Join(sessions, "2026-11-16T10-00-00-000Z_"+uuidA+".jsonl"),
		`{"type":"session","version":3,"id":"`+uuidA+`","timestamp":"2026-11-16T10:00:00.000Z","cwd":"C:\\work\\demo"}`+"\n"+
			`{"type":"message","id":"m-a1","timestamp":1794823200000,"message":{"role":"assistant","provider":"nexav","model":"deepseek-v4.1-flash","usage":{"input":100,"output":20,"cost":{"total":0.01}},"stopReason":"stop","timestamp":1794823200000}}`+"\n")

	writeFile(t, filepath.Join(sessions, "2026-11-16T10-05-00-000Z_"+uuidB+".jsonl"),
		`{"type":"session","version":3,"id":"`+uuidB+`","timestamp":"2026-11-16T10:05:00.000Z","cwd":"C:\\work\\demo","parentSession":"C:\\sessions\\2026-11-16T10-00-00-000Z_`+uuidA+`.jsonl"}`+"\n"+
			`{"type":"message","id":"m-b1","timestamp":1794823500000,"message":{"role":"assistant","provider":"hualong","model":"claude-opus-5-5","usage":{"input":200,"output":40,"cost":{"total":0.05}},"stopReason":"stop","timestamp":1794823500000}}`+"\n")

	// Subagent under uuidB must roll up into uuidB ("s-edit").
	subDir := filepath.Join(sessions, "2026-11-16T10-05-00-000Z_"+uuidB)
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(subDir, "task-1.jsonl"),
		`{"type":"session","version":3,"id":"sub-ignored","timestamp":"2026-11-16T10:06:00.000Z","cwd":"C:\\work\\demo"}`+"\n"+
			`{"type":"message","id":"m-sub1","timestamp":1794823560000,"message":{"role":"assistant","provider":"nexav","model":"deepseek-v4.1-flash","usage":{"input":50,"output":10,"cost":{"total":0.005}},"stopReason":"error","errorMessage":"boom","timestamp":1794823560000}}`+"\n")

	// Explicit fork C bound to its own MindFS session "s-fork".
	writeFile(t, filepath.Join(sessions, "2026-11-16T10-10-00-000Z_"+uuidC+".jsonl"),
		`{"type":"session","version":3,"id":"`+uuidC+`","timestamp":"2026-11-16T10:10:00.000Z","cwd":"C:\\work\\demo","parentSession":"2026-11-16T10-05-00-000Z_`+uuidB+`.jsonl"}`+"\n"+
			`{"type":"message","id":"m-c1","timestamp":1794823800000,"message":{"role":"assistant","provider":"nexav","model":"deepseek-v4.1-flash","usage":{"input":300,"output":30,"cost":{"total":0.02}},"stopReason":"stop","timestamp":1794823800000}}`+"\n")

	// Title job file under -tmp-mindfs-title-rename-omp.
	titleDir := filepath.Join(filepath.Dir(sessions), "-tmp-mindfs-title-rename-omp")
	if err := os.MkdirAll(titleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(titleDir, "2026-11-16T10-12-00-000Z_"+uuidTitle+".jsonl"),
		`{"type":"session","version":3,"id":"`+uuidTitle+`","timestamp":"2026-11-16T10:12:00.000Z","cwd":"C:\\Temp\\mindfs-title-rename\\omp"}`+"\n"+
			`{"type":"message","id":"m-t1","timestamp":1794823920000,"message":{"role":"assistant","provider":"nexav","model":"smol","usage":{"input":10,"output":5,"cost":{"total":0.001}},"stopReason":"stop","timestamp":1794823920000}}`+"\n")

	// External CLI session with a title line.
	writeFile(t, filepath.Join(sessions, "2026-11-16T10-15-00-000Z_"+uuidExt+".jsonl"),
		`{"type":"title","title":"Standalone CLI run"}`+"\n"+
			`{"type":"session","version":3,"id":"`+uuidExt+`","timestamp":"2026-11-16T10:15:00.000Z","cwd":"C:\\work\\demo"}`+"\n"+
			`{"type":"message","id":"m-e1","timestamp":1794824100000,"message":{"role":"assistant","provider":"nexav","model":"deepseek-v4.1-flash","usage":{"input":40,"output":10,"cost":{"total":0.002}},"stopReason":"stop","timestamp":1794824100000}}`+"\n")

	// Also attach an Antigravity DB to "s-edit" (simulating switching agent inside the same MindFS session).
	agyDir := filepath.Join(t.TempDir(), "agy")
	store.SetAgyConversationsDir(agyDir)
	agyConvID := "agy-conv-edit"
	createSyntheticAgyDB(t, agyDir, agyConvID)

	if _, err := store.Ingest(context.Background()); err != nil {
		t.Fatal(err)
	}

	bindings := []BoundSession{
		{
			RootID:         "demo",
			RootName:       "Demo Project",
			SessionKey:     "s-edit",
			SessionName:    "Edited Session",
			Agent:          "omp",
			AgentSessionID: uuidB,
			UpdatedAtMS:    1794823560000,
		},
		{
			RootID:         "demo",
			RootName:       "Demo Project",
			SessionKey:     "s-edit",
			SessionName:    "Edited Session",
			Agent:          "antigravity",
			AgentSessionID: agyConvID,
			UpdatedAtMS:    1795080530000,
		},
		{
			RootID:         "demo",
			RootName:       "Demo Project",
			SessionKey:     "s-fork",
			SessionName:    "Forked Session",
			Agent:          "omp",
			AgentSessionID: uuidC,
			UpdatedAtMS:    1794823800000,
		},
	}

	from := time.Unix(1794823000, 0).UTC()
	to := time.Unix(1795081000, 0).UTC()

	// Default query: only bound MindFS sessions (2 sessions: s-edit and s-fork).
	res, err := store.Sessions(context.Background(), SessionQuery{
		Filter: Filter{From: from, To: to},
		Sort:   "cost",
	}, bindings)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 2 {
		t.Fatalf("default total sessions = %d, want 2: %+v", res.Total, res.Sessions)
	}
	editSess := res.Sessions[0]
	if editSess.SessionKey != "s-edit" {
		t.Fatalf("top cost session = %q, want s-edit", editSess.SessionKey)
	}
	// s-edit must combine: m-a1 (0.01) + m-b1 (0.05) + m-sub1 (0.005, err) + 3 agy requests (2 errs) = 6 requests, 3 errors, cost 0.065.
	if editSess.Stat.Requests != 6 || editSess.Stat.Errors != 3 {
		t.Fatalf("s-edit requests/errors = %d/%d, want 6/3", editSess.Stat.Requests, editSess.Stat.Errors)
	}
	if editSess.Stat.Cost < 0.0649 || editSess.Stat.Cost > 0.0651 {
		t.Fatalf("s-edit cost = %v, want 0.065", editSess.Stat.Cost)
	}
	if !editSess.HasSubscription || editSess.SubscriptionOnly {
		t.Fatalf("s-edit subscription flags = has:%v only:%v, want true/false", editSess.HasSubscription, editSess.SubscriptionOnly)
	}
	if len(editSess.Agents) != 2 {
		t.Fatalf("s-edit agents = %v, want [antigravity omp]", editSess.Agents)
	}

	// Forked session must keep its own single request (not pulled into s-edit).
	forkSess := res.Sessions[1]
	if forkSess.SessionKey != "s-fork" || forkSess.Stat.Requests != 1 {
		t.Fatalf("s-fork = %+v", forkSess)
	}

	// Verify ResolveSessionMembers + Requests(Members) returns all 6 calls for s-edit.
	members, err := store.ResolveSessionMembers(context.Background(), "demo", "s-edit", "", "", bindings)
	if err != nil {
		t.Fatal(err)
	}
	reqs, _, err := store.Requests(context.Background(), RequestQuery{
		Filter:  Filter{From: from, To: to},
		Members: members,
		Limit:   50,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 6 {
		t.Fatalf("s-edit member requests = %d, want 6", len(reqs))
	}

	// With IncludeExternal=true (and IncludeTitleJobs=false): Standalone CLI run appears, title job remains hidden.
	withExt, err := store.Sessions(context.Background(), SessionQuery{
		Filter:          Filter{From: from, To: to},
		IncludeExternal: true,
	}, bindings)
	if err != nil {
		t.Fatal(err)
	}
	if withExt.Total != 3 {
		t.Fatalf("withExt total = %d, want 3", withExt.Total)
	}

	// With IncludeExternal=false & IncludeTitleJobs=true: title job appears independently of external CLI sessions.
	withTitleOnly, err := store.Sessions(context.Background(), SessionQuery{
		Filter:           Filter{From: from, To: to},
		IncludeExternal:  false,
		IncludeTitleJobs: true,
	}, bindings)
	if err != nil {
		t.Fatal(err)
	}
	if withTitleOnly.Total != 3 {
		t.Fatalf("withTitleOnly total = %d, want 3", withTitleOnly.Total)
	}

	// With IncludeExternal=true & IncludeTitleJobs=true: all 4 appear.
	withAll, err := store.Sessions(context.Background(), SessionQuery{
		Filter:           Filter{From: from, To: to},
		IncludeExternal:  true,
		IncludeTitleJobs: true,
	}, bindings)
	if err != nil {
		t.Fatal(err)
	}
	if withAll.Total != 4 {
		t.Fatalf("withAll total = %d, want 4", withAll.Total)
	}
}

func TestSchemaV1ToV2MigrationBackfillsAgentAndSessionID(t *testing.T) {
	dir := t.TempDir()
	dbFile := filepath.Join(dir, "llm-usage.db")
	sessionsRoot := filepath.Join(dir, "sessions")
	projDir := filepath.Join(sessionsRoot, "--C--work-demo--")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(projDir, "2026-11-16T10-00-00-000Z_s-mig.jsonl"),
		`{"type":"session","version":3,"id":"s-mig","timestamp":"2026-11-16T10:00:00.000Z","cwd":"C:\\work\\demo"}`+"\n"+
			`{"type":"message","id":"m-mig-1","timestamp":1794823200000,"message":{"role":"assistant","provider":"nexav","model":"deepseek-v4.1-flash","usage":{"input":100,"output":20,"cost":{"total":0.01}},"stopReason":"stop","timestamp":1794823200000}}`+"\n")

	// Simulate a schemaVersion=1 database before v2 upgrade.
	db, err := sql.Open("sqlite", dbFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE llm_requests (
			id TEXT PRIMARY KEY, session_file TEXT NOT NULL DEFAULT '', folder TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT 'message', ts_ms INTEGER NOT NULL DEFAULT 0, completed_ms INTEGER NOT NULL DEFAULT 0,
			provider TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', api TEXT NOT NULL DEFAULT '',
			input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0,
			cache_read_tokens INTEGER NOT NULL DEFAULT 0, cache_write_tokens INTEGER NOT NULL DEFAULT 0,
			reasoning_tokens INTEGER NOT NULL DEFAULT 0, cost_input REAL NOT NULL DEFAULT 0, cost_output REAL NOT NULL DEFAULT 0,
			cost_cache_read REAL NOT NULL DEFAULT 0, cost_cache_write REAL NOT NULL DEFAULT 0, cost_total REAL NOT NULL DEFAULT 0,
			ttft_ms INTEGER NOT NULL DEFAULT 0, duration_ms INTEGER NOT NULL DEFAULT 0,
			stop_reason TEXT NOT NULL DEFAULT '', error_message TEXT NOT NULL DEFAULT '',
			timed_out INTEGER NOT NULL DEFAULT 0, credential_id INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE llm_ingest_files (
			path TEXT PRIMARY KEY, size INTEGER NOT NULL DEFAULT 0, mtime_ms INTEGER NOT NULL DEFAULT 0,
			offset INTEGER NOT NULL DEFAULT 0, folder TEXT NOT NULL DEFAULT '',
			fingerprint TEXT NOT NULL DEFAULT '', fingerprint_len INTEGER NOT NULL DEFAULT 0, last_scan_ms INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE llm_compactions (id TEXT PRIMARY KEY, session_file TEXT NOT NULL DEFAULT '', ts_ms INTEGER NOT NULL DEFAULT 0, tokens_before INTEGER NOT NULL DEFAULT 0, tokens_after INTEGER NOT NULL DEFAULT 0, method TEXT NOT NULL DEFAULT '')`,
		`INSERT INTO llm_requests (id, session_file, source, ts_ms, provider, model, input_tokens, output_tokens, cost_total) VALUES ('m-mig-1:1794823200000', '--C--work-demo--/2026-11-16T10-00-00-000Z_s-mig.jsonl', 'message', 1794823200000, 'nexav', 'deepseek-v4.1-flash', 100, 20, 0.01)`,
		`INSERT INTO llm_ingest_files (path, size, mtime_ms, offset) VALUES ('--C--work-demo--/2026-11-16T10-00-00-000Z_s-mig.jsonl', 999, 999, 999)`,
		`PRAGMA user_version = 1`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	store, err := Open(dbFile, sessionsRoot)
	if err != nil {
		t.Fatalf("Open migrated v1 db: %v", err)
	}
	defer store.Close()

	if _, err := store.Ingest(context.Background()); err != nil {
		t.Fatal(err)
	}

	req, err := store.RequestByID(context.Background(), "m-mig-1:1794823200000")
	if err != nil {
		t.Fatal(err)
	}
	if req.Agent != "omp" || req.AgentSessionID != "s-mig" {
		t.Fatalf("backfilled agent/sid = %q/%q, want omp/s-mig", req.Agent, req.AgentSessionID)
	}
}

func TestAgyQuotaSnapshotsAndRefresh(t *testing.T) {
	store, _ := newTestStore(t)
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }

	// Seed an older snapshot (1h ago) + Antigravity usage so auto-refresh triggers when stale, plus test TryRefreshAgyQuota.
	if err := store.InsertAgyQuotaSnapshot(context.Background(), now.Add(-2*time.Hour).UnixMilli(), []AgyQuotaGroup{
		{
			Key:               "gemini",
			Label:             "GEMINI MODELS",
			Models:            "Gemini 4 Neon",
			WeeklyRemaining:   98.0,
			WeeklyResetText:   "Refreshes in 146h 0m",
			FiveHourRemaining: 99.0,
			FiveHourResetText: "Refreshes in 4h 0m",
		},
		{
			Key:               "claude_gpt",
			Label:             "CLAUDE AND GPT MODELS",
			Models:            "Claude Sonnet 4.6",
			WeeklyRemaining:   100.0,
			WeeklyResetText:   "Quota available",
			FiveHourRemaining: 100.0,
			FiveHourResetText: "Quota available",
		},
	}); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	store.quotaRunner = func(context.Context) ([]AgyQuotaGroup, int64, error) {
		defer close(done)
		return []AgyQuotaGroup{
			{
				Key:               "gemini",
				Label:             "GEMINI MODELS",
				Models:            "Gemini 4 Neon",
				WeeklyRemaining:   95.33,
				WeeklyResetText:   "Refreshes in 143h 55m",
				FiveHourRemaining: 95.0,
				FiveHourResetText: "Refreshes in 1h 18m",
			},
			{
				Key:               "claude_gpt",
				Label:             "CLAUDE AND GPT MODELS",
				Models:            "Claude Sonnet 4.6",
				WeeklyRemaining:   100.0,
				WeeklyResetText:   "Quota available",
				FiveHourRemaining: 100.0,
				FiveHourResetText: "Quota available",
			},
		}, now.UnixMilli(), nil
	}

	started, available := store.TryRefreshAgyQuota()
	if !started || !available {
		t.Fatalf("TryRefreshAgyQuota = (%v, %v), want (true, true)", started, available)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("quotaRunner did not finish")
	}
	// Wait briefly for InsertAgyQuotaSnapshot to commit after done closes.
	deadline := time.Now().Add(2 * time.Second)
	var resp AgyQuotaResponse
	for time.Now().Before(deadline) {
		var err error
		resp, err = store.AgyQuota(context.Background(), Filter{
			From: now.Add(-24 * time.Hour),
			To:   now.Add(1 * time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.History) == 2 && !resp.InProgress {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(resp.Latest) != 2 || resp.Latest[0].WeeklyRemaining != 95.33 {
		t.Fatalf("latest = %+v", resp.Latest)
	}
	if resp.MonthlyPriceUSD != 199 {
		t.Fatalf("monthly price = %v, want 199", resp.MonthlyPriceUSD)
	}
	if resp.Summary.GeminiWeeklyDelta == nil || *resp.Summary.GeminiWeeklyDelta > -2.66 || *resp.Summary.GeminiWeeklyDelta < -2.68 {
		t.Fatalf("gemini weekly delta = %v, want -2.67", resp.Summary.GeminiWeeklyDelta)
	}
	if resp.Latest[0].WeeklyResetAt <= now.UnixMilli() {
		t.Fatalf("weekly reset at = %d, want > %d", resp.Latest[0].WeeklyResetAt, now.UnixMilli())
	}
}
