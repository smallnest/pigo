package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/cli/ui"
)

// ctrlKey builds a Ctrl+<letter> key press matching String()=="ctrl+<letter>".
func ctrlKey(r rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: r, Mod: tea.ModCtrl}
}

// TestParseToolResult verifies depth inference from leading spaces and trailing
// blank-line trimming.
func TestParseToolResult(t *testing.T) {
	nodes := parseToolResult("root\n  child\n    grandchild\n\n")
	if len(nodes) != 3 {
		t.Fatalf("node count = %d, want 3 (trailing blank trimmed)", len(nodes))
	}
	want := []respNode{
		{text: "root", depth: 0},
		{text: "child", depth: 1},
		{text: "grandchild", depth: 2},
	}
	for i, w := range want {
		if nodes[i] != w {
			t.Errorf("node[%d] = %+v, want %+v", i, nodes[i], w)
		}
	}
}

func TestParseToolResultCRLFCRAndBlankLines(t *testing.T) {
	nodes := parseToolResult("first\r\n\r\n\t\t\r\n  second\r\nprogress 10%\rprogress 20%\r\n   \nthird")
	want := []respNode{
		{text: "first", depth: 0},
		{text: "second", depth: 1},
		{text: "progress 20%", depth: 0},
		{text: "third", depth: 0},
	}
	if len(nodes) != len(want) {
		t.Fatalf("nodes = %+v, want %+v", nodes, want)
	}
	for i := range want {
		if nodes[i] != want[i] {
			t.Errorf("node[%d] = %+v, want %+v", i, nodes[i], want[i])
		}
	}
}

func TestToolCardSkipsBlankOutputRows(t *testing.T) {
	theme := DefaultTheme()
	var b strings.Builder
	b.WriteString("=== https://example.test\n\n\n\t\t\n\n")
	for i := 0; i < 20; i++ {
		b.WriteString("\r\n")
	}
	b.WriteString("<html>\n</html>\n")
	card := toolCard{name: "bash", response: parseToolResult(b.String()), state: cardSuccess, expanded: true}
	out := stripANSI(card.render(theme, 80))
	lines := strings.Split(out, "\n")
	if len(lines) != 4 {
		t.Fatalf("render produced %d lines, want header + 3 output lines:\n%s", len(lines), out)
	}
	for i, ln := range lines[1:] {
		if strings.TrimSpace(ln) == "" || strings.TrimSpace(ln) == "\r" {
			t.Errorf("blank output row %d: %q", i+1, ln)
		}
	}
}

// TestToolCardRender checks the compact header (status-colored marker + name and
// primary argument), the ⎿ output gutter with hanging indentation, and that the
// marker color reflects the card state. It also guards against the old bordered
// card and section headings returning.
func TestToolCardRender(t *testing.T) {
	theme := DefaultTheme()
	cases := []struct {
		name  string
		state cardState
	}{
		{"running", cardRunning},
		{"success", cardSuccess},
		{"warn", cardWarn},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			card := toolCard{
				id:       "1",
				name:     "read_file",
				input:    map[string]any{"path": "/tmp/x"},
				response: parseToolResult("line one\n  nested"),
				state:    tc.state,
				expanded: true,
			}
			raw := card.render(theme, 60)
			out := stripANSI(raw)
			lines := strings.Split(out, "\n")
			if len(lines) != 3 {
				t.Fatalf("render produced %d lines, want 3:\n%s", len(lines), out)
			}
			if lines[0] != "⏺ read_file(/tmp/x)" {
				t.Errorf("header line = %q, want %q", lines[0], "⏺ read_file(/tmp/x)")
			}
			if lines[1] != "  ⎿ line one" {
				t.Errorf("first output line = %q, want %q", lines[1], "  ⎿ line one")
			}
			if lines[2] != "      nested" {
				t.Errorf("nested output line = %q, want %q", lines[2], "      nested")
			}

			var marker string
			switch tc.state {
			case cardSuccess:
				marker = theme.Success.Render("⏺")
			case cardWarn:
				marker = theme.Warn.Render("⏺")
			default:
				marker = theme.System.Render("⏺")
			}
			if !strings.Contains(raw, marker) {
				t.Errorf("render missing status-colored marker %q\n%s", marker, raw)
			}

			for _, unwanted := range []string{
				"╭", "╮", "╰", "╯", "│", "─",
				"Input arguments", "↳ Response", "± Diff",
			} {
				if strings.Contains(out, unwanted) {
					t.Errorf("compact render should not contain %q\n%s", unwanted, out)
				}
			}
		})
	}
}

