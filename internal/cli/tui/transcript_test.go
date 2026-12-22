package tui

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/ui"
)

// ansiRE strips SGR escape sequences so tests can inspect the raw text the
// transcript stored, independent of the theme's coloring.
var ansiRE = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripANSI(s string) string { return ansiRE.ReplaceAllString(s, "") }

// apply runs one Update tick and returns the concrete Model, failing on an
// unexpected model type. It keeps the streaming tests terse.
func apply(t *testing.T, m tea.Model, msg tea.Msg) Model {
	t.Helper()
	next, _ := m.Update(msg)
	got, ok := next.(Model)
	if !ok {
		t.Fatalf("Update returned %T, want tui.Model", next)
	}
	return got
}

// TestTranscriptStreamingConcat feeds a run of text deltas then a turn end and
// asserts the assistant block accumulates the deltas in order and the joined
// text is rendered in the View.
func TestTranscriptStreamingConcat(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})

	m = apply(t, m, turnStartMsg{})
	m = apply(t, m, textDeltaMsg{delta: "Hello "})
	m = apply(t, m, textDeltaMsg{delta: "world"})
	m = apply(t, m, turnEndMsg{msg: agentcore.AssistantMessage{
		Content: agentcore.ContentList{agentcore.NewTextContent("Hello world")},
	}})

	if n := len(m.transcript.blocks); n != 1 {
		t.Fatalf("block count = %d, want 1 assistant block", n)
	}
	if got := m.transcript.blocks[0]; got.role != roleAssistant || got.text != "Hello world" {
		t.Errorf("assistant block = %+v, want role assistant text %q", got, "Hello world")
	}
	if content := stripANSI(m.View().Content); !strings.Contains(content, "Hello world") {
		t.Errorf("rendered View missing streamed text; got:\n%s", content)
	}
	// The turn was finalized, so a fresh delta starts a NEW assistant block.
	if m.transcript.activeAssistant != -1 {
		t.Errorf("activeAssistant = %d after turn end, want -1", m.transcript.activeAssistant)
	}
}

// TestTranscriptStreamingRendersBeforeFinalize verifies the builder-backed
// streaming path is visible immediately and survives a finalize that carries no
// authoritative text.
func TestTranscriptStreamingRendersBeforeFinalize(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(40, 12)
	tr.appendDelta("Hello ")
	tr.appendDelta("world")

	if out := stripANSI(tr.renderAll()); !strings.Contains(out, "● Hello world") {
		t.Fatalf("streaming text not rendered before finalize:\n%s", out)
	}
	tr.finalizeTurn(agentcore.AssistantMessage{})
	if got := tr.blocks[0].text; got != "Hello world" {
		t.Fatalf("finalized block text = %q, want Hello world", got)
	}
	if out := stripANSI(tr.renderAll()); !strings.Contains(out, "Hello world") {
		t.Fatalf("finalized text missing after empty turn end:\n%s", out)
	}
}

// TestTranscriptSurfacesTurnError verifies a turn that ends with stopReason
// error surfaces the provider's error message as a system block rather than
// finalizing an empty turn and returning silently to the prompt. The loop
// delivers request failures (e.g. a 4xx) this way — as a terminal assistant
// message via TurnEndEvent, not as the run's result error — so without the
// StopReason check in the turnEndMsg handler the TUI would show nothing at all.
func TestTranscriptSurfacesTurnError(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})

	m = apply(t, m, turnEndMsg{msg: agentcore.AssistantMessage{
		StopReason:   agentcore.StopReasonError,
		ErrorMessage: "upstream 401: 无效的令牌",
	}})

	var sys string
	for _, b := range m.transcript.blocks {
		if b.role == roleSystem {
			sys = b.text
		}
	}
	if !strings.Contains(sys, "error:") || !strings.Contains(sys, "upstream 401: 无效的令牌") {
		t.Errorf("turn error not surfaced; system block = %q", sys)
	}
	if content := stripANSI(m.View().Content); !strings.Contains(content, "upstream 401") {
		t.Errorf("rendered View missing the surfaced error; got:\n%s", content)
	}
}

