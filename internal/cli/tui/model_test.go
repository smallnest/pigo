package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/smallnest/pigo/internal/agentcore"
)

// TestModelQuitKeys verifies the root model returns tea.Quit on the standard
// exit keys (Ctrl+C / Ctrl+D), which is how Bubble Tea tears down the program
// and restores the terminal from the alt-screen.
func TestModelQuitKeys(t *testing.T) {
	for _, key := range []string{"ctrl+c", "ctrl+d"} {
		m := NewModel(Options{})
		got, cmd := m.Update(keyPress(key))
		if cmd == nil {
			t.Fatalf("%s: expected a quit command, got nil", key)
		}
		if msg := cmd(); msg != (tea.QuitMsg{}) {
			t.Errorf("%s: cmd produced %T, want tea.QuitMsg", key, msg)
		}
		if !got.(Model).quitting {
			t.Errorf("%s: model should be marked quitting", key)
		}
	}
}

// TestModelViewShell verifies the empty shell renders in inline (primary-screen)
// mode with compact height (input + status bar) and MouseModeNone so the
// terminal provides native scrollback, scrollbar, and text selection.
func TestModelViewShell(t *testing.T) {
	m := NewModel(Options{Model: "test-model"})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 10})
	m = next.(Model)
	view := m.View()
	if view.AltScreen {
		t.Error("View should default to inline mode (AltScreen=false)")
	}
	if view.MouseMode != tea.MouseModeNone {
		t.Errorf("View.MouseMode = %v, want MouseModeNone", view.MouseMode)
	}
	wantRows := m.input.Height() + m.statusLineHeight()
	if got := strings.Count(view.Content, "\n") + 1; got != wantRows {
		t.Errorf("inline row count = %d, want %d", got, wantRows)
	}
	if !strings.Contains(view.Content, "test-model") {
		t.Errorf("status bar model field missing from view: %q", view.Content)
	}
	if !strings.Contains(view.Content, "❯") {
		t.Errorf("composer prompt marker missing from view: %q", view.Content)
	}
}

// TestRunEndAddsFinishedSummary verifies a completed run leaves a small ✻
// footer summarizing elapsed time, tool count, and completion clock — a section
// marker matching Claude Code's completion line. Failed runs keep their error
// footer instead of claiming completion.
func TestRunEndAddsFinishedSummary(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 20})
	m.running = true
	m.spinner.begin(time.Now().Add(-3*time.Second), "")
	m.runTools = 2
	m = apply(t, m, runEndMsg{})

	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "Finished in ") || !strings.Contains(joined, "2 tools") || !strings.Contains(joined, "done ") {
		t.Fatalf("completed run missing summary footer: %q", joined)
	}
	if out := stripANSI(m.transcript.renderAll()); !strings.Contains(out, "✻ Finished in ") {
		t.Errorf("summary footer missing ✻ marker:\n%s", out)
	}

	failed := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 20})
	failed.running = true
	failed.spinner.begin(time.Now(), "")
	failed = apply(t, failed, runEndMsg{err: errors.New("boom")})
	joined = strings.Join(blockTexts(failed.transcript), "\n")
	if strings.Contains(joined, "Finished in ") {
		t.Errorf("failed run should not show a Finished footer: %q", joined)
	}
	if !strings.Contains(joined, "Run ended: boom") {
		t.Errorf("failed run missing error footer: %q", joined)
	}
}

