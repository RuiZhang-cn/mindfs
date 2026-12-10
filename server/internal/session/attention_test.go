package session

import "testing"

func TestNormalizeAttentionStateAndPredicates(t *testing.T) {
	cases := []struct {
		in             string
		want           AttentionState
		unread         bool
		needsAttention bool
	}{
		{"", AttentionIdle, false, false},
		{"idle", AttentionIdle, false, false},
		{" unknown ", AttentionIdle, false, false},
		{"running", AttentionRunning, false, false},
		{" waiting_input ", AttentionWaitingInput, false, true},
		{"done_unread", AttentionDoneUnread, true, true},
		{"error_unread", AttentionErrorUnread, true, true},
	}
	for _, tc := range cases {
		got := NormalizeAttentionState(tc.in)
		if got != tc.want {
			t.Fatalf("NormalizeAttentionState(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got.Unread() != tc.unread {
			t.Fatalf("%q.Unread() = %v, want %v", got, got.Unread(), tc.unread)
		}
		if got.NeedsAttention() != tc.needsAttention {
			t.Fatalf("%q.NeedsAttention() = %v, want %v", got, got.NeedsAttention(), tc.needsAttention)
		}
	}
}

func TestAttentionTrackerHappyPathAndAck(t *testing.T) {
	var tracker AttentionTracker
	if got := tracker.Current(false); got != AttentionIdle {
		t.Fatalf("initial Current(false) = %q, want idle", got)
	}
	if got := tracker.Current(true); got != AttentionRunning {
		t.Fatalf("active idle Current(true) = %q, want running", got)
	}
	if got := tracker.BeginTurn(); got != AttentionRunning {
		t.Fatalf("BeginTurn() = %q, want running", got)
	}
	if tracker.Ack() {
		t.Fatal("Ack() on running should return false")
	}

	if got := tracker.AwaitInput("call-1"); got != AttentionWaitingInput {
		t.Fatalf("AwaitInput(call-1) = %q, want waiting_input", got)
	}
	if got := tracker.AwaitInput("call-2"); got != AttentionWaitingInput || tracker.WaitingCount() != 2 {
		t.Fatalf("second AwaitInput = %q count=%d, want waiting_input count=2", got, tracker.WaitingCount())
	}
	if !tracker.IsWaiting("call-1") || !tracker.IsWaiting("call-2") {
		t.Fatal("IsWaiting should report both pending call IDs")
	}
	if got := tracker.ResolveInput("call-1", true); got != AttentionWaitingInput {
		t.Fatalf("ResolveInput(call-1) with call-2 still waiting = %q, want waiting_input", got)
	}
	if got := tracker.ResolveInput("call-2", true); got != AttentionRunning {
		t.Fatalf("ResolveInput(call-2) = %q, want running", got)
	}

	if got := tracker.FinishTurn(); got != AttentionDoneUnread {
		t.Fatalf("FinishTurn() = %q, want done_unread", got)
	}
	if got := tracker.Current(true); got != AttentionRunning {
		t.Fatalf("Current(true) when done_unread = %q, want running", got)
	}
	if !tracker.Ack() {
		t.Fatal("Ack() on done_unread should return true")
	}
	if got := tracker.Current(false); got != AttentionIdle {
		t.Fatalf("after Ack() Current(false) = %q, want idle", got)
	}
	if !tracker.Disposable() {
		t.Fatal("idle tracker with no flags should be Disposable")
	}
}

func TestAttentionTrackerErrorAndCancelSemantics(t *testing.T) {
	var errored AttentionTracker
	errored.BeginTurn()
	errored.ObserveError()
	if got := errored.Current(true); got != AttentionRunning {
		t.Fatalf("ObserveError during active turn should keep running, got %q", got)
	}
	if got := errored.FinishTurn(); got != AttentionErrorUnread {
		t.Fatalf("FinishTurn after ObserveError = %q, want error_unread", got)
	}
	if !errored.Ack() || errored.Current(false) != AttentionIdle {
		t.Fatalf("Ack on error_unread failed, state=%q", errored.Current(false))
	}

	var canceled AttentionTracker
	canceled.BeginTurn()
	canceled.AwaitInput("ask-1")
	canceled.ObserveError()
	canceled.MarkCanceledByUser()
	if got := canceled.FinishTurn(); got != AttentionIdle {
		t.Fatalf("FinishTurn after MarkCanceledByUser = %q, want idle", got)
	}
	if canceled.WaitingCount() != 0 || !canceled.Disposable() {
		t.Fatalf("canceled FinishTurn should clear waiting and be disposable: count=%d", canceled.WaitingCount())
	}
}

func TestAttentionTrackerAsyncWaitingSurvivesFinish(t *testing.T) {
	var tracker AttentionTracker
	tracker.BeginTurn()
	tracker.AwaitInput("async-q1")
	if got := tracker.FinishTurn(); got != AttentionWaitingInput {
		t.Fatalf("FinishTurn with unresolved waiting input = %q, want waiting_input", got)
	}
	if tracker.Ack() {
		t.Fatal("Ack() must not clear waiting_input")
	}
	if got := tracker.ResolveInput("async-q1", false); got != AttentionIdle {
		t.Fatalf("ResolveInput(async-q1, false) = %q, want idle", got)
	}
}

func TestIsAwaitingUserToolStatus(t *testing.T) {
	for _, status := range []string{"", "running", "pending", "in_progress", "waiting_input", "awaiting_approval"} {
		if !IsAwaitingUserToolStatus(status) {
			t.Fatalf("IsAwaitingUserToolStatus(%q) = false, want true", status)
		}
	}
	for _, status := range []string{"complete", "completed", "failed", "error", "canceled", "cancelled", "rejected", "denied", "done", "success"} {
		if IsAwaitingUserToolStatus(status) {
			t.Fatalf("IsAwaitingUserToolStatus(%q) = true, want false", status)
		}
	}
}