// TestToolCardCollapsedHidesOutputUntilExpanded verifies a collapsed card shows
// only its header and a one-line Ctrl+O hint, while an expanded card reveals
// up to maxToolOutputLines rows with an ellipsis when truncated.
func TestToolCardCollapsedHidesOutputUntilExpanded(t *testing.T) {
	theme := DefaultTheme()
	var b strings.Builder
	for i := 0; i < 13; i++ {
		b.WriteString("resp-line-")
		b.WriteByte(byte('a' + i))
		b.WriteByte('\n')
	}
	card := toolCard{name: "grep", response: parseToolResult(b.String()), state: cardSuccess}

	collapsed := stripANSI(card.render(theme, 60))
	collapsedLines := strings.Split(collapsed, "\n")
	if len(collapsedLines) != 1 {
		t.Fatalf("collapsed card has %d lines, want the header alone\n%s", len(collapsedLines), collapsed)
	}
	if collapsedLines[0] != "⏺ grep" {
		t.Errorf("collapsed header = %q, want %q", collapsedLines[0], "⏺ grep")
	}
	if strings.Contains(collapsed, "resp-line-") {
		t.Errorf("collapsed card should hide output\n%s", collapsed)
	}
	if strings.Contains(collapsed, "ctrl+o") {
		t.Errorf("collapsed card should not carry a Ctrl+O hint row\n%s", collapsed)
	}

	card.expanded = true
	expanded := stripANSI(card.render(theme, 60))
	if strings.Contains(expanded, "ctrl+o") {
		t.Errorf("expanded card should not show the Ctrl+O hint\n%s", expanded)
	}
	if !strings.Contains(expanded, "resp-line-i") {
		t.Errorf("expanded card should show output up to the cap\n%s", expanded)
	}
	if strings.Contains(expanded, "resp-line-j") {
		t.Errorf("expanded card should hide output past the cap\n%s", expanded)
	}
	if got := strings.Count(expanded, "resp-line-"); got != maxToolOutputLines-1 {
		t.Errorf("expanded card shows %d output lines, want %d\n%s", got, maxToolOutputLines-1, expanded)
	}
	if !strings.HasSuffix(expanded, "    …") {
		t.Errorf("expanded card should end with an ellipsis when truncated\n%s", expanded)
	}
}

// TestToolCardWrappedOutputHang verifies wrapped output keeps the first-line ⎿
// gutter and aligns continuation text under the output body.
func TestToolCardWrappedOutputHang(t *testing.T) {
	theme := DefaultTheme()
	card := toolCard{
		name:     "bash",
		input:    map[string]any{"command": "echo hi"},
		response: parseToolResult("0123456789abcdefghij"),
		state:    cardSuccess,
		expanded: true,
	}
	out := stripANSI(card.render(theme, 20))
	lines := strings.Split(out, "\n")
	if len(lines) != 3 {
		t.Fatalf("render produced %d lines, want 3:\n%s", len(lines), out)
	}
	want := []string{"⏺ bash(echo hi)", "  ⎿ 0123456789abcdef", "    ghij"}
	for i, w := range want {
		if lines[i] != w {
			t.Errorf("line %d = %q, want %q", i, lines[i], w)
		}
		if got := ui.Width(lines[i]); got > 20 {
			t.Errorf("line %d width = %d, want <= 20: %q", i, got, lines[i])
		}
	}
}