// TestModelNewlineKeys verifies that Shift+Enter inserts a line break at the
// cursor and preserves the already-typed text, rather than submitting. Plain
// Enter still submits, so it does not leave a newline in the buffer. Shift+Enter
// is the primary newline key (reported distinctly by terminals speaking the
// Kitty disambiguate protocol, which Bubble Tea enables by default); Ctrl+J and
// Alt+Enter are fallbacks for terminals that collapse Shift+Enter to a bare CR.
func TestModelNewlineKeys(t *testing.T) {
	var mm tea.Model = NewModel(Options{})
	mm, _ = mm.Update(tea.WindowSizeMsg{Width: 60, Height: 10})
	for _, r := range "abc" {
		mm, _ = mm.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	mm, _ = mm.Update(tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift})
	for _, r := range "def" {
		mm, _ = mm.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if got := mm.(Model).input.Value(); got != "abc\ndef" {
		t.Errorf("input = %q, want %q", got, "abc\ndef")
	}
}

// TestModelInlineFlushesCommittedBlocksToScrollback verifies inline mode
// flushes finalized blocks (banner, user turn, finalized assistant turn) via
// tea.Println while keeping streaming deltas in the live View(). A fixed (non
// "auto") theme is used so the banner is not pinned waiting for the OSC 11
// terminal-background reply.
func TestModelInlineFlushesCommittedBlocksToScrollback(t *testing.T) {
	m := NewModel(Options{Theme: "dark"})
	m.transcript.addBanner("BANNER LINE")
	next, cmd := m.Update(tea.WindowSizeMsg{Width: 60, Height: 12})
	m = next.(Model)
	if cmd == nil {
		t.Fatal("expected WindowSizeMsg to flush committed banner to scrollback")
	}
	if m.transcript.flushed != 1 {
		t.Fatalf("flushed = %d, want 1 after banner", m.transcript.flushed)
	}
	if strings.Contains(stripANSI(m.View().Content), "BANNER LINE") {
		t.Fatal("flushed banner should not remain in live inline View")
	}

	m.transcript.addUser("hello inline")
	next, cmd = m.Update(nil)
	m = next.(Model)
	if cmd == nil {
		t.Fatal("expected committed user block to emit a print command")
	}
	if m.transcript.flushed != 2 {
		t.Fatalf("flushed = %d, want 2 after user block", m.transcript.flushed)
	}

	// Streaming assistant deltas stay in the live View without advancing flushed.
	next, _ = m.Update(textDeltaMsg{delta: "streaming chunk"})
	m = next.(Model)
	if m.transcript.flushed != 2 {
		t.Fatalf("streaming assistant should not flush early: flushed = %d", m.transcript.flushed)
	}
	if !strings.Contains(stripANSI(m.View().Content), "streaming chunk") {
		t.Fatalf("expected streaming chunk in live View:\n%s", stripANSI(m.View().Content))
	}

	// Finalizing the turn flushes the assistant block and clears it from live View.
	next, cmd = m.Update(turnEndMsg{msg: agentcore.AssistantMessage{
		RoleField: agentcore.RoleAssistant,
		Content:   agentcore.ContentList{agentcore.NewTextContent("final inline answer")},
	}})
	m = next.(Model)
	if cmd == nil {
		t.Fatal("expected finalized assistant turn to emit a print command")
	}
	if m.transcript.flushed != len(m.transcript.blocks) {
		t.Fatalf("flushed = %d, want %d after turn end", m.transcript.flushed, len(m.transcript.blocks))
	}
	if strings.Contains(stripANSI(m.View().Content), "final inline answer") {
		t.Fatal("flushed assistant answer should not remain in live inline View")
	}
}

// TestModelModalUsesAltScreenAndRestoresInline verifies full-screen modals like
// /theme switch to AltScreen while open and restore inline mode on close,
// deferring scrollback flushes until after AltScreen exits.
func TestModelModalUsesAltScreenAndRestoresInline(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 60, Height: 16})
	if m.View().AltScreen {
		t.Fatal("expected inline mode before opening modal")
	}
	next, _ := m.runSlash("/theme")
	m = next.(Model)
	if !m.picker.active || !m.View().AltScreen {
		t.Fatal("expected /theme modal to enter AltScreen")
	}

	// Closing the modal via Esc restores inline mode and defers any pending flush.
	m.transcript.addSystem("notice while modal open")
	next, cmd := m.Update(keyPress("esc"))
	m = next.(Model)
	if m.picker.active || m.View().AltScreen {
		t.Fatal("closing /theme modal should restore inline mode (AltScreen=false)")
	}
	if cmd == nil {
		t.Fatal("closing modal with pending committed block should schedule deferred flush")
	}
	if m.transcript.hasCommitted() != true {
		t.Fatal("committed block should wait for deferred flush after exiting AltScreen")
	}
}

// TestModelCtrlCFallsBackToQuit verifies Ctrl+C with no selection keeps its
// interrupt/quit role (idle → quit).
func TestModelCtrlCFallsBackToQuit(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})
	next, cmd := m.Update(keyPress("ctrl+c"))
	if cmd == nil || cmd() != (tea.QuitMsg{}) {
		t.Fatal("ctrl+c without a selection should quit when idle")
	}
	if !next.(Model).quitting {
		t.Error("model should be marked quitting")
	}
}

// TestModelImagePasteInsertsPlaceholder verifies a clipboard image (already saved
// to a temp file) is stashed and shown in the composer as a compact "[Image #N]"
// placeholder, and that expandImages swaps it for an "@image:<path>" reference at
// submit so BuildUserContent attaches it as multimodal content.
func TestModelImagePasteInsertsPlaceholder(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})
	next, _ := m.Update(clipboardImageMsg{path: "/tmp/pigo-clip-1.png", ok: true})
	m = next.(Model)

	if got, want := m.input.Value(), "[Image #1]"; got != want {
		t.Errorf("composer showed %q, want placeholder %q", got, want)
	}
	if got := m.expandImages(m.input.Value()); got != "@image:/tmp/pigo-clip-1.png" {
		t.Errorf("expandImages = %q, want the @image reference", got)
	}
}

// TestModelImagePasteFallsBackToText verifies an empty clipboard image reply
// (ok=false) falls back to an OSC52 text read rather than inserting anything.
func TestModelImagePasteFallsBackToText(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})
	next, cmd := m.Update(clipboardImageMsg{ok: false})
	if cmd == nil {
		t.Fatal("no image on the clipboard should fall back to a text read command")
	}
	if got := next.(Model).input.Value(); got != "" {
		t.Errorf("composer should stay empty on fallback, got %q", got)
	}
}

// TestModelExpandImagesUnknownID verifies an unknown image id is left untouched.
func TestModelExpandImagesUnknownID(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})
	m = apply(t, m, clipboardImageMsg{path: "/tmp/a.png", ok: true})

	got := m.expandImages("see [Image #1] and [Image #7]")
	want := "see @image:/tmp/a.png and [Image #7]"
	if got != want {
		t.Errorf("expandImages = %q, want %q", got, want)
	}
}

// keyPress builds a KeyPressMsg matching String()==s for the simple keys used
// in these tests (ctrl+<letter>).
func keyPress(s string) tea.KeyPressMsg {
	switch s {
	case "ctrl+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	case "ctrl+d":
		return tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl}
	case "ctrl+y":
		return tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl}
	case "ctrl+t":
		return tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}
	case "ctrl+o":
		return tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "space":
		return tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	case "left":
		return tea.KeyPressMsg{Code: tea.KeyLeft}
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "shift+tab":
		return tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "/":
		return tea.KeyPressMsg{Code: '/', Text: "/"}
	case "super+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModSuper}
	case "super+v":
		return tea.KeyPressMsg{Code: 'v', Mod: tea.ModSuper}
	default:
		return tea.KeyPressMsg{}
	}
}

