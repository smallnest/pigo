package tui

import (
	"errors"
	"strings"
	"testing"
)

// TestCompactWithoutSessionUnavailable: /compact must be intercepted (not
// silently resolved to the registry's no-op builtin) and say so when there is
// no active session to compact.
func TestCompactWithoutSessionUnavailable(t *testing.T) {
	m := typeCommand(t, NewModel(Options{}), "/compact")
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "compact unavailable: no active session") {
		t.Fatalf("transcript missing unavailable notice:\n%s", joined)
	}
	if m.running {
		t.Fatal("/compact without a session must not enter the running state")
	}
}

// TestCompactStartsOffLoopWork: /compact is intercepted before registry
// resolution and hands off to the session's compaction Cmd while the pinned
// "Compacting conversation…" spinner keeps the UI responsive.
func TestCompactStartsOffLoopWork(t *testing.T) {
	m := newRecapModel(t, 2, false)
	if rec := m.recap.conversationRev; rec != 0 {
		t.Fatalf("baseline conversationRev = %d, want 0", rec)
	}
	next, cmd := m.runSlash("/compact")
	m = next.(Model)
	if cmd == nil {
		t.Fatal("/compact should start a compaction command")
	}
	if !m.running {
		t.Fatal("/compact should mark the model running until compactDoneMsg arrives")
	}
	if joined := strings.Join(blockTexts(m.transcript), "\n"); !strings.Contains(joined, "/compact") {
		t.Fatalf("transcript should echo the command:\n%s", joined)
	}
	if m.input.Value() != "" {
		t.Fatalf("input after /compact = %q, want cleared", m.input.Value())
	}
}

// TestCompactDoneReportsSummary: a successful compaction clears the running
// state, prints the before/after token summary, and advances the conversation
// revision so a later auto recap is not suppressed.
func TestCompactDoneReportsSummary(t *testing.T) {
	m := newRecapModel(t, 4, false)
	m.running = true
	next, _ := m.Update(compactDoneMsg{summary: "compacted: 9000 → 1200 tokens, summarized 6 messages, kept 2"})
	m = next.(Model)
	if m.running {
		t.Fatal("compactDoneMsg should clear the running state")
	}
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "compacted: 9000 → 1200 tokens") {
		t.Fatalf("transcript missing compaction summary:\n%s", joined)
	}
	if m.recap.conversationRev != 1 {
		t.Fatalf("successful compaction should bump conversationRev, got %d", m.recap.conversationRev)
	}
}

// TestCompactDoneErrorKeepsContext: a failed compaction is reported and leaves
// the conversation revision untouched (the context is unchanged).
func TestCompactDoneErrorKeepsContext(t *testing.T) {
	m := newRecapModel(t, 4, false)
	m.running = true
	next, _ := m.Update(compactDoneMsg{err: errors.New("upstream failed")})
	m = next.(Model)
	if m.running {
		t.Fatal("compactDoneMsg should clear the running state even on error")
	}
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "compaction failed: upstream failed (context left unchanged)") {
		t.Fatalf("transcript missing failure notice:\n%s", joined)
	}
	if m.recap.conversationRev != 0 {
		t.Fatalf("failed compaction must not bump conversationRev, got %d", m.recap.conversationRev)
	}
}

// TestCompactDoesNotMatchPrefix: /compactfoo must fall through to registry
// resolution rather than running a compaction.
func TestCompactDoesNotMatchPrefix(t *testing.T) {
	m := newRecapModel(t, 2, false)
	next, _ := m.runSlash("/compactfoo")
	m = next.(Model)
	if m.running {
		t.Fatal("/compactfoo must not run /compact")
	}
}