// TestTranscriptSurfacesAbortedTurn verifies a turn that ends with stopReason
// aborted is flagged rather than returning silently.
func TestTranscriptSurfacesAbortedTurn(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})

	m = apply(t, m, turnEndMsg{msg: agentcore.AssistantMessage{
		StopReason: agentcore.StopReasonAborted,
	}})

	var sys string
	for _, b := range m.transcript.blocks {
		if b.role == roleSystem {
			sys = b.text
		}
	}
	if !strings.Contains(sys, "aborted") {
		t.Errorf("aborted turn not surfaced; system block = %q", sys)
	}
}

// TestTranscriptNotesEmptyResponse verifies a clean end_turn that produced no
// content and no tool results is flagged with a note (with a provider-mismatch
// hint) instead of returning silently to the prompt — the shape produced when an
// endpoint accepts the request with a 200 but returns nothing decodable.
func TestTranscriptNotesEmptyResponse(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})

	m = apply(t, m, turnEndMsg{msg: agentcore.AssistantMessage{
		StopReason: agentcore.StopReasonEndTurn,
	}})

	var sys string
	for _, b := range m.transcript.blocks {
		if b.role == roleSystem {
			sys = b.text
		}
	}
	if !strings.Contains(sys, "empty response from the model") {
		t.Errorf("empty response not flagged; system block = %q", sys)
	}
}

// TestTranscriptCleanTurnNoNote verifies a normal turn with content does NOT add
// a spurious error/empty system note.
func TestTranscriptCleanTurnNoNote(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})

	m = apply(t, m, turnEndMsg{msg: agentcore.AssistantMessage{
		StopReason: agentcore.StopReasonEndTurn,
		Content:    agentcore.ContentList{agentcore.NewTextContent("the answer")},
	}})

	for _, b := range m.transcript.blocks {
		if b.role == roleSystem {
			t.Errorf("clean turn should add no system note, got %q", b.text)
		}
	}
}

// TestTranscriptAutoStick verifies the stick-to-bottom rule: while the viewport
// is at the bottom, new content keeps it pinned there; once the user scrolls up,
// streamed content no longer forces a jump to the bottom — but submitting a new
// turn (addUser) re-arms follow and snaps back to the newest output.
func TestTranscriptAutoStick(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(20, 3) // 3 visible rows

	for i := 0; i < 6; i++ {
		tr.addUser("line")
	}
	if !tr.vp.AtBottom() {
		t.Fatal("transcript should stick to the bottom while at the bottom")
	}

	// More content while pinned keeps it pinned.
	tr.addUser("more")
	if !tr.vp.AtBottom() {
		t.Fatal("new content should keep a bottom-pinned transcript at the bottom")
	}

	// Simulate a user scroll-up through the viewport's key handling.
	tr.update(tea.KeyPressMsg{Code: tea.KeyUp})
	if tr.vp.AtBottom() {
		t.Fatal("scrolling up should move the viewport off the bottom")
	}

	// Streamed content arriving while scrolled up must NOT yank the view back to
	// the bottom — the user is reading history.
	tr.appendDelta("streamed while reading history\nsecond line\nthird line")
	if tr.vp.AtBottom() {
		t.Error("auto-stick should stay paused after the user scrolls up")
	}

	// Submitting a new turn is an explicit action: it re-arms follow and snaps
	// back to the newest output so the reply is never left off-screen.
	tr.addUser("a brand new prompt")
	if !tr.vp.AtBottom() {
		t.Error("submitting a new turn should re-arm auto-scroll to the bottom")
	}
}