// TestModelPasteSingleLineInsertsVerbatim verifies a single-line bracketed paste
// is inserted into the editor as-is (no placeholder collapsing).
func TestModelPasteSingleLineInsertsVerbatim(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})
	m = apply(t, m, tea.PasteMsg{Content: "hello world"})
	if got := m.input.Value(); got != "hello world" {
		t.Errorf("input after paste = %q, want %q", got, "hello world")
	}
}

// TestModelPasteMultilineCollapses verifies a multi-line paste is collapsed to a
// compact "[Pasted text #N +M lines]" placeholder in the composer (Claude Code
// style) while the full body is stashed and expanded back at submit.
func TestModelPasteMultilineCollapses(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})
	m = apply(t, m, tea.PasteMsg{Content: "line1\nline2\nline3"})

	if got, want := m.input.Value(), "[Pasted text #1 +3 lines]"; got != want {
		t.Errorf("composer showed %q, want placeholder %q", got, want)
	}
	if got := m.expandPastes(m.input.Value()); got != "line1\nline2\nline3" {
		t.Errorf("expandPastes = %q, want the original body", got)
	}
}

// TestModelExpandPastesMultiple verifies several collapsed pastes each expand
// back to their own body, and an unknown id is left untouched.
func TestModelExpandPastesMultiple(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})
	m = apply(t, m, tea.PasteMsg{Content: "aaa\nbbb"})
	m = apply(t, m, tea.PasteMsg{Content: "ccc\nddd"})

	got := m.expandPastes("x [Pasted text #1 +2 lines] y [Pasted text #2 +2 lines] [Pasted text #9 +9 lines]")
	want := "x aaa\nbbb y ccc\nddd [Pasted text #9 +9 lines]"
	if got != want {
		t.Errorf("expandPastes = %q, want %q", got, want)
	}
}

// TestModelClipboardReadInsertsIntoInput verifies an OSC52 clipboard read reply
// (tea.ClipboardMsg, the response to Ctrl+V) is inserted into the editor.
func TestModelClipboardReadInsertsIntoInput(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})
	m = apply(t, m, tea.ClipboardMsg{Content: "pasted"})
	if got := m.input.Value(); got != "pasted" {
		t.Errorf("input after clipboard read = %q, want %q", got, "pasted")
	}
}

// TestModelCopyToClipboard verifies Ctrl+Y emits an OSC52 SetClipboard command
// carrying the current buffer, and is a no-op on an empty buffer.
func TestModelCopyToClipboard(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})

	// Empty buffer: no command.
	if _, cmd := m.Update(keyPress("ctrl+y")); cmd != nil {
		t.Errorf("ctrl+y on empty buffer should be a no-op, got a command")
	}

	m = apply(t, m, tea.PasteMsg{Content: "copy me"})
	_, cmd := m.Update(keyPress("ctrl+y"))
	if cmd == nil {
		t.Fatal("ctrl+y with content should emit a clipboard command")
	}
	// SetClipboard yields an unexported string-underlying message; format it to
	// read its payload without depending on the tea-internal type.
	if got := fmt.Sprintf("%s", cmd()); got != "copy me" {
		t.Errorf("clipboard command carried %q, want %q", got, "copy me")
	}
}

// TestModelSuperCCopiesSelection verifies Cmd+C (super+c) copies the mouse
// selection just like Ctrl+C, but with an empty buffer and no selection it is a
// no-op rather than quitting — Cmd+C is "copy" on macOS, never interrupt/quit.
func TestModelSuperCCopiesSelection(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})

	// No selection, empty buffer: no-op, and never a quit command.
	if next, cmd := m.Update(keyPress("super+c")); cmd != nil {
		t.Errorf("super+c with nothing to copy should be a no-op, got a command")
	} else if next.(Model).quitting {
		t.Error("super+c must never quit")
	}

	// No selection, non-empty buffer: copies the whole buffer.
	m = apply(t, m, tea.PasteMsg{Content: "buffer text"})
	if _, cmd := m.Update(keyPress("super+c")); cmd == nil {
		t.Fatal("super+c with buffer content should emit a clipboard command")
	} else if got := fmt.Sprintf("%s", cmd()); got != "buffer text" {
		t.Errorf("super+c copied %q, want %q", got, "buffer text")
	}
}

// TestModelSuperVPastes verifies Cmd+V (super+v) requests the clipboard over
// OSC52 when idle, like Ctrl+V.
func TestModelSuperVPastes(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 40, Height: 12})
	if _, cmd := m.Update(keyPress("super+v")); cmd == nil {
		t.Fatal("super+v should emit a clipboard read command when idle")
	}
}