// TestToolCardCollapsedHidesWrappedOutput verifies a collapsed card hides even
// output that would wrap, while an expanded card renders wrapped rows up to
// the cap.
func TestToolCardCollapsedHidesWrappedOutput(t *testing.T) {
	theme := DefaultTheme()
	card := toolCard{
		name:     "bash",
		input:    map[string]any{"command": "printf long"},
		response: parseToolResult(strings.Repeat("0123456789abcdef", 20)),
		state:    cardSuccess,
	}
	out := stripANSI(card.render(theme, 20))
	lines := strings.Split(out, "\n")
	if len(lines) != 1 {
		t.Fatalf("render produced %d lines, want the header alone\n%s", len(lines), out)
	}
	if strings.Contains(out, "ctrl+o") || strings.Contains(out, "0123456789abcdef") {
		t.Errorf("collapsed card should hide both the hint and the output\n%s", out)
	}
	if got := ui.Width(lines[0]); got > 20 {
		t.Errorf("collapsed header width = %d, want <= 20: %q", got, lines[0])
	}

	card.expanded = true
	expanded := stripANSI(card.render(theme, 20))
	if !strings.Contains(expanded, "0123456789abcdef") {
		t.Errorf("expanded card should show wrapped output\n%s", expanded)
	}
	if strings.Contains(expanded, "ctrl+o") {
		t.Errorf("expanded card should not show the Ctrl+O hint\n%s", expanded)
	}
	expandedLines := strings.Split(expanded, "\n")
	if len(expandedLines) != maxToolOutputLines+1 {
		t.Fatalf("expanded card has %d lines, want %d including header\n%s", len(expandedLines), maxToolOutputLines+1, expanded)
	}
	if expandedLines[len(expandedLines)-1] != "    …" {
		t.Errorf("expanded card last line = %q, want %q", expandedLines[len(expandedLines)-1], "    …")
	}
}

// TestModelToolCardFlow drives the model through a tool start/end and asserts the
// card is created, transitions running→success, and that a failed tool yields
// warn.
func TestModelToolCardFlow(t *testing.T) {
	m := NewModel(Options{})
	next, _ := m.Update(toolStartMsg{id: "t1", name: "read_file", input: map[string]any{"path": "a.go"}})
	mm := next.(Model)
	card, ok := mm.toolCards["t1"]
	if !ok {
		t.Fatalf("toolStartMsg should create a card")
	}
	if card.state != cardRunning {
		t.Errorf("new card state = %v, want cardRunning", card.state)
	}

	next, _ = mm.Update(toolEndMsg{id: "t1", ok: true, result: "done\n  detail"})
	mm = next.(Model)
	if mm.toolCards["t1"].state != cardSuccess {
		t.Errorf("state after ok end = %v, want cardSuccess", mm.toolCards["t1"].state)
	}
	if len(mm.toolCards["t1"].response) != 2 {
		t.Errorf("response nodes = %d, want 2", len(mm.toolCards["t1"].response))
	}

	// A failed tool flips the same card to warn.
	next, _ = m.Update(toolStartMsg{id: "t2", name: "bash"})
	mm = next.(Model)
	next, _ = mm.Update(toolEndMsg{id: "t2", ok: false, result: "boom"})
	mm = next.(Model)
	if mm.toolCards["t2"].state != cardWarn {
		t.Errorf("state after failed end = %v, want cardWarn", mm.toolCards["t2"].state)
	}
}