// TestTranscriptCJKWrap feeds a long CJK line into a narrow transcript and
// asserts every wrapped line fits the width in display columns (not bytes) and
// that no rune was dropped or split.
func TestTranscriptCJKWrap(t *testing.T) {
	const width = 10
	tr := newTranscript(DefaultTheme())
	tr.setSize(width, 20)

	line := strings.Repeat("你好世界", 5) // 20 CJK runes = 40 display columns
	tr.addUser(line)

	content := tr.vp.GetContent()
	lines := strings.Split(content, "\n")
	if len(lines) < 2 {
		t.Fatalf("expected the CJK line to wrap onto multiple rows, got %d line(s)", len(lines))
	}
	for i, ln := range lines {
		if w := ui.Width(ln); w > width {
			t.Errorf("wrapped line %d width = %d columns, want <= %d: %q", i, w, width, stripANSI(ln))
		}
	}
	// No rune was cut or dropped: every source rune survives the wrap.
	if got := strings.Count(stripANSI(content), "你"); got != 5 {
		t.Errorf("counted %d 你 runes after wrap, want 5", got)
	}
}

// TestTranscriptSectionMarkers verifies each block kind gets its own leading
// icon so prompt / reply / recap / finish / compaction / error / session
// sections read as visually distinct paragraphs, mirroring Claude Code.
func TestTranscriptSectionMarkers(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(72, 30)
	tr.addUser("first prompt")
	tr.appendDelta("first answer")
	tr.finalizeTurn(agentcore.AssistantMessage{Content: agentcore.ContentList{agentcore.NewTextContent("first answer")}})
	tr.addSystem("recap: summary of work")
	tr.addSystem("Finished in 5s · 2 tools · done 4:51 PM")
	tr.addSystem("(context compacted)")
	tr.addSystem("error: boom")
	tr.addSystem("resumed session abc (2 messages)")

	out := stripANSI(tr.renderAll())
	for _, want := range []string{
		"❯ first prompt",
		"● first answer",
		"※ recap: summary of work",
		"✻ Finished in 5s · 2 tools · done 4:51 PM",
		"↻ (context compacted)",
		"✗ error: boom",
		"⟳ resumed session abc (2 messages)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered transcript missing %q:\n%s", want, out)
		}
	}
}

func TestTranscriptThoughtIsCollapsedAndToggleable(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(72, 30)
	tr.addThought("first line of reasoning\nsecond line of reasoning")

	collapsed := stripANSI(tr.renderAll())
	if !strings.Contains(collapsed, "✻ first line of reasoning …") {
		t.Fatalf("collapsed thought missing summary:\n%s", collapsed)
	}
	if strings.Contains(collapsed, "second line of reasoning") {
		t.Fatalf("collapsed thought should hide continuation:\n%s", collapsed)
	}

	if !tr.toggleCollapsibles() {
		t.Fatal("toggleCollapsibles should toggle a thought block")
	}
	expanded := stripANSI(tr.renderAll())
	if !strings.Contains(expanded, "✻ first line of reasoning") ||
		!strings.Contains(expanded, "second line of reasoning") {
		t.Fatalf("expanded thought missing full text:\n%s", expanded)
	}
}