// TestModelSubagentPanelLifecycle drives the sub-agent status panel through a
// task tool's lifecycle on the running model: a toolStartMsg(name=="task") opens
// a row, subagentProgressMsg refreshes it and it appears in the rendered View
// above the input, and the task's toolEndMsg retires it (empty panel → no rows).
func TestModelSubagentPanelLifecycle(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 20})
	m.running = true // the panel only renders while a run is in flight
	m.spinner.begin(time.Now(), "")

	m = apply(t, m, toolStartMsg{id: "task-1", name: "task", input: map[string]any{"description": "build parser"}})
	if got := m.subagents.active(); got != 1 {
		t.Fatalf("active after task start = %d, want 1", got)
	}

	m = apply(t, m, subagentProgressMsg{id: "task-1", desc: "build parser", activity: "Editing", tokens: 64})
	if row := m.subagents.byID["task-1"]; row == nil || row.activity != "Editing" {
		t.Fatalf("row after progress = %+v, want activity=Editing", row)
	}
	// The panel line is identified by its live activity text. The compact tool
	// transcript also uses ⏺, so the marker alone is not unique.
	if view := m.View().Content; !strings.Contains(view, "Editing") {
		t.Errorf("view missing panel line: %q", view)
	}

	// A non-task tool must not open a panel row.
	m = apply(t, m, toolStartMsg{id: "read-1", name: "read_file", input: map[string]any{"path": "/x"}})
	if got := m.subagents.active(); got != 1 {
		t.Errorf("active after non-task start = %d, want 1", got)
	}

	m = apply(t, m, toolEndMsg{id: "task-1", ok: true, result: "done"})
	if got := m.subagents.active(); got != 0 {
		t.Errorf("active after task end = %d, want 0", got)
	}
	if view := m.View().Content; strings.Contains(view, "Editing") {
		t.Errorf("view still shows retired panel line: %q", view)
	}
}

// TestModelCompactionIndicator verifies compactionStartMsg pins the spinner to
// "Compacting conversation…" while summarization runs, and compactionMsg clears
// the label and records the "(context compacted)" system note.
func TestModelCompactionIndicator(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 20})
	m.running = true
	m.spinner.begin(time.Now(), "")

	m = apply(t, m, compactionStartMsg{})
	if view := stripANSI(m.spinner.view(120)); !strings.Contains(view, "Compacting conversation…") {
		t.Errorf("spinner view %q should show the compaction label", view)
	}

	m = apply(t, m, compactionMsg{})
	if m.spinner.pinned != "" {
		t.Errorf("compactionMsg should unpin the spinner, got %q", m.spinner.pinned)
	}
	if joined := strings.Join(blockTexts(m.transcript), "\n"); !strings.Contains(joined, "(context compacted)") {
		t.Errorf("transcript should note the compaction, got:\n%s", joined)
	}
}

// TestModelSubagentPanelHeightReservation verifies the panel's rows are reserved
// out of the transcript height so the total shell height is unchanged whether or
// not sub-agents are active.
func TestModelSubagentPanelHeightReservation(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 20})
	m.running = true
	m.spinner.begin(time.Now(), "")
	m.relayout()
	base := m.transcript.viewportHeight()

	m = apply(t, m, toolStartMsg{id: "t1", name: "task", input: map[string]any{"description": "a"}})
	m = apply(t, m, toolStartMsg{id: "t2", name: "task", input: map[string]any{"description": "b"}})
	if got := m.transcript.viewportHeight(); got != base-2 {
		t.Errorf("transcript height with 2 panel rows = %d, want %d (base %d - 2)", got, base-2, base)
	}
	// Every rendered inline frame stays within Height rows regardless of the panel.
	if got := strings.Count(m.View().Content, "\n") + 1; got > 20 {
		t.Errorf("inline row count = %d, want <= 20", got)
	}
}

// TestModelSubagentPanelNavigation verifies that while a run streams and the
// composer is empty, ↓/↑ move the panel cursor, Enter expands the selected row's
// accumulated output inline (fed by tool-update deltas), and Esc collapses/clears
// the selection rather than interrupting the run.
func TestModelSubagentPanelNavigation(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 24})
	m.running = true
	m.spinner.begin(time.Now(), "")
	m = apply(t, m, toolStartMsg{id: "a", name: "task", input: map[string]any{"description": "task A"}})
	m = apply(t, m, toolStartMsg{id: "b", name: "task", input: map[string]any{"description": "task B"}})
	// A sub-agent's forwarded text arrives as an incremental tool-update delta.
	m = apply(t, m, toolUpdateMsg{id: "b", partial: "output of B"})

	// ↓ selects the top row, a second ↓ moves to row b.
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if !m.subagents.hasSelection() || m.subagents.selected != 0 {
		t.Fatalf("after down: selected=%d hasSel=%v, want 0/true", m.subagents.selected, m.subagents.hasSelection())
	}
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyDown})

	// Enter expands the selected row; its accumulated output shows in the render.
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := m.subagents.expandedID(); got != "b" {
		t.Fatalf("expandedID after enter = %q, want b", got)
	}
	if !strings.Contains(m.renderContent(), "output of B") {
		t.Errorf("expanded render missing sub-agent output:\n%s", m.renderContent())
	}

	// Esc collapses/clears the selection and does NOT quit (no quit command).
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if m.subagents.hasSelection() {
		t.Error("esc should clear the panel selection")
	}
	if cmd != nil {
		if _, isQuit := cmd().(tea.QuitMsg); isQuit {
			t.Error("esc with an active selection should not quit the program")
		}
	}
}

