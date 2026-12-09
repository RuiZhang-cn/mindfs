package session

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	agenttypes "mindfs/server/internal/agent/types"
)

func TestCompactToolCallPreservesDetailFlagAndStripsLargePayloads(t *testing.T) {
	t.Run("search with content and output omits noDetails", func(t *testing.T) {
		input := agenttypes.ToolCall{
			CallID:  "call-1",
			Title:   "search",
			Status:  "complete",
			Kind:    agenttypes.ToolKindSearch,
			Content: []agenttypes.ToolCallContentItem{{Type: "text", Text: "full search output"}},
			Meta:    map[string]any{"output": "full search output", "query": "full"},
		}
		got := CompactToolCall(input)
		if len(got.Content) != 0 {
			t.Fatalf("compacted content = %#v, want empty", got.Content)
		}
		if _, exists := got.Meta["output"]; exists {
			t.Fatalf("compacted meta output = %#v, want omitted", got.Meta["output"])
		}
		if got.Meta["query"] != "full" {
			t.Fatalf("compacted meta query = %#v, want full", got.Meta["query"])
		}
		if _, exists := got.Meta["noDetails"]; exists {
			t.Fatalf("compacted meta should not set noDetails when output/content existed: %#v", got.Meta)
		}
	})

	t.Run("empty terminal call sets noDetails without mutating input", func(t *testing.T) {
		origMeta := map[string]any{"custom": "v"}
		got := CompactToolCall(agenttypes.ToolCall{
			CallID: "call-empty",
			Title:  "Run exit_plan_mode",
			Status: "complete",
			Kind:   agenttypes.ToolKindOther,
			Meta:   origMeta,
		})
		if got.Meta["noDetails"] != true {
			t.Fatalf("noDetails = %#v, want true", got.Meta["noDetails"])
		}
		if _, mutated := origMeta["noDetails"]; mutated {
			t.Fatal("input meta map should not be mutated")
		}
	})

	t.Run("empty running call does not set noDetails", func(t *testing.T) {
		got := CompactToolCall(agenttypes.ToolCall{
			CallID: "call-running",
			Title:  "Run exit_plan_mode",
			Status: "in_progress",
			Kind:   agenttypes.ToolKindOther,
		})
		if got.Meta != nil && got.Meta["noDetails"] == true {
			t.Fatalf("running empty call should not set noDetails: %#v", got.Meta)
		}
	})

	t.Run("oversized meta input is stripped while short input stays", func(t *testing.T) {
		short := CompactToolCall(agenttypes.ToolCall{
			CallID: "call-short-in",
			Status: "complete",
			Kind:   agenttypes.ToolKindOther,
			Meta:   map[string]any{"input": `{"a":1}`},
		})
		if short.Meta["input"] != `{"a":1}` {
			t.Fatalf("short input = %#v, want preserved", short.Meta["input"])
		}
		if _, exists := short.Meta["inputCompacted"]; exists {
			t.Fatalf("short input should not set inputCompacted: %#v", short.Meta["inputCompacted"])
		}

		longInput := strings.Repeat("x", maxCompactedInputMetaBytes+10)
		long := CompactToolCall(agenttypes.ToolCall{
			CallID: "call-long-in",
			Status: "complete",
			Kind:   agenttypes.ToolKindOther,
			Meta:   map[string]any{"input": longInput},
		})
		if _, exists := long.Meta["input"]; exists {
			t.Fatalf("oversized input should be stripped from compacted call")
		}
		if long.Meta["inputCompacted"] != true {
			t.Fatalf("inputCompacted = %#v, want true", long.Meta["inputCompacted"])
		}
		if long.Meta != nil && long.Meta["noDetails"] == true {
			t.Fatalf("call with stripped oversized input should remain expandable")
		}

		longAgain := CompactToolCall(long)
		if longAgain.Meta["inputCompacted"] != true {
			t.Fatalf("re-compacted inputCompacted = %#v, want true", longAgain.Meta["inputCompacted"])
		}
		if longAgain.Meta != nil && longAgain.Meta["noDetails"] == true {
			t.Fatalf("re-compacted call with inputCompacted should remain expandable")
		}
	})

	t.Run("extracts Created At and Completed At durationMs before stripping content", func(t *testing.T) {
		origMeta := map[string]any{"command": "echo hi"}
		got := CompactToolCall(agenttypes.ToolCall{
			CallID: "call-dur",
			Status: "complete",
			Kind:   agenttypes.ToolKindExecute,
			Content: []agenttypes.ToolCallContentItem{{
				Type: "text",
				Text: "Created At: 2026-12-04T15:38:58+08:00\nCompleted At: 2026-12-04T15:39:06+08:00\nCommand exited with code 0.",
			}},
			Meta: origMeta,
		})
		if got.Meta["durationMs"] != int64(8000) {
			t.Fatalf("durationMs = %#v, want 8000", got.Meta["durationMs"])
		}
		if _, mutated := origMeta["durationMs"]; mutated {
			t.Fatal("input meta map should not be mutated")
		}
	})
}