func TestTranscriptActivitySummaryAndExpansion(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(96, 40)
	tr.startActivity()
	tr.addToolCard(&toolCard{
		name:     "bash",
		input:    map[string]any{"command": "pwd"},
		response: []respNode{{text: "first"}, {text: "second"}},
		state:    cardSuccess,
	})
	tr.addToolCard(&toolCard{
		name:     "bash",
		input:    map[string]any{"command": "ls"},
		response: []respNode{{text: "third"}},
		state:    cardSuccess,
	})
	tr.finalizeActivity(2*time.Second, "inspect the response\nchoose the next step")

	initial := stripANSI(tr.renderAll())
	for _, want := range []string{"Thought for 2s, ran 2 shell commands", "inspect the response", "choose the next step", "bash(pwd)", "bash(ls)"} {
		if !strings.Contains(initial, want) {
			t.Fatalf("activity should start expanded and include %q:\n%s", want, initial)
		}
	}

	// Streaming response text collapses the activity to its summary.
	tr.appendDelta("answer")
	collapsed := stripANSI(tr.renderAll())
	if !strings.Contains(collapsed, "Thought for 2s, ran 2 shell commands") {
		t.Fatalf("activity summary missing:\n%s", collapsed)
	}
	if strings.Contains(collapsed, "inspect the response") ||
		strings.Contains(collapsed, "bash(pwd)") {
		t.Fatalf("collapsed activity should hide details:\n%s", collapsed)
	}

	if !tr.toggleCollapsibles() {
		t.Fatal("toggleCollapsibles should toggle the activity")
	}
	expanded := stripANSI(tr.renderAll())
	for _, want := range []string{"Thought for 2s, ran 2 shell commands", "inspect the response", "choose the next step", "bash(pwd)", "bash(ls)"} {
		if !strings.Contains(expanded, want) {
			t.Fatalf("expanded activity missing %q:\n%s", want, expanded)
		}
	}
}

func TestTranscriptFinalizeTurnWithTextCollapsesAllActivities(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(96, 40)

	tr.startActivity()
	tr.addToolCard(&toolCard{name: "bash", response: []respNode{{text: "first detail"}}, state: cardSuccess})
	tr.finalizeActivity(time.Second, "first thought")
	tr.finalizeTurn(agentcore.AssistantMessage{})

	tr.startActivity()
	tr.addToolCard(&toolCard{name: "read_file", response: []respNode{{text: "second detail"}}, state: cardSuccess})
	tr.finalizeActivity(time.Second, "second thought")
	tr.finalizeTurn(agentcore.AssistantMessage{Content: agentcore.ContentList{
		agentcore.NewTextContent("final answer"),
	}})

	out := stripANSI(tr.renderAll())
	for _, want := range []string{
		"Thought for 1s, ran 1 shell command",
		"Thought for 1s, ran 1 tool",
		"● final answer",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("rendered transcript missing %q:\n%s", want, out)
		}
	}
	for _, hidden := range []string{"first detail", "first thought", "second detail", "second thought"} {
		if strings.Contains(out, hidden) {
			t.Fatalf("final response should collapse activity details, found %q:\n%s", hidden, out)
		}
	}
}

func TestTranscriptActivityCapsEachToolOutputAtTenLines(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(120, 80)
	tr.startActivity()
	for _, prefix := range []string{"one", "two"} {
		var b strings.Builder
		for i := 0; i < maxToolOutputLines+5; i++ {
			fmt.Fprintf(&b, "%s-line-%02d\n", prefix, i)
		}
		tr.addToolCard(&toolCard{
			name:     "bash",
			input:    map[string]any{"command": prefix},
			response: parseToolResult(b.String()),
			state:    cardSuccess,
		})
	}
	tr.finalizeActivity(time.Second, "check both tools")

	out := stripANSI(tr.renderAll())
	for _, prefix := range []string{"one", "two"} {
		for i := 0; i < maxToolOutputLines-1; i++ {
			want := fmt.Sprintf("%s-line-%02d", prefix, i)
			if !strings.Contains(out, want) {
				t.Errorf("each tool should show its own first %d lines, missing %q:\n%s", maxToolOutputLines-1, want, out)
			}
		}
		hidden := fmt.Sprintf("%s-line-%02d", prefix, maxToolOutputLines-1)
		if strings.Contains(out, hidden) {
			t.Errorf("each tool output should be capped at %d lines, found %q:\n%s", maxToolOutputLines, hidden, out)
		}
	}
	if got := strings.Count(out, "\n    ..."); got != 2 {
		t.Errorf("each tool should have its own ellipsis row, got %d:\n%s", got, out)
	}
}