// TestModelSubagentEscReturnsToInput verifies the one-key escape ("escape hatch: one key back to the input box"):
// while a sub-agent runs the composer is blurred (no typing), and after arrowing
// into the panel a single Esc both clears the selection and re-focuses the input
// box — so returning to the composer never requires more than one press and never
// interrupts the run.
func TestModelSubagentEscReturnsToInput(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 24})
	m.running = true
	m.spinner.begin(time.Now(), "")
	m.input.Blur() // the composer is blurred for the duration of a run (startPrompt)
	m = apply(t, m, toolStartMsg{id: "a", name: "task", input: map[string]any{"description": "task A"}})

	// Arrow into the panel: a selection is now active while the input stays blurred.
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if !m.subagents.hasSelection() {
		t.Fatal("down should select a sub-agent row")
	}
	if m.input.Focused() {
		t.Fatal("the composer should be blurred while a sub-agent run streams")
	}

	// One Esc escapes: selection cleared AND the input box re-focused, in a single
	// press, without interrupting the run.
	next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = next.(Model)
	if m.subagents.hasSelection() {
		t.Error("one Esc should clear the panel selection")
	}
	if !m.input.Focused() {
		t.Error("one Esc should re-focus the input box (return to the composer)")
	}
	if !m.running {
		t.Error("escaping the panel selection must not interrupt the run")
	}
}

// TestModelPromptHistoryNavigation verifies shell-like prompt history: after
// submitting two prompts, ↑ from an empty composer recalls the most recent, a
// second ↑ walks further back, ↓ walks forward again, and a final ↓ restores the
// (empty) live draft. With no run starter wired, submit records history and
// leaves the composer idle/focused, so the arrow keys route to historyPrev /
// historyNext.
func TestModelPromptHistoryNavigation(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 12})

	submit := func(s string) {
		for _, r := range s {
			m = apply(t, m, runeKey(r))
		}
		m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	submit("first prompt")
	submit("second prompt")

	if m.input.Value() != "" {
		t.Fatalf("composer should be empty after submit, got %q", m.input.Value())
	}

	// ↑ recalls the newest entry, a second ↑ the older one.
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if got := m.input.Value(); got != "second prompt" {
		t.Errorf("first ↑ recalled %q, want %q", got, "second prompt")
	}
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if got := m.input.Value(); got != "first prompt" {
		t.Errorf("second ↑ recalled %q, want %q", got, "first prompt")
	}

	// ↓ walks forward to the newer entry, then past it to restore the live draft.
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if got := m.input.Value(); got != "second prompt" {
		t.Errorf("↓ walked to %q, want %q", got, "second prompt")
	}
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if got := m.input.Value(); got != "" {
		t.Errorf("↓ past newest should restore the empty draft, got %q", got)
	}
}

// TestModelPromptHistoryDedupsAndStashesDraft verifies two shell-like behaviors:
// a consecutive-duplicate submit is not stored twice, and an in-progress draft is
// stashed when browsing begins so ↓ past the newest entry brings it back.
func TestModelPromptHistoryDedupsAndStashesDraft(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 12})

	submit := func(s string) {
		for _, r := range s {
			m = apply(t, m, runeKey(r))
		}
		m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	submit("same")
	submit("same") // consecutive duplicate — must not be stored twice
	if len(m.history) != 1 {
		t.Fatalf("history = %v, want a single deduped entry", m.history)
	}

	// Type a fresh draft, then browse: ↑ stashes the draft and recalls history,
	// ↓ past the newest entry restores the stashed draft verbatim.
	for _, r := range "draft" {
		m = apply(t, m, runeKey(r))
	}
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if got := m.input.Value(); got != "same" {
		t.Errorf("↑ recalled %q, want %q", got, "same")
	}
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyDown})
	if got := m.input.Value(); got != "draft" {
		t.Errorf("↓ should restore the stashed draft %q, got %q", "draft", got)
	}
}

// TestModelStreamingTurnDefersPrintlnUntilLiveCleared verifies that committing
// a streamed assistant turn defers tea.Println until after Bubble Tea's flush
// ticker erases the unrendered live streaming lines, keeps subsequent chunks
// ordered in FIFO order, and never livelocks if a new stream starts before the
// deferred flush fires.
func TestModelStreamingTurnDefersPrintlnUntilLiveCleared(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 60, Height: 16})
	m.running = true

	// Stream raw Markdown into the live region.
	next, _ := m.Update(textDeltaMsg{delta: "**北京实时天气**"})
	m = next.(Model)
	if !m.liveWasVisible {
		t.Fatal("expected liveWasVisible=true after streaming delta")
	}

	// Finalizing the turn drains the rendered block into pendingPrint, clears the
	// live view immediately, and defers tea.Println via flushScrollbackMsg.
	next, cmd := m.Update(turnEndMsg{msg: agentcore.AssistantMessage{
		RoleField: agentcore.RoleAssistant,
		Content:   agentcore.ContentList{agentcore.NewTextContent("**北京实时天气**")},
	}})
	m = next.(Model)
	if m.transcript.flushed != len(m.transcript.blocks) {
		t.Fatalf("flushed = %d, want %d after turn end", m.transcript.flushed, len(m.transcript.blocks))
	}
	if strings.Contains(stripANSI(m.View().Content), "北京实时天气") {
		t.Fatalf("expected live view cleared after turn end:\n%s", stripANSI(m.View().Content))
	}
	if !m.printDeferred {
		t.Fatal("expected printDeferred=true when transitioning from live streaming text to scrollback")
	}
	if len(m.pendingPrint) != 1 || !strings.Contains(stripANSI(m.pendingPrint[0]), "北京实时天气") {
		t.Fatalf("unexpected pendingPrint after turn end: %#v", m.pendingPrint)
	}
	if cmd == nil {
		t.Fatal("expected deferred flush timer cmd")
	}

	// A runEndMsg arriving while deferred appends in FIFO order without flushing early.
	next, _ = m.Update(runEndMsg{})
	m = next.(Model)
	if !m.printDeferred {
		t.Fatal("expected printDeferred to remain true while timer is in flight")
	}
	if len(m.pendingPrint) < 1 || !strings.Contains(stripANSI(m.pendingPrint[0]), "北京实时天气") {
		t.Fatalf("expected first pendingPrint chunk to remain the assistant turn: %#v", m.pendingPrint)
	}

	// Even if a new streaming turn starts before the timer fires, flushScrollbackMsg
	// must flush without re-deferring/livelocking.
	m.liveWasVisible = true
	next, flushCmd := m.Update(flushScrollbackMsg{})
	m = next.(Model)
	if m.printDeferred {
		t.Fatal("flushScrollbackMsg must not re-defer and livelock")
	}
	if len(m.pendingPrint) != 0 {
		t.Fatalf("expected pendingPrint drained on flushScrollbackMsg, got %d chunks", len(m.pendingPrint))
	}
	if flushCmd == nil {
		t.Fatal("expected flushScrollbackMsg to emit tea.Println cmd")
	}
}