// TestToolCardDiffSection verifies a card carrying a diff renders the diff under
// the same compact ⎿ gutter, with continuation lines hanging underneath and
// per-line theme colors: red removals, green additions, cyan @@ markers, dim
// headers and context (#560).
func TestToolCardDiffSection(t *testing.T) {
	theme := DefaultTheme()
	diff := "--- a/f.txt\n+++ b/f.txt\n@@ -1,3 +1,3 @@\n alpha\n-beta\n+BETA\n gamma\n"
	card := toolCard{
		name:     "edit",
		input:    map[string]any{"path": "f.txt"},
		response: parseToolResult("Edited f.txt (1 replacement(s))"),
		diff:     diff,
		state:    cardSuccess,
		expanded: true,
	}
	raw := card.render(theme, 60)
	out := stripANSI(raw)

	for _, want := range []string{
		"⏺ edit(f.txt)",
		"  ⎿ Edited f.txt (1 replacement(s))",
		"  ⎿ --- a/f.txt",
		"    +++ b/f.txt",
		"    @@ -1,3 +1,3 @@",
		"     alpha",
		"    -beta",
		"    +BETA",
		"     gamma",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"╭", "╮", "╰", "╯", "│", "─", "± Diff", "↳ Response"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("compact render should not contain %q\n%s", unwanted, out)
		}
	}
	// The diff lines are styled, not plain body text.
	for _, styled := range []string{
		theme.DiffCtx.Render("--- a/f.txt"),
		theme.DiffCtx.Render("    +++ b/f.txt"),
		theme.DiffHunk.Render("    @@ -1,3 +1,3 @@"),
		theme.DiffCtx.Render("     alpha"),
		theme.DiffDel.Render("    -beta"),
		theme.DiffAdd.Render("    +BETA"),
	} {
		if !strings.Contains(raw, styled) {
			t.Errorf("render missing styled diff line %q\n%s", styled, raw)
		}
	}
}

// TestToolCardDiffCollapseExpand verifies the response and diff stay hidden
// behind the Ctrl+O hint when collapsed, then render up to maxToolOutputLines
// rows with an ellipsis once expanded.
func TestToolCardDiffCollapseExpand(t *testing.T) {
	theme := DefaultTheme()
	newCard := func(additions int) toolCard {
		var b strings.Builder
		b.WriteString("--- a/f.txt\n+++ b/f.txt\n")
		for i := 0; i < additions; i++ {
			b.WriteString("+line\n")
		}
		return toolCard{
			name:     "edit",
			response: parseToolResult("Edited f.txt (1 replacement(s))"),
			diff:     b.String(),
			state:    cardSuccess,
		}
	}

	card := newCard(13)
	collapsed := stripANSI(card.render(theme, 60))
	lines := strings.Split(collapsed, "\n")
	if len(lines) != 1 {
		t.Fatalf("collapsed card has %d lines, want the header alone\n%s", len(lines), collapsed)
	}
	if strings.Contains(collapsed, "ctrl+o") {
		t.Errorf("collapsed card should not carry a Ctrl+O hint row\n%s", collapsed)
	}
	if strings.Contains(collapsed, "Edited f.txt") || strings.Contains(collapsed, "+line") {
		t.Errorf("collapsed card should hide response and diff\n%s", collapsed)
	}

	card.expanded = true
	expanded := stripANSI(card.render(theme, 60))
	if !strings.Contains(expanded, "  ⎿ Edited f.txt (1 replacement(s))") {
		t.Errorf("expanded card should render the response under the ⎿ gutter\n%s", expanded)
	}
	if !strings.Contains(expanded, "  ⎿ --- a/f.txt") {
		t.Errorf("expanded card should render the diff under the ⎿ gutter\n%s", expanded)
	}
	// A diff that fits the diff budget renders in full: the ten-line response
	// cap must not cut a normal edit's change in half.
	if got := strings.Count(expanded, "+line"); got != 13 {
		t.Errorf("expanded card shows %d additions, want all 13\n%s", got, expanded)
	}
	if strings.HasSuffix(expanded, "…") {
		t.Errorf("a diff inside the budget should not be elided\n%s", expanded)
	}
	if strings.Contains(expanded, "ctrl+o") {
		t.Errorf("expanded card should not show the Ctrl+O hint\n%s", expanded)
	}

	// Past the diff budget the diff is cut with an ellipsis row: the two file
	// headers plus maxToolDiffLines-3 additions are the visible rows.
	long := newCard(maxToolDiffLines + 10)
	long.expanded = true
	expandedLong := stripANSI(long.render(theme, 60))
	if got, want := strings.Count(expandedLong, "+line"), maxToolDiffLines-3; got != want {
		t.Errorf("expanded card shows %d additions, want %d\n%s", got, want, expandedLong)
	}
	if !strings.HasSuffix(expandedLong, "    …") {
		t.Errorf("expanded card should end with an ellipsis when truncated\n%s", expandedLong)
	}
}