func TestTranscriptCtrlOExpandsEveryActivitySummary(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(96, 40)

	tr.startActivity()
	tr.addToolCard(&toolCard{name: "bash", response: []respNode{{text: "first summary detail"}}, state: cardSuccess})
	tr.finalizeActivity(time.Second, "first thought")
	tr.finalizeTurn(agentcore.AssistantMessage{})

	tr.startActivity()
	tr.addToolCard(&toolCard{name: "read_file", response: []respNode{{text: "second summary detail"}}, state: cardSuccess})
	tr.finalizeActivity(time.Second, "second thought")
	tr.finalizeTurn(agentcore.AssistantMessage{})
	tr.appendDelta("answer")

	if !tr.toggleCollapsibles() {
		t.Fatal("toggleCollapsibles should toggle all activity summaries")
	}
	expanded := stripANSI(tr.renderAll())
	for _, want := range []string{"first summary detail", "first thought", "second summary detail", "second thought"} {
		if !strings.Contains(expanded, want) {
			t.Fatalf("expanded transcript missing %q:\n%s", want, expanded)
		}
	}
}

func TestMouseClickTogglesIndividualActivitySummary(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 100, Height: 30})
	m.transcript.startActivity()
	m.transcript.addToolCard(&toolCard{
		name:     "bash",
		response: []respNode{{text: "first detail"}},
		state:    cardSuccess,
	})
	m.transcript.finalizeActivity(time.Second, "first thought")
	m.transcript.finalizeTurn(agentcore.AssistantMessage{})
	m.transcript.startActivity()
	m.transcript.addToolCard(&toolCard{
		name:     "bash",
		response: []respNode{{text: "second detail"}},
		state:    cardSuccess,
	})
	m.transcript.finalizeActivity(time.Second, "second thought")
	m.transcript.finalizeTurn(agentcore.AssistantMessage{})
	m.transcript.collapseActivities()
	m.relayout()

	rows := strings.Split(stripANSI(m.renderContent()), "\n")
	firstSummary := -1
	for i, row := range rows {
		if strings.Contains(row, "Thought for 1s, ran 1 shell command") {
			firstSummary = i
			break
		}
	}
	if firstSummary < 0 {
		t.Fatalf("first activity summary not visible:\n%s", strings.Join(rows, "\n"))
	}

	m = apply(t, m, tea.MouseClickMsg{Button: tea.MouseLeft, X: 3, Y: firstSummary})
	m = apply(t, m, tea.MouseReleaseMsg{Button: tea.MouseLeft, X: 3, Y: firstSummary})
	if !m.transcript.blocks[0].activity.expanded {
		t.Fatal("clicking the first summary should expand its activity")
	}
	if m.transcript.blocks[1].activity.expanded {
		t.Fatal("clicking the first summary should not expand the second activity")
	}

	m = apply(t, m, tea.MouseClickMsg{Button: tea.MouseLeft, X: 3, Y: firstSummary})
	m = apply(t, m, tea.MouseReleaseMsg{Button: tea.MouseLeft, X: 3, Y: firstSummary})
	if m.transcript.blocks[0].activity.expanded {
		t.Fatal("second click should collapse the first activity")
	}
}

func TestTranscriptFinalizesThoughtBeforeAnswer(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(72, 30)
	tr.finalizeTurn(agentcore.AssistantMessage{Content: agentcore.ContentList{
		agentcore.NewThinkingContent("inspect the response"),
		agentcore.NewTextContent("final answer"),
	}})

	if len(tr.blocks) != 2 {
		t.Fatalf("block count = %d, want thought and answer", len(tr.blocks))
	}
	if tr.blocks[0].role != roleThought || tr.blocks[0].text != "inspect the response" {
		t.Errorf("thought block = %+v", tr.blocks[0])
	}
	if tr.blocks[1].role != roleAssistant || tr.blocks[1].text != "final answer" {
		t.Errorf("answer block = %+v", tr.blocks[1])
	}
}

