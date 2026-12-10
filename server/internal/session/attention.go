package session

import "strings"

// AttentionState is the per-session "does this need the user?" signal shown in
// the session list. It is independent from the legacy pending boolean, which
// only says whether a turn is currently replying.
type AttentionState string

const (
	AttentionIdle         AttentionState = "idle"
	AttentionRunning      AttentionState = "running"
	AttentionWaitingInput AttentionState = "waiting_input"
	AttentionDoneUnread   AttentionState = "done_unread"
	AttentionErrorUnread  AttentionState = "error_unread"
)

// NormalizeAttentionState maps arbitrary input to a known state, defaulting to idle.
func NormalizeAttentionState(value string) AttentionState {
	switch AttentionState(strings.TrimSpace(value)) {
	case AttentionRunning:
		return AttentionRunning
	case AttentionWaitingInput:
		return AttentionWaitingInput
	case AttentionDoneUnread:
		return AttentionDoneUnread
	case AttentionErrorUnread:
		return AttentionErrorUnread
	default:
		return AttentionIdle
	}
}

// Unread reports whether the state is a finished-turn notification the user
// has not acknowledged yet.
func (s AttentionState) Unread() bool {
	return s == AttentionDoneUnread || s == AttentionErrorUnread
}

// NeedsAttention reports whether the state belongs in the "pending" inbox.
func (s AttentionState) NeedsAttention() bool {
	return s == AttentionWaitingInput || s.Unread()
}

// AttentionTracker is the pure state machine behind a session's attention
// state. It is not goroutine safe; callers serialize access.
type AttentionTracker struct {
	State    AttentionState
	Errored  bool
	Canceled bool
	waiting  map[string]struct{}
}

func (t *AttentionTracker) current() AttentionState {
	if t.State == "" {
		return AttentionIdle
	}
	return t.State
}

// Current returns the effective state. A tracker that is idle or still carries
// an unacknowledged finished state while a new turn is active reports running.
func (t *AttentionTracker) Current(active bool) AttentionState {
	state := t.current()
	if active && (state == AttentionIdle || state.Unread()) {
		return AttentionRunning
	}
	return state
}

// WaitingCount returns how many tool calls are blocked on the user.
func (t *AttentionTracker) WaitingCount() int {
	return len(t.waiting)
}

// IsWaiting reports whether the given tool call ID is currently blocked on the user.
func (t *AttentionTracker) IsWaiting(callID string) bool {
	if len(t.waiting) == 0 {
		return false
	}
	_, ok := t.waiting[strings.TrimSpace(callID)]
	return ok
}

// BeginTurn resets per-turn flags and marks the session running.
func (t *AttentionTracker) BeginTurn() AttentionState {
	t.Errored = false
	t.Canceled = false
	t.waiting = nil
	t.State = AttentionRunning
	return t.State
}

// ObserveError records that the active turn surfaced an error. The visible
// state stays unchanged until the turn finishes.
func (t *AttentionTracker) ObserveError() {
	t.Errored = true
}

// MarkCanceledByUser records an explicit user stop so that finishing the turn
// does not produce unread noise.
func (t *AttentionTracker) MarkCanceledByUser() {
	t.Canceled = true
}

// AwaitInput marks a tool call (permission approval / ask-user question) as
// blocked on the user.
func (t *AttentionTracker) AwaitInput(callID string) AttentionState {
	if t.waiting == nil {
		t.waiting = map[string]struct{}{}
	}
	t.waiting[strings.TrimSpace(callID)] = struct{}{}
	t.State = AttentionWaitingInput
	return t.State
}

// ResolveInput clears a blocked tool call. An empty callID clears all of them.
// When nothing else waits, the state returns to running while the turn is
// active, or to idle otherwise (a follow-up turn will mark it running again).
func (t *AttentionTracker) ResolveInput(callID string, active bool) AttentionState {
	callID = strings.TrimSpace(callID)
	if callID == "" {
		t.waiting = nil
	} else {
		delete(t.waiting, callID)
	}
	if len(t.waiting) > 0 {
		t.State = AttentionWaitingInput
		return t.State
	}
	if t.current() == AttentionWaitingInput {
		if active {
			t.State = AttentionRunning
		} else {
			t.State = AttentionIdle
		}
	}
	return t.current()
}

// FinishTurn settles the state when a turn ends:
//   - stopped by the user: idle (no unread noise)
//   - still blocked on an async question: waiting_input
//   - errored: error_unread
//   - otherwise: done_unread
func (t *AttentionTracker) FinishTurn() AttentionState {
	switch {
	case t.Canceled:
		t.waiting = nil
		t.State = AttentionIdle
	case len(t.waiting) > 0:
		t.State = AttentionWaitingInput
	case t.Errored:
		t.State = AttentionErrorUnread
	default:
		t.State = AttentionDoneUnread
	}
	t.Errored = false
	t.Canceled = false
	return t.State
}

// Ack clears an unread state. It returns true when the state changed.
func (t *AttentionTracker) Ack() bool {
	if !t.current().Unread() {
		return false
	}
	t.State = AttentionIdle
	return true
}

// Disposable reports whether the tracker carries no information worth keeping.
func (t *AttentionTracker) Disposable() bool {
	return t.current() == AttentionIdle && !t.Errored && !t.Canceled && len(t.waiting) == 0
}

// IsAwaitingUserToolStatus reports whether a tool call status means the call
// has not been resolved yet.
func IsAwaitingUserToolStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "complete", "completed", "failed", "error", "canceled", "cancelled", "rejected", "denied", "done", "success":
		return false
	default:
		return true
	}
}
