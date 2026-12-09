package acp

import (
	"context"
	"testing"
	"time"
)

// TestTrackToolStateOnlyKeepsOutstandingCalls pins the signal the drain relies
// on: Antigravity answers session/prompt with end_turn while a backgrounded
// run_command is still in_progress, so only pending/in_progress count as work
// that must hold the turn open.
func TestTrackToolStateOnlyKeepsOutstandingCalls(t *testing.T) {
	state := &sessionState{}
	state.trackToolState("call-bg", "in_progress")
	if got := state.pendingToolCount(); got != 1 {
		t.Fatalf("pending after in_progress = %d, want 1", got)
	}
	state.trackToolState("call-bg", "pending")
	if got := state.pendingToolCount(); got != 1 {
		t.Fatalf("pending after pending = %d, want 1", got)
	}
	state.trackToolState("call-bg", "completed")
	if got := state.pendingToolCount(); got != 0 {
		t.Fatalf("pending after completed = %d, want 0", got)
	}

	state.trackToolState("call-a", "in_progress")
	state.trackToolState("call-b", "in_progress")
	state.trackToolState("call-a", "failed")
	if got := state.pendingToolCount(); got != 1 {
		t.Fatalf("pending after one failure = %d, want 1", got)
	}
	state.trackToolState("call-b", "cancelled")
	if got := state.pendingToolCount(); got != 0 {
		t.Fatalf("pending after terminal states = %d, want 0", got)
	}
	state.trackToolState("", "in_progress")
	if got := state.pendingToolCount(); got != 0 {
		t.Fatalf("empty call id was tracked: %d", got)
	}
}

// TestResetTurnTrackingDropsPreviousTurnCalls guards against a leaked call from
// an earlier turn holding the next one open.
func TestResetTurnTrackingDropsPreviousTurnCalls(t *testing.T) {
	state := &sessionState{}
	state.trackToolState("stale", "in_progress")
	state.resetTurnTracking()
	if got := state.pendingToolCount(); got != 0 {
		t.Fatalf("pending after reset = %d, want 0", got)
	}
	if quiet := state.quietFor(); quiet > time.Second {
		t.Fatalf("quietFor after reset = %v, want freshly stamped", quiet)
	}
}

// TestDrainBackgroundWorkReturnsWhenNothingOutstanding keeps the fast path
// honest: a turn that ends with no outstanding call must not block.
func TestDrainBackgroundWorkReturnsWhenNothingOutstanding(t *testing.T) {
	state := &sessionState{}
	proc := &Process{}
	done := make(chan struct{})
	go func() {
		proc.drainBackgroundWork(context.Background(), "key", state)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("drain blocked without outstanding tool calls")
	}
}

// TestDrainBackgroundWorkWaitsForTaskThenReply reproduces the measured
// Antigravity sequence: end_turn with the command in_progress, the terminal
// tool_call_update later, and the answer text only after that. The drain must
// stay open across the whole gap, otherwise the reply is persisted as nothing.
func TestDrainBackgroundWorkWaitsForTaskThenReply(t *testing.T) {
	state := &sessionState{}
	state.resetTurnTracking()
	state.trackToolState("call-bg", "in_progress")

	proc := &Process{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		proc.drainBackgroundWork(ctx, "key", state)
		close(done)
	}()

	// Nothing outstanding yet finished: the drain must still be waiting.
	select {
	case <-done:
		t.Fatal("drain closed while the background command was in_progress")
	case <-time.After(200 * time.Millisecond):
	}

	state.trackToolState("call-bg", "completed")
	// The terminal update alone must not close it: the reply text is still late.
	select {
	case <-done:
		t.Fatal("drain closed before the task's reply text arrived")
	case <-time.After(200 * time.Millisecond):
	}

	state.noteMessageChunk()
	select {
	case <-done:
	case <-time.After(acpDrainQuietWindow + 3*time.Second):
		t.Fatal("drain did not close after the reply arrived and went quiet")
	}
}

// TestDrainBackgroundWorkStopsWhenCanceled verifies a user cancel is not held
// hostage by the drain.
func TestDrainBackgroundWorkStopsWhenCanceled(t *testing.T) {
	state := &sessionState{}
	state.resetTurnTracking()
	state.trackToolState("call-bg", "in_progress")

	proc := &Process{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		proc.drainBackgroundWork(ctx, "key", state)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("drain ignored context cancellation")
	}
}