func TestSplitScrollbackChunks(t *testing.T) {
	// Fits in a single chunk.
	if got := splitScrollbackChunks("a\nb\n", 5); len(got) != 1 || got[0] != "a\nb\n" {
		t.Fatalf("single chunk = %#v", got)
	}

	// Keeps trailing blank line attached instead of emitting an empty chunk.
	got := splitScrollbackChunks("l1\nl2\nl3\nl4\n", 2)
	if len(got) != 3 {
		t.Fatalf("got %d chunks (%#v), want 3", len(got), got)
	}
	for i, ch := range got {
		if ch == "" {
			t.Fatalf("chunk %d must not be empty", i)
		}
		if lines := strings.Count(ch, "\n") + 1; lines > 2 {
			t.Fatalf("chunk %d has %d lines (>2): %#v", i, lines, ch)
		}
	}
	if got[2] != "l4\n" {
		t.Fatalf("expected trailing newline attached to last chunk, got %#v", got[2])
	}

	// maxLines=1 substitutes space for a solitary blank line so insertAbove emits it.
	gotOne := splitScrollbackChunks("a\n\nb", 1)
	if len(gotOne) != 3 || gotOne[0] != "a" || gotOne[1] != " " || gotOne[2] != "b" {
		t.Fatalf("maxLines=1 chunks = %#v", gotOne)
	}
}

func TestModelFrameShrinkDefersPrintlnForSlashMenuAndMultilineInput(t *testing.T) {
	t.Run("slash menu close defers println", func(t *testing.T) {
		m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 20})
		m = typeInto(t, m, "/he").(Model)
		if !m.menu.active {
			t.Fatal("expected slash menu active")
		}
		tallFrame := m.lastFrameHeight
		next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = next.(Model)
		if m.menu.active {
			t.Fatal("expected slash menu closed on enter")
		}
		if m.lastFrameHeight >= tallFrame {
			t.Fatalf("expected frame height to shrink: before=%d after=%d", tallFrame, m.lastFrameHeight)
		}
		if !m.printDeferred {
			t.Fatal("expected printDeferred=true after frame shrank on slash menu close")
		}
		if cmd == nil {
			t.Fatal("expected deferred flush timer cmd")
		}
		next, flushCmd := m.Update(flushScrollbackMsg{})
		m = next.(Model)
		if m.printDeferred || len(m.pendingPrint) != 0 || flushCmd == nil {
			t.Fatalf("expected deferred output flushed on flushScrollbackMsg (deferred=%v pending=%d cmdNil=%v)",
				m.printDeferred, len(m.pendingPrint), flushCmd == nil)
		}
	})

	t.Run("multiline input submit defers println", func(t *testing.T) {
		m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 20})
		m.input.SetValue("line1\nline2\nline3")
		next, _ := m.Update(nil)
		m = next.(Model)
		tallFrame := m.lastFrameHeight
		next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = next.(Model)
		if m.lastFrameHeight >= tallFrame {
			t.Fatalf("expected frame height to shrink after multiline submit: before=%d after=%d", tallFrame, m.lastFrameHeight)
		}
		if !m.printDeferred || cmd == nil {
			t.Fatal("expected deferred println after multiline input shrank")
		}
		next, flushCmd := m.Update(flushScrollbackMsg{})
		m = next.(Model)
		if m.printDeferred || len(m.pendingPrint) != 0 || flushCmd == nil {
			t.Fatal("expected deferred multiline prompt flushed")
		}
	})
}

func TestModelQuickQuitFlushesPendingPrint(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 20})
	m.pendingPrint = []string{"pending final line\n"}
	m.printDeferred = true
	next, cmd := m.Update(keyPress("ctrl+c"))
	m = next.(Model)
	if !m.quitting {
		t.Fatal("expected quitting=true")
	}
	if len(m.pendingPrint) != 0 {
		t.Fatalf("expected pendingPrint flushed on quit, got %d", len(m.pendingPrint))
	}
	if cmd == nil {
		t.Fatal("expected sequence cmd flushing pendingPrint before quit")
	}
}