// TestTranscriptMarkedBlocksHangingIndent verifies that body text wraps to the
// space left after the marker gutter and continuation lines align under it.
func TestTranscriptMarkedBlocksHangingIndent(t *testing.T) {
	const width = 24
	tr := newTranscript(DefaultTheme())
	tr.setSize(width, 20)
	tr.addUser("this prompt is long enough to wrap onto another line")
	tr.addSystem("recap: this recap is long enough to wrap onto another line too")

	lines := strings.Split(stripANSI(tr.renderAll()), "\n")
	for _, ln := range lines {
		if w := ui.Width(ln); w > width {
			t.Errorf("line width %d > %d: %q", w, width, ln)
		}
	}
	if !strings.HasPrefix(lines[0], "❯ ") {
		t.Fatalf("first line = %q, want ❯ gutter", lines[0])
	}
	if len(lines) < 2 || !strings.HasPrefix(lines[1], "  ") || strings.HasPrefix(lines[1], "   ") {
		t.Errorf("wrapped user continuation line = %q, want two-space indent", lines[1])
	}
	foundRecap := false
	for i, ln := range lines {
		if strings.HasPrefix(ln, "※ ") {
			foundRecap = true
			if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "  ") || strings.HasPrefix(lines[i+1], "   ") {
				t.Errorf("wrapped recap continuation line = %q, want two-space indent", lines[i+1])
			}
			break
		}
	}
	if !foundRecap {
		t.Errorf("recap marker missing from render:\n%s", strings.Join(lines, "\n"))
	}
}

// TestTranscriptScrollbar verifies the scrollbar policy: the gutter is hidden
// while the content fits (nothing to scroll) and appears only once the content
// overflows. When overflowing, a rounded pill thumb (body "█" with half-block
// caps "▄"/"▀") sits alongside the thin groove "│".
func TestTranscriptScrollbar(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(20, 4) // 4 visible rows

	// Two short lines fit in 4 rows: no scrollbar at all — no thumb, no groove.
	tr.addUser("one")
	tr.addUser("two")
	if tr.overflowing() {
		t.Fatal("transcript should not overflow while content fits")
	}
	fit := stripANSI(tr.view())
	if strings.ContainsAny(fit, "█▄▀│") {
		t.Errorf("expected no scrollbar glyphs while content fits; got:\n%q", fit)
	}

	// Enough lines to exceed 4 rows: now it overflows, thumb shrinks and the
	// groove appears.
	for i := 0; i < 10; i++ {
		tr.addUser("line")
	}
	if !tr.overflowing() {
		t.Fatal("transcript should overflow once content exceeds the viewport")
	}
	view := stripANSI(tr.view())
	if !strings.Contains(view, "▄") || !strings.Contains(view, "▀") {
		t.Errorf("expected a rounded pill thumb (▄ top, ▀ bottom) while overflowing; got:\n%q", view)
	}
	if !strings.Contains(view, "│") {
		t.Errorf("expected a groove │ while overflowing; got:\n%q", view)
	}
	if strings.Contains(view, "░") {
		t.Errorf("scrollbar no longer uses the shaded track ░; got:\n%q", view)
	}
}

// TestTranscriptScrollToRow checks the click/drag mapping: pressing the top of
// the gutter scrolls to the top, the bottom scrolls to the bottom, and it is a
// no-op when the content fits.
func TestTranscriptScrollToRow(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(20, 4)

	// Content fits: dragging must not move a non-scrollable viewport.
	tr.addUser("only line")
	tr.scrollToRow(3)
	if tr.vp.YOffset() != 0 {
		t.Errorf("scrollToRow on non-overflowing viewport moved offset to %d, want 0", tr.vp.YOffset())
	}

	for i := 0; i < 20; i++ {
		tr.addUser("line")
	}
	if !tr.overflowing() {
		t.Fatal("expected overflow after filling the transcript")
	}

	tr.scrollToRow(0)
	if !tr.vp.AtTop() {
		t.Errorf("dragging to row 0 should scroll to the top; YOffset=%d", tr.vp.YOffset())
	}

	tr.scrollToRow(tr.viewportHeight() - 1)
	if !tr.vp.AtBottom() {
		t.Errorf("dragging to the last row should scroll to the bottom; YOffset=%d", tr.vp.YOffset())
	}
}