// TestStripDiffTail verifies the response text keeps only its summary once the
// diff moves to its own section: the cut happens at the diff header, and a
// text without a diff passes through untouched.
func TestStripDiffTail(t *testing.T) {
	diff := "--- a/f.txt\n+++ b/f.txt\n@@ -1,2 +1,2 @@\n alpha\n-beta\n+BETA\n"
	text := "Edited f.txt (1 replacement(s))\n" + diff
	if got := stripDiffTail(text); got != "Edited f.txt (1 replacement(s))\n" {
		t.Errorf("stripDiffTail = %q, want the summary line only", got)
	}
	// A result clipped mid-diff still splits at the header.
	if got := stripDiffTail(text[:len(text)-5]); got != "Edited f.txt (1 replacement(s))\n" {
		t.Errorf("stripDiffTail on clipped text = %q, want the summary line only", got)
	}
	// Text without a diff header is left alone.
	plain := "done\nsome output\n"
	if got := stripDiffTail(plain); got != plain {
		t.Errorf("stripDiffTail on plain text = %q, want unchanged", got)
	}
}

// TestModelToolEndDiff drives a tool start/end pair whose end event carries
// edit-style Details, and verifies the model stores the diff on the card and
// keeps only the summary in the response (no duplicated diff).
func TestModelToolEndDiff(t *testing.T) {
	m := NewModel(Options{})
	next, _ := m.Update(toolStartMsg{id: "e1", name: "edit", input: map[string]any{"path": "f.txt"}})
	mm := next.(Model)

	diff := "--- a/f.txt\n+++ b/f.txt\n@@ -1,2 +1,2 @@\n alpha\n-beta\n+BETA\n"
	details := map[string]any{"path": "f.txt", "replacements": 1, "diff": diff}
	next, _ = mm.Update(toolEndMsg{
		id:      "e1",
		ok:      true,
		result:  "Edited f.txt (1 replacement(s))\n" + diff,
		details: details,
	})
	mm = next.(Model)

	card, ok := mm.toolCards["e1"]
	if !ok {
		t.Fatalf("toolEndMsg should keep the card")
	}
	if card.diff != diff {
		t.Errorf("card.diff = %q, want the diff from Details", card.diff)
	}
	if len(card.response) != 1 || card.response[0].text != "Edited f.txt (1 replacement(s))" {
		t.Errorf("card.response = %+v, want only the summary line", card.response)
	}

	// Without Details the card renders as before: full text, no diff section.
	next, _ = m.Update(toolStartMsg{id: "e2", name: "edit"})
	mm = next.(Model)
	next, _ = mm.Update(toolEndMsg{id: "e2", ok: true, result: "Edited g.txt (1 replacement(s))\n" + diff})
	mm = next.(Model)
	card2 := mm.toolCards["e2"]
	if card2.diff != "" {
		t.Errorf("card without Details should carry no diff, got %q", card2.diff)
	}
	if len(card2.response) == 1 && card2.response[0].text == "Edited g.txt (1 replacement(s))" {
		// The response keeps the embedded diff text when there is no Details to
		// split on, so more than the summary should be present.
		t.Errorf("response should keep the embedded diff when Details is absent: %+v", card2.response)
	}
}

