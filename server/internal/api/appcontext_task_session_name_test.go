package api

import (
	"context"
	"path/filepath"
	"testing"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

func TestTaskSessionNamePrefersTaskInput(t *testing.T) {
	exec := kanban.AgentStageExecution{
		Task:   kanban.Task{TaskTemplateName: "Code review", TaskNumber: 12},
		Run:    kanban.StageRun{Input: "  修复登录接口  超时  "},
		Prompt: "rendered prompt",
	}
	if got := taskSessionName(exec); got != "修复登录接口 超时" {
		t.Fatalf("taskSessionName = %q, want the normalized task input", got)
	}
}

func TestTaskSessionNameReadsTaskInputWhenStageRunInputEmpty(t *testing.T) {
	exec := kanban.AgentStageExecution{
		Task:      kanban.Task{TaskTemplateName: "Code review", TaskNumber: 12},
		TaskInput: "目标：实现用户列表查询接口。\n范围：仅修改用户模块\n验收：单测通过",
		Run:       kanban.StageRun{Input: ""},
		Prompt:    "rendered prompt",
	}
	if got := taskSessionName(exec); got != "实现用户列表查询接口" {
		t.Fatalf("taskSessionName = %q, want %q", got, "实现用户列表查询接口")
	}
}

func TestTaskSessionNameExtractsFromMarkdownHeadingAndLists(t *testing.T) {
	exec := kanban.AgentStageExecution{
		Task:      kanban.Task{TaskTemplateName: "Dev", TaskNumber: 5},
		TaskInput: "## 目标\n1. 修复分页边界越界问题；\n2. 补充测试",
	}
	if got := taskSessionName(exec); got != "修复分页边界越界问题" {
		t.Fatalf("taskSessionName = %q, want %q", got, "修复分页边界越界问题")
	}
}

func TestTaskSessionNameFallsBackToTemplateAndNumber(t *testing.T) {
	exec := kanban.AgentStageExecution{
		Task:   kanban.Task{TaskTemplateName: "Code review", TaskNumber: 12},
		Prompt: "rendered prompt",
	}
	if got := taskSessionName(exec); got != "Code review / #12" {
		t.Fatalf("taskSessionName = %q, want template plus task number", got)
	}
}

func TestTaskSessionNameFallsBackToPrompt(t *testing.T) {
	exec := kanban.AgentStageExecution{
		Task:   kanban.Task{},
		Prompt: "  do the thing  ",
	}
	if got := taskSessionName(exec); got != "do the thing" {
		t.Fatalf("taskSessionName = %q, want the prompt fallback", got)
	}
}

type noopKanbanGroupRunner struct{}

func (noopKanbanGroupRunner) CreateTaskWorktree(context.Context, string, string, string, string) (kanban.WorktreeInfo, error) {
	return kanban.WorktreeInfo{}, nil
}
func (noopKanbanGroupRunner) EnsureAgentSession(context.Context, kanban.AgentStageExecution) (string, error) {
	return "", nil
}
func (noopKanbanGroupRunner) RunAgentStage(context.Context, kanban.AgentStageExecution) error {
	return nil
}
func (noopKanbanGroupRunner) TaskUpdated(string, kanban.TaskDetail) {}
func (noopKanbanGroupRunner) ValidateGroupSession(context.Context, string, string) error {
	return nil
}
func (noopKanbanGroupRunner) GroupSessionBusy(string, string) bool { return false }
func (noopKanbanGroupRunner) RunGroupTurn(context.Context, kanban.TaskGroup, string) error {
	return nil
}

func newTaskAppContext(t *testing.T) (*AppContext, fs.RootInfo, kanban.TaskTemplate) {
	t.Helper()
	dir := t.TempDir()
	registry := fs.NewRegistry(filepath.Join(dir, "registry.json"))
	projectDir := t.TempDir()
	root, err := registry.Upsert(projectDir)
	if err != nil {
		t.Fatal(err)
	}
	templates := kanban.NewTemplateStoreAt(t.TempDir())
	tmpl, err := templates.SaveTaskTemplate(kanban.TaskTemplate{
		Name:           "Code review",
		MaxConcurrency: 2,
		Stages: []kanban.TaskTemplateStage{
			{Position: 0, Snapshot: kanban.StageTemplate{Name: "Input", Role: kanban.RoleUser}},
			{Position: 1, Snapshot: kanban.StageTemplate{Name: "Execute", Role: kanban.RoleAgent, Agent: "codex", PromptTemplate: "{previous_input}"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	app := &AppContext{Dirs: registry}
	ks := kanban.NewService(templates, app)
	app.Kanban = ks
	t.Cleanup(ks.Close)
	ks.SetRunner(noopKanbanGroupRunner{})
	return app, root, tmpl
}

func TestEnsureAgentSessionAttachesToExistingParentAndFallsBackWhenMissing(t *testing.T) {
	ctx := context.Background()
	app, root, tmpl := newTaskAppContext(t)
	mgr, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Shutdown() })

	parent, err := mgr.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "Main Task"})
	if err != nil {
		t.Fatal(err)
	}

	groupedKey, err := app.EnsureAgentSession(ctx, kanban.AgentStageExecution{
		RootID:           root.ID,
		ParentSessionKey: parent.Key,
		TaskInput:        "目标：修复会话树挂载",
		Task:             kanban.Task{ID: "task_1", RootID: root.ID, TaskTemplateName: tmpl.Name, TaskNumber: 1},
		Stage:            tmpl.Stages[1].Snapshot,
		Run:              kanban.StageRun{ID: "run_1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	groupedSess, err := mgr.Get(ctx, groupedKey, 0)
	if err != nil {
		t.Fatal(err)
	}
	if groupedSess.ParentSessionKey != parent.Key || groupedSess.Name != "修复会话树挂载" || groupedSess.TaskID != "task_1" {
		t.Fatalf("grouped session = %+v", groupedSess)
	}

	missingParentKey, err := app.EnsureAgentSession(ctx, kanban.AgentStageExecution{
		RootID:           root.ID,
		ParentSessionKey: "deleted-parent",
		TaskInput:        "父会话不存在时降级顶层",
		Task:             kanban.Task{ID: "task_2", RootID: root.ID, TaskTemplateName: tmpl.Name, TaskNumber: 2},
		Stage:            tmpl.Stages[1].Snapshot,
		Run:              kanban.StageRun{ID: "run_2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	missingParentSess, err := mgr.Get(ctx, missingParentKey, 0)
	if err != nil {
		t.Fatal(err)
	}
	if missingParentSess.ParentSessionKey != "" || missingParentSess.Name != "父会话不存在时降级顶层" {
		t.Fatalf("missing parent session = %+v", missingParentSess)
	}

	standaloneKey, err := app.EnsureAgentSession(ctx, kanban.AgentStageExecution{
		RootID:    root.ID,
		TaskInput: "独立模板任务",
		Task:      kanban.Task{ID: "task_3", RootID: root.ID, TaskTemplateName: tmpl.Name, TaskNumber: 3},
		Stage:     tmpl.Stages[1].Snapshot,
		Run:       kanban.StageRun{ID: "run_3"},
	})
	if err != nil {
		t.Fatal(err)
	}
	standaloneSess, err := mgr.Get(ctx, standaloneKey, 0)
	if err != nil {
		t.Fatal(err)
	}
	if standaloneSess.ParentSessionKey != "" || standaloneSess.Name != "独立模板任务" {
		t.Fatalf("standalone session = %+v", standaloneSess)
	}
}

func TestBackfillLegacyTaskSessionsOnFirstSessionManagerLoad(t *testing.T) {
	ctx := context.Background()
	app, root, tmpl := newTaskAppContext(t)

	// Prepare legacy session-list.db and task-kanban.db directly via isolated managers.
	seedMgr := session.NewManager(root)
	parent, err := seedMgr.Create(ctx, session.CreateInput{Type: session.TypeChat, Name: "主任务"})
	if err != nil {
		t.Fatal(err)
	}
	child1, err := seedMgr.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex", Name: "Code review / #1", TaskID: "t1"})
	if err != nil {
		t.Fatal(err)
	}
	child2, err := seedMgr.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex", Name: "Code review / #2", TaskID: "t2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seedMgr.Rename(ctx, child2.Key, "手动改过的子任务名"); err != nil {
		t.Fatal(err)
	}
	standalone, err := seedMgr.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex", Name: "#3", TaskID: "t3"})
	if err != nil {
		t.Fatal(err)
	}
	if err := seedMgr.Shutdown(); err != nil {
		t.Fatal(err)
	}

	g, err := app.Kanban.CreateGroup(ctx, kanban.TaskGroup{RootID: root.ID, SessionKey: parent.Key, Title: "组1"})
	if err != nil {
		t.Fatal(err)
	}
	d1, err := app.Kanban.CreateTask(ctx, kanban.CreateTaskInput{RootID: root.ID, GroupID: g.ID, TaskTemplateID: tmpl.ID, Input: "目标：补全订单查询分页逻辑\n范围：仅改查询"})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := app.Kanban.CreateTask(ctx, kanban.CreateTaskInput{RootID: root.ID, GroupID: g.ID, TaskTemplateID: tmpl.ID, Input: "目标：不会被覆盖的任务"})
	if err != nil {
		t.Fatal(err)
	}
	d3, err := app.Kanban.CreateTask(ctx, kanban.CreateTaskInput{RootID: root.ID, TaskTemplateID: tmpl.ID, Input: "独立任务补全标题"})
	if err != nil {
		t.Fatal(err)
	}
	store, err := kanban.NewTaskStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, pair := range []struct {
		id  string
		key string
		num int
	}{
		{d1.Task.ID, child1.Key, 1},
		{d2.Task.ID, child2.Key, 2},
		{d3.Task.ID, standalone.Key, 3},
	} {
		tRec, err := store.GetTask(ctx, pair.id)
		if err != nil {
			t.Fatal(err)
		}
		tRec.MainSessionKey = pair.key
		if err := store.UpdateTask(ctx, tRec); err != nil {
			t.Fatal(err)
		}
	}
	// Ensure task numbers match the legacy session names (#1, #2, #3).
	if d1.Task.TaskNumber != 1 || d2.Task.TaskNumber != 2 || d3.Task.TaskNumber != 3 {
		t.Fatalf("unexpected task numbers: %d %d %d", d1.Task.TaskNumber, d2.Task.TaskNumber, d3.Task.TaskNumber)
	}

	// First GetSessionManager triggers one-time backfill without deadlocking.
	mgr, err := app.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Shutdown() })

	got1, err := mgr.Get(ctx, child1.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got1.ParentSessionKey != parent.Key || got1.Name != "补全订单查询分页逻辑" {
		t.Fatalf("child1 after backfill = %+v", got1)
	}

	got2, err := mgr.Get(ctx, child2.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got2.ParentSessionKey != parent.Key || got2.Name != "手动改过的子任务名" {
		t.Fatalf("child2 after backfill = %+v", got2)
	}

	got3, err := mgr.Get(ctx, standalone.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got3.ParentSessionKey != "" || got3.Name != "独立任务补全标题" {
		t.Fatalf("standalone after backfill = %+v", got3)
	}

	// Simulate user manually detaching child1 after backfill, then restarting AppContext.
	if _, err := mgr.Detach(ctx, child1.Key); err != nil {
		t.Fatal(err)
	}
	_ = mgr.Shutdown()
	_ = store.Close()

	// Re-open with a fresh AppContext: migration marker prevents re-attaching detached session.
	app2 := &AppContext{Dirs: app.Dirs}
	ks2 := kanban.NewService(kanban.NewTemplateStoreAt(t.TempDir()), app2)
	app2.Kanban = ks2
	t.Cleanup(ks2.Close)
	mgr2, err := app2.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr2.Shutdown() })

	afterRestart, err := mgr2.Get(ctx, child1.Key, 0)
	if err != nil {
		t.Fatal(err)
	}
	if afterRestart.ParentSessionKey != "" {
		t.Fatalf("detached session was re-attached on restart: %+v", afterRestart)
	}
}