func TestModelCtrlORedrawsFlushedCollapsible(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 20})
	m.transcript.startActivity()
	m.transcript.addToolCard(&toolCard{
		name:     "bash",
		input:    map[string]any{"command": "ls"},
		response: []respNode{{text: "a.go"}},
		state:    cardSuccess,
	})
	m.transcript.finalizeActivity(time.Second, "thinking")
	m.transcript.finalizeTurn(agentcore.AssistantMessage{})
	m.transcript.closeActivity()
	next, _ := m.Update(nil)
	m = next.(Model)
	if m.transcript.flushed == 0 {
		t.Fatal("expected completed activity flushed")
	}
	m.pendingClearScreen = false
	next, cmd := m.Update(keyPress("ctrl+o"))
	m = next.(Model)
	if cmd == nil {
		t.Fatal("expected clear+reprint cmd after ctrl+o on flushed activity")
	}
	if m.printDeferred {
		next, flushCmd := m.Update(flushScrollbackMsg{})
		m = next.(Model)
		if flushCmd == nil {
			t.Fatal("expected deferred flush cmd after ctrl+o")
		}
	}
	if m.transcript.flushed != len(m.transcript.blocks) {
		t.Fatalf("expected re-flushed after ctrl+o, flushed=%d blocks=%d", m.transcript.flushed, len(m.transcript.blocks))
	}
}

func TestModelBackgroundColorMsgRepaintsPinnedBanner(t *testing.T) {
	m := NewModel(Options{Theme: "auto"})
	m.transcript.addBanner("STARTUP BANNER")
	m = apply(t, m, tea.WindowSizeMsg{Width: 80, Height: 20})
	if !m.awaitingBackground || !m.transcript.bannerPinned {
		t.Fatal("auto theme should keep the banner pinned until the OSC 11 reply")
	}
	if m.transcript.flushed != 0 {
		t.Fatalf("pinned banner must not be flushed before the probe resolves, flushed = %d", m.transcript.flushed)
	}
	if !strings.Contains(stripANSI(m.View().Content), "STARTUP BANNER") {
		t.Fatal("pinned banner should render in the live inline view")
	}

	// Flip dark -> light via BackgroundColorMsg (white background).
	next, _ := m.Update(tea.BackgroundColorMsg{Color: lipgloss.Color("#ffffff")})
	m = next.(Model)
	if m.theme.Dark {
		t.Fatal("expected auto theme to switch to light palette")
	}
	if m.awaitingBackground || m.transcript.bannerPinned {
		t.Fatal("background reply must release the banner pin")
	}
	if m.pendingClearScreen {
		t.Fatal("banner repaint must not request a clear screen; inline ClearScreen cannot erase scrollback")
	}
	if m.transcript.flushed != 1 || len(m.pendingPrint) != 1 {
		t.Fatalf("expected the banner drained once after release, flushed=%d pending=%d",
			m.transcript.flushed, len(m.pendingPrint))
	}
	if strings.Contains(stripANSI(m.View().Content), "STARTUP BANNER") {
		t.Fatal("released banner should leave the live inline view")
	}
	if m.printDeferred {
		next, flushCmd := m.Update(flushScrollbackMsg{})
		m = next.(Model)
		if flushCmd == nil {
			t.Fatal("expected deferred banner flush on flushScrollbackMsg")
		}
		if len(m.pendingPrint) != 0 {
			t.Fatalf("expected pendingPrint drained by the flush, got %d chunks", len(m.pendingPrint))
		}
	}
}

// TestModelBackgroundProbeTimeoutReleasesBanner guards the safety valve: a
// terminal that never answers OSC 11 must still get its banner into scrollback.
func TestModelBackgroundProbeTimeoutReleasesBanner(t *testing.T) {
	m := NewModel(Options{Theme: "auto"})
	m.transcript.addBanner("STARTUP BANNER")
	m = apply(t, m, tea.WindowSizeMsg{Width: 80, Height: 20})
	if m.transcript.flushed != 0 {
		t.Fatalf("pinned banner flushed early: flushed = %d", m.transcript.flushed)
	}
	next, _ := m.Update(backgroundProbeTimeoutMsg{})
	m = next.(Model)
	if m.awaitingBackground || m.transcript.bannerPinned {
		t.Fatal("probe timeout must release the banner pin")
	}
	if m.transcript.flushed != 1 || len(m.pendingPrint) != 1 {
		t.Fatalf("expected the banner drained once after timeout, flushed=%d pending=%d",
			m.transcript.flushed, len(m.pendingPrint))
	}
	if m.pendingClearScreen {
		t.Fatal("timeout release must not request a clear screen")
	}
}

// TestModelCtrlOExpandsTallActivityGroupWithoutClipping is the model-level
// guard for Ctrl+O on a live activity group of many finished tool calls: the
// expanded group is far taller than the inline frame, so its finished prefix has
// to be printed into scrollback instead of being cut off at the top (which used
// to leave only the last three or four cards visible).
func TestModelCtrlOExpandsTallActivityGroupWithoutClipping(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 100, Height: 45})
	m.running = true
	m.transcript.startActivity()
	// Collapsed cards are a header row each, so it takes a few more of them for
	// the group to overflow the inline frame and force a spill.
	for i := 0; i < 20; i++ {
		rows := make([]respNode, 0, 12)
		for j := 0; j < 12; j++ {
			rows = append(rows, respNode{text: fmt.Sprintf("cmd-%02d row%02d", i, j)})
		}
		m.transcript.addToolCard(&toolCard{
			id:       fmt.Sprintf("c%d", i),
			name:     "bash",
			input:    map[string]any{"command": fmt.Sprintf("cmd-%02d", i)},
			response: rows,
			state:    cardSuccess,
		})
	}
	m.transcript.finalizeActivity(2*time.Second, "inspect the build output")

	next, _ := m.Update(nil)
	m = next.(Model)
	if !m.transcript.spilledAny {
		t.Fatal("collapsed group overflows the frame and should have been spilled")
	}
	if rows := countRows(m.transcript.liveContent()); rows > m.liveRowBudget() {
		t.Fatalf("live region clipped after the collapsed spill: %d rows > %d budget", rows, m.liveRowBudget())
	}

	next, _ = m.Update(keyPress("ctrl+o"))
	m = next.(Model)
	if !m.transcript.spilledAny {
		t.Fatal("expanded group must spill its finished prefix into scrollback")
	}
	if rows := countRows(m.transcript.liveContent()); rows > m.liveRowBudget() {
		t.Fatalf("expanded live region clipped: %d rows > %d budget", rows, m.liveRowBudget())
	}
	// The scrollback copy is fresh (the screen was cleared and replayed), so the
	// frame itself must be clear of cards and the replay must carry all of them.
	if got := countRows(stripANSI(m.renderContent())); got > m.height {
		t.Fatalf("expanded frame is %d rows, taller than the %d-row terminal", got, m.height)
	}
	all := stripANSI(m.transcript.renderAll())
	for i := 0; i < 20; i++ {
		if !strings.Contains(all, fmt.Sprintf("cmd-%02d row08", i)) {
			t.Errorf("expanded card cmd-%02d output missing from the transcript", i)
		}
	}
}