// TestModelCtrlOTogglesExpanded verifies Ctrl+O flips the most-recent card's
// expanded flag so more response lines become visible.
func TestModelCtrlOTogglesExpanded(t *testing.T) {
	m := NewModel(Options{})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 24})
	mm := next.(Model)

	var b strings.Builder
	for i := 0; i < 13; i++ {
		b.WriteString("row")
		b.WriteByte(byte('0' + i))
		b.WriteByte('\n')
	}
	next, _ = mm.Update(toolStartMsg{id: "t1", name: "grep"})
	mm = next.(Model)
	next, _ = mm.Update(toolEndMsg{id: "t1", ok: true, result: b.String()})
	mm = next.(Model)

	if mm.lastToolCard.expanded {
		t.Fatalf("card should start collapsed")
	}
	next, _ = mm.Update(ctrlKey('o'))
	mm = next.(Model)
	if !mm.lastToolCard.expanded {
		t.Errorf("Ctrl+O should expand the most-recent card")
	}
	// Toggling again collapses it.
	next, _ = mm.Update(ctrlKey('o'))
	mm = next.(Model)
	if mm.lastToolCard.expanded {
		t.Errorf("second Ctrl+O should collapse the card")
	}
}

// TestToolCardBashHeaderCapsAtThreeLines verifies a multi-line bash command
// (e.g. a heredoc python script) is shown as at most three header rows: two
// content rows and an ellipsis, never the entire script.
func TestToolCardBashHeaderCapsAtThreeLines(t *testing.T) {
	theme := DefaultTheme()
	command := "python3 - <<'PY'\nimport json\nprint(json.dumps({'a': 1}))\nfor i in range(3):\n    print(i)\nPY"
	card := toolCard{
		name:  "bash",
		input: map[string]any{"command": command},
		state: cardSuccess,
	}
	out := stripANSI(card.render(theme, 80))
	lines := strings.Split(out, "\n")
	if len(lines) != maxToolHeaderLines {
		t.Fatalf("render produced %d lines, want %d:\n%s", len(lines), maxToolHeaderLines, out)
	}
	want := []string{
		"⏺ bash(python3 - <<'PY'",
		"  import json",
		"  …",
	}
	for i, w := range want {
		if lines[i] != w {
			t.Errorf("line %d = %q, want %q", i, lines[i], w)
		}
		if got := ui.Width(lines[i]); got > 80 {
			t.Errorf("line %d width = %d, want <= 80", i, got)
		}
	}
	for _, unwanted := range []string{"print(", "for i in", "\nPY)"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("capped header should not contain %q:\n%s", unwanted, out)
		}
	}
}

// TestToolCardThreeLineHeaderNotTruncated verifies exactly three header rows
// are shown in full without an ellipsis.
func TestToolCardThreeLineHeaderNotTruncated(t *testing.T) {
	theme := DefaultTheme()
	card := toolCard{
		name:  "bash",
		input: map[string]any{"command": "echo one\necho two\necho three"},
		state: cardSuccess,
	}
	out := stripANSI(card.render(theme, 80))
	want := "⏺ bash(echo one\n  echo two\n  echo three)"
	if out != want {
		t.Fatalf("render = %q, want %q", out, want)
	}
}

// TestToolCardEmptyOutputRendersHeaderOnly verifies a tool card whose result
// is empty renders its header alone — no "(no output)" placeholder row — in
// both collapsed and expanded states.
func TestToolCardEmptyOutputRendersHeaderOnly(t *testing.T) {
	theme := DefaultTheme()
	const want = "⏺ bash(true)"
	card := toolCard{name: "bash", input: map[string]any{"command": "true"}, state: cardRunning}
	if out := stripANSI(card.render(theme, 80)); out != want {
		t.Fatalf("running empty card = %q, want %q", out, want)
	}

	card.state = cardSuccess
	if out := stripANSI(card.render(theme, 80)); out != want {
		t.Fatalf("collapsed empty card = %q, want %q", out, want)
	}
	card.expanded = true
	if out := stripANSI(card.render(theme, 80)); out != want {
		t.Fatalf("expanded empty card = %q, want %q", out, want)
	}
}