func TestMergeToolCallPreservesExecuteDescriptionOverEchoedCommand(t *testing.T) {
	base := agenttypes.ToolCall{
		CallID: "call-1",
		Kind:   agenttypes.ToolKindExecute,
		Title:  "Run Go tests",
		Status: "running",
		Meta: map[string]any{
			"command":     "go test ./...",
			"description": "Run Go tests",
		},
	}
	next := agenttypes.ToolCall{
		CallID: "call-1",
		Title:  "$ go test ./...",
		Status: "complete",
	}
	merged := mergeToolCall(base, next)
	if merged.Title != "Run Go tests" {
		t.Fatalf("merged.Title = %q, want Run Go tests", merged.Title)
	}
}

func TestCompactExchangeAuxPreservesThoughtAndSteer(t *testing.T) {
	t.Run("preserves normal thought entry", func(t *testing.T) {
		input := ExchangeAux{
			Seq:       2,
			Line:      1,
			Thought:   "Checking relevant handler files first.",
			ThoughtID: "thought-abc",
		}
		got, ok := CompactExchangeAux(input)
		if !ok {
			t.Fatal("expected ok=true for thought entry")
		}
		if got.Thought != input.Thought || got.ThoughtID != input.ThoughtID || got.Seq != 2 || got.Line != 1 {
			t.Fatalf("got = %#v, want %#v", got, input)
		}
	})

	t.Run("truncates oversized multi-byte thought cleanly on UTF-8 boundary", func(t *testing.T) {
		// Each Chinese rune is 3 bytes; repeat enough to exceed 32 KB and hit mid-rune boundary.
		longThought := strings.Repeat("思", maxCompactedThoughtBytes/2)
		got, ok := CompactExchangeAux(ExchangeAux{
			Seq:       4,
			Line:      0,
			Thought:   longThought,
			ThoughtID: "thought-long",
		})
		if !ok {
			t.Fatal("expected ok=true for long thought entry")
		}
		if !utf8.ValidString(got.Thought) {
			t.Fatal("compacted thought is not valid UTF-8")
		}
		if !strings.HasSuffix(got.Thought, "\n...(truncated)") {
			t.Fatalf("expected truncated suffix, got tail %q", got.Thought[max(0, len(got.Thought)-32):])
		}
		if len(got.Thought) > maxCompactedThoughtBytes+len("\n...(truncated)") {
			t.Fatalf("compacted thought len = %d, exceeds bound", len(got.Thought))
		}
	})

	t.Run("preserves steer entry", func(t *testing.T) {
		now := time.Now().UTC().Truncate(time.Second)
		got, ok := CompactExchangeAux(ExchangeAux{
			Seq:  2,
			Line: 3,
			Steer: &agenttypes.SteeredUserMessage{
				ID:        "steer-1",
				Content:   "Please also update unit tests",
				Timestamp: now,
			},
		})
		if !ok {
			t.Fatal("expected ok=true for steer entry")
		}
		if got.Steer == nil || got.Steer.ID != "steer-1" || got.Steer.Content != "Please also update unit tests" {
			t.Fatalf("got.Steer = %#v", got.Steer)
		}
	})

	t.Run("drops blank thought when no other payload exists", func(t *testing.T) {
		if _, ok := CompactExchangeAux(ExchangeAux{Seq: 2, Thought: "   \n\t  "}); ok {
			t.Fatal("expected ok=false for whitespace-only thought")
		}
	})
}