// TestModelLateBackgroundReplyDoesNotReprintBanner covers a terminal that
// answers the OSC 11 probe only after the 500ms safety valve already released
// the pin: the banner is then in scrollback, and the dark→light flip must not
// put a second copy on screen. The pre-pin code did exactly that — it reset the
// flush cursor and requested ClearScreen, which in inline mode clears only the
// live frame and never scrollback.
func TestModelLateBackgroundReplyDoesNotReprintBanner(t *testing.T) {
	m := NewModel(Options{Theme: "auto"})
	m.transcript.addBanner("STARTUP BANNER")
	m = apply(t, m, tea.WindowSizeMsg{Width: 80, Height: 20})

	// The probe never answered in time, so the timeout released the pin and the
	// banner was flushed once.
	next, _ := m.Update(backgroundProbeTimeoutMsg{})
	m = next.(Model)
	if m.transcript.flushed != 1 {
		t.Fatalf("timeout should flush the banner once, flushed = %d", m.transcript.flushed)
	}
	if m.printDeferred {
		next, flushCmd := m.Update(flushScrollbackMsg{})
		m = next.(Model)
		if flushCmd == nil {
			t.Fatal("expected the deferred banner flush on flushScrollbackMsg")
		}
	}
	if len(m.pendingPrint) != 0 {
		t.Fatalf("banner should already be printed, pending = %d", len(m.pendingPrint))
	}

	// The slow reply finally lands with a light background.
	next, _ = m.Update(tea.BackgroundColorMsg{Color: lipgloss.Color("#ffffff")})
	m = next.(Model)
	if m.theme.Dark {
		t.Fatal("expected the auto theme to flip to light")
	}
	if m.transcript.flushed != 1 || len(m.pendingPrint) != 0 {
		t.Fatalf("late reply must not queue a second banner: flushed=%d pending=%d",
			m.transcript.flushed, len(m.pendingPrint))
	}
	if m.pendingClearScreen {
		t.Fatal("late reply must not request a clear screen")
	}
	if strings.Contains(stripANSI(m.View().Content), "STARTUP BANNER") {
		t.Fatal("late reply must not put the banner back into the live view")
	}
}

// TestShellEscapeRunsLocally verifies a "!cmd" submit runs the command off the
// tea goroutine and folds its output into the transcript without starting an
// agent run, mirroring Claude Code / Codex shell escapes.
func TestShellEscapeRunsLocally(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 20})
	m.input.SetValue("!echo hi-tui")
	next, cmd := m.submit()
	m = next.(Model)
	if cmd == nil {
		t.Fatal("submit returned nil cmd for a shell escape")
	}
	if m.running {
		t.Fatal("shell escape must not flip the model to running")
	}
	if !m.shellRunning {
		t.Fatal("model should be marked shellRunning while the command runs")
	}
	msgAny := cmd()
	msg, ok := msgAny.(shellEscapeMsg)
	if !ok {
		t.Fatalf("cmd produced %T, want shellEscapeMsg", msgAny)
	}
	if strings.TrimSpace(msg.output) != "hi-tui" {
		t.Fatalf("output = %q, want hi-tui", msg.output)
	}
	m = apply(t, m, msg)
	if m.shellRunning {
		t.Fatal("shellRunning should clear once the result lands")
	}
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "hi-tui") {
		t.Fatalf("transcript missing shell output: %q", joined)
	}
	if !strings.Contains(joined, "! echo hi-tui") {
		t.Fatalf("transcript missing command echo: %q", joined)
	}
}

// TestShellEscapeRefusedWhileRunning verifies a second submit is refused with a
// note while a shell escape is still in flight, so outputs cannot interleave.
func TestShellEscapeRefusedWhileRunning(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 20})
	m.shellRunning = true
	m.input.SetValue("!echo again")
	next, _ := m.submit()
	m = next.(Model)
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "a shell command is already running") {
		t.Fatalf("expected a busy note, got: %q", joined)
	}
}

// TestShellEscapeNonZeroExit verifies a failing command surfaces its exit code
// as a system note.
func TestShellEscapeNonZeroExit(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 80, Height: 20})
	m.transcript.addUser("! exit 5")
	m.shellRunning = true
	m = apply(t, m, shellEscapeMsg{command: "exit 5", exit: 5})
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "(exit 5)") {
		t.Fatalf("expected exit note, got: %q", joined)
	}
}
