package api

import (
	"testing"

	"mindfs/server/internal/kanban"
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