// TestModelScrollbarDrag drives the model with mouse press/motion/release on the
// scrollbar column and asserts the drag state toggles and the viewport scrolls.
func TestModelScrollbarDrag(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 30, Height: 8})
	for i := 0; i < 40; i++ {
		m.transcript.addUser("line")
	}
	if !m.transcript.overflowing() {
		t.Fatal("expected the transcript to overflow")
	}

	col := m.width - 1
	// Press at the top of the gutter: drag begins and the view jumps to the top.
	m = apply(t, m, tea.MouseClickMsg{X: col, Y: 0, Button: tea.MouseLeft})
	if !m.draggingScrollbar {
		t.Fatal("left press on the scrollbar column should start dragging")
	}
	if !m.transcript.vp.AtTop() {
		t.Errorf("press at row 0 should scroll to top; YOffset=%d", m.transcript.vp.YOffset())
	}

	// Motion to the bottom row while held drags the thumb down.
	m = apply(t, m, tea.MouseMotionMsg{X: col, Y: m.transcript.viewportHeight() - 1, Button: tea.MouseLeft})
	if !m.transcript.vp.AtBottom() {
		t.Errorf("motion to the last row while dragging should scroll to bottom; YOffset=%d", m.transcript.vp.YOffset())
	}

	// Release ends the drag.
	m = apply(t, m, tea.MouseReleaseMsg{X: col, Y: 3, Button: tea.MouseLeft})
	if m.draggingScrollbar {
		t.Error("release should end the scrollbar drag")
	}

	// A press away from the gutter column must not start a drag.
	m = apply(t, m, tea.MouseClickMsg{X: 0, Y: 0, Button: tea.MouseLeft})
	if m.draggingScrollbar {
		t.Error("press off the scrollbar column should not start dragging")
	}
}

// TestTranscriptActivityPartsSeparatedByBlankLines verifies expanded activity
// sections (summary, thought, tool cards) read as separate paragraphs with a
// blank line between them, rather than butting up against each other.
func TestTranscriptActivityPartsSeparatedByBlankLines(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(80, 40)
	tr.startActivity()
	tr.addToolCard(&toolCard{name: "bash", input: map[string]any{"command": "pwd"}, response: []respNode{{text: "/tmp"}}, state: cardSuccess})
	tr.addToolCard(&toolCard{name: "bash", input: map[string]any{"command": "ls"}, response: []respNode{{text: "a.go"}}, state: cardSuccess})
	tr.finalizeActivity(2*time.Second, "inspect the response")

	lines := strings.Split(stripANSI(tr.renderAll()), "\n")
	find := func(sub string) int {
		for i, line := range lines {
			if strings.Contains(line, sub) {
				return i
			}
		}
		t.Fatalf("rendered transcript missing %q:\n%s", sub, strings.Join(lines, "\n"))
		return -1
	}
	summary := find("Thought for 2s")
	thought := find("inspect the response")
	first := find("bash(pwd)")
	second := find("bash(ls)")
	for _, pos := range []int{thought, first, second} {
		if pos == 0 || strings.TrimSpace(lines[pos-1]) != "" {
			t.Errorf("expected a blank line before line %d (%q):\n%s", pos, lines[pos], strings.Join(lines, "\n"))
		}
	}
	if !(summary < thought && thought < first && first < second) {
		t.Errorf("unexpected ordering summary=%d thought=%d first=%d second=%d", summary, thought, first, second)
	}
}
