package tui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/smallnest/pigo/internal/cli/ui"
)

// This file implements the compact tool-call transcript component (US-006, SPEC
// 3.2, FR-6/7/8). A toolCard renders a single tool invocation as compact
// transcript rows: a status-colored marker with the tool name and primary
// argument, followed - when expanded - by the tool's response and, for tools
// that report a diff (edit, #560), a colored diff block under the same ⎿ result
// gutter. Collapsed cards hide their output, except that a failed card always
// shows the first row of its error so a failure is never invisible; Ctrl+O
// expands or collapses every card together (see model.go). All width math goes
// through ui.Width / WrapToWidth / TruncateToWidth so CJK and emoji (two
// columns) never split.

// cardState is the lifecycle of a tool card: running while the tool executes,
// then success or warn once it finishes (warn covers a reported tool error).
type cardState int

const (
	cardRunning cardState = iota
	cardSuccess
	cardWarn
)

// respNode is one line of a tool's response, with depth giving the tree indent
// level (each level is rendered as two leading spaces). Depth is only inferred
// for tools whose result is a printed tree (see isTreeTool); for every other
// tool the line's own indentation is content and depth stays 0.
type respNode struct {
	text  string
	depth int
}

// toolCard is a single tool invocation rendered as compact transcript rows.
// input holds the decoded call arguments (nil when the args were not a JSON
// object); response is the parsed result tree, populated on completion; diff
// holds a unified diff the tool reported in its result metadata (edit today),
// rendered as its own colored result block instead of plain response text.
// expanded reveals the response and diff: collapsed cards hide them behind a
// one-line hint, expanded cards render up to maxToolOutputLines physical rows
// (or maxToolDiffLines for the diff) with a trailing ellipsis when truncated.
type toolCard struct {
	id       string
	name     string
	input    map[string]any
	response []respNode
	diff     string
	state    cardState
	expanded bool
	// batch, batchSize and index place the call inside the batch one assistant
	// message dispatched (see agentcore.ToolExecutionStartEvent). batch is 0
	// when the call carries no batch information, which keeps a hand-built card
	// out of any merge. batchSize is how many calls the batch holds, so a batch
	// can be recognised as complete - and only then is a card's final form, and
	// therefore its scrollback line, settled.
	batch     int
	batchSize int
	index     int
}

// compactOutputRow is one logical line in a compact tool output block. depth
// adds two leading spaces per response-tree level, and style colors the line.
type compactOutputRow struct {
	text  string
	depth int
	style lipgloss.Style
}

// maxToolOutputLines is the maximum number of physical output rows an expanded
// card shows, including the ellipsis row when truncated.
const maxToolOutputLines = 10

// maxToolDiffLines is the row budget of the colored diff block on a card that
// reported a diff. The diff is why the card exists, so it gets its own, roomier
// budget instead of competing with the plain response rows for the ten-line cap.
const maxToolDiffLines = 20

// maxToolResponseWithDiffLines caps the plain response rows shown above a diff
// block: for the edit tool that is just its summary line, so the change itself
// keeps the rows.
const maxToolResponseWithDiffLines = 1

// maxToolHeaderLines caps the invocation header (name + primary argument) at
// three physical rows, including the ellipsis row when a multi-line argument
// such as a heredoc python script is truncated.
const maxToolHeaderLines = 3

const (
	// toolMarker begins every tool invocation row.
	toolMarker = "⏺"
	// toolResultPrefix begins the first row of a compact tool output block.
	// The two leading columns nest the output under the tool header.
	toolResultPrefix = "  ⎿ "
	// toolResultHang is the continuation indent matching toolResultPrefix's
	// display width, so wrapped and multi-line output lines align under the text.
	toolResultHang = "    "
	// toolEllipsis is the single-rune marker that ends a truncated block. It is
	// the same rune TruncateToWidth uses, so every elision in a card looks alike.
	toolEllipsis = "…"
)

// toolResultPrefixWidth and toolResultHangWidth are the display widths of the
// gutter constants above. They are measured once instead of per output row,
// because a card is re-rendered on every transcript reflow.
var (
	toolResultPrefixWidth = ui.Width(toolResultPrefix)
	toolResultHangWidth   = ui.Width(toolResultHang)
)

// statusIcon returns the compact transcript marker for the card's state. The
// state is conveyed by the marker's color, rendered by styledIcon.
func (c toolCard) statusIcon() string {
	return toolMarker
}

// styledIcon renders the card's status marker with the state's theme color.
func (c toolCard) styledIcon(theme Theme) string {
	return styledStateIcon(c.state, theme)
}

// styledStateIcon colors the status marker for one card state: gray while
// running, green on success, yellow/red on warn. It is the single place the
// marker colors are decided, so a merged row (renderMergedRun) colors the same
// marker the same way.
func styledStateIcon(state cardState, theme Theme) string {
	icon := toolMarker
	switch state {
	case cardSuccess:
		return theme.Success.Render(icon)
	case cardWarn:
		return theme.Warn.Render(icon)
	default:
		return theme.System.Render(icon)
	}
}

// alwaysExpanded reports whether the card ignores the collapse preference: the
// todo checklist is the live plan the user watches while the agent works, and
// the compact REPL always prints it in full, so a TUI card keeps its rows
// visible instead of hiding them behind Ctrl+O.
func (c toolCard) alwaysExpanded() bool {
	return c.state != cardWarn && strings.EqualFold(c.name, "todo")
}

// render draws the card at the given content width as compact transcript rows:
// a status-colored marker with the tool name and primary argument, then, when
// the card is expanded, the response tree under a ⎿ result gutter and - when
// the tool reported a diff (edit) - a colored diff block under the same gutter.
// Expanded output is capped at maxToolOutputLines physical rows (maxToolDiffLines
// for a diff) with an ellipsis. A collapsed card shows no output at all, except
// that a failed card keeps one row of its error visible - the marker alone is
// too little to act on. A card whose result is empty renders its header alone -
// no placeholder row - in both collapsed and expanded states. The header is
// always rendered.
func (c toolCard) render(theme Theme, width int) string {
	lines := c.renderHeader(theme, width)
	if !c.expanded && !c.alwaysExpanded() {
		if row := c.collapsedErrorRow(theme, width); row != "" {
			lines = append(lines, row)
		}
		return strings.Join(lines, "\n")
	}

	// Row budgets. A card carrying a diff spends its rows on the colored diff
	// and keeps the response to its summary row; a plain card caps the response.
	// One row of each budget is held back for the ellipsis that marks a cut.
	respBudget, diffBudget := maxToolOutputLines-1, 0
	if c.diff != "" {
		respBudget, diffBudget = maxToolResponseWithDiffLines, maxToolDiffLines-1
	}

	var output []string
	truncated := false
	if len(c.response) > 0 {
		nodes, more := responseRows(c.response, respBudget)
		rows := make([]compactOutputRow, 0, len(nodes))
		for _, n := range nodes {
			rows = append(rows, compactOutputRow{text: n.text, depth: n.depth, style: theme.ToolBody})
		}
		part, cut := renderCompactOutput(theme, width, rows, respBudget)
		output = append(output, part...)
		truncated = truncated || more || cut
	}
	if c.diff != "" {
		diffLines, more := firstLines(c.diff, diffBudget)
		rows := make([]compactOutputRow, 0, len(diffLines))
		for _, ln := range diffLines {
			rows = append(rows, compactOutputRow{text: ln, style: diffLineStyle(theme, ln)})
		}
		part, cut := renderCompactOutput(theme, width, rows, diffBudget)
		output = append(output, part...)
		truncated = truncated || more || cut
	}
	if truncated {
		output = append(output, c.ellipsisRow(theme, width))
	}
	lines = append(lines, output...)

	return strings.Join(lines, "\n")
}

// collapsedErrorRow renders the single ⎿ row a failed card shows while
// collapsed: the first line of the tool's error text, styled as an error. It
// returns "" when the card is not a failure or carries no text, so a collapsed
// success card (and an empty failure) still renders its header alone.
func (c toolCard) collapsedErrorRow(theme Theme, width int) string {
	if c.state != cardWarn || c.expanded {
		return ""
	}
	text := ""
	for _, n := range c.response {
		if strings.TrimSpace(n.text) != "" {
			text = n.text
			break
		}
	}
	if text == "" {
		return ""
	}
	lines, _ := renderCompactOutput(theme, width, []compactOutputRow{{text: text, style: theme.Error}}, 1)
	if len(lines) == 0 {
		return ""
	}
	return lines[0]
}

// ellipsisRow is the trailing row that marks output cut by a row budget. It
// hangs under the result gutter and is dropped to the bare marker when the
// content area is too narrow to hold it.
func (c toolCard) ellipsisRow(theme Theme, width int) string {
	marker := toolEllipsis
	if width > 0 && toolResultHangWidth+ui.Width(marker) > width {
		return theme.System.Render(TruncateToWidth(marker, width))
	}
	return toolResultHang + theme.System.Render(marker)
}

// hasOutput reports whether the card has any response or diff lines that
// expanding it would reveal. A card that is always expanded has no hidden rows
// to toggle, so Ctrl+O skips it.
func (c toolCard) hasOutput() bool {
	if c.alwaysExpanded() {
		return false
	}
	return len(c.response) > 0 || c.diff != ""
}

// renderHeader lays out the invocation header (status marker + tool name and
// primary argument). Multi-line arguments are capped at maxToolHeaderLines
// physical rows, with a trailing ellipsis row when truncated, so a heredoc
// script does not flood the transcript. Every row is width-truncated to the
// content column and continuation rows align under the first row's text.
func (c toolCard) renderHeader(theme Theme, width int) []string {
	raw := c.name
	if arg := c.primaryArg(); arg != "" {
		raw = c.name + "(" + arg + ")"
	}
	return renderToolHeader(c.state, raw, theme, width)
}

// renderToolHeader lays out one invocation header: the status marker colored by
// state, then the already-formatted header text, wrapped so continuation rows
// align under the first row. It is shared by a single card's header
// (renderHeader) and by the merged row of a same-tool run (renderMergedRun), so
// both truncate, align and color identically.
func renderToolHeader(state cardState, raw string, theme Theme, width int) []string {
	icon := styledStateIcon(state, theme)
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "")
	raw = strings.ReplaceAll(raw, "\t", "    ")
	raw = strings.TrimRight(raw, "\n")

	budget := 0
	if width > 0 {
		budget = width - ui.Width(icon+" ")
		if budget < 1 {
			budget = 1
		}
	}
	rawLines := strings.Split(raw, "\n")
	truncated := false
	if len(rawLines) > maxToolHeaderLines {
		rawLines = rawLines[:maxToolHeaderLines-1]
		truncated = true
	}
	renderLines := make([]string, 0, len(rawLines)+1)
	for _, line := range rawLines {
		if budget > 0 {
			line = TruncateToWidth(line, budget)
		}
		renderLines = append(renderLines, line)
	}
	if truncated {
		marker := toolEllipsis
		if budget > 0 {
			marker = TruncateToWidth(marker, budget)
		}
		renderLines = append(renderLines, marker)
	}

	indent := strings.Repeat(" ", ui.Width(icon+" "))
	out := make([]string, 0, len(renderLines))
	for i, line := range renderLines {
		if i == 0 {
			out = append(out, icon+" "+theme.ToolHeader.Render(line))
		} else {
			out = append(out, indent+theme.ToolHeader.Render(line))
		}
	}
	return out
}

// mergedRunArgPreview is how many call arguments a merged run shows in its one
// header row before it elides the rest with an ellipsis. Three keeps the row
// wide enough to be recognisable while the count carries the rest.
const mergedRunArgPreview = 3

// runState is the aggregate status of a run of calls: a single failure colors
// the row as a warning, otherwise a still-running call keeps it gray, and only
// an all-success run turns green. A merged row only ever shows a run without a
// failure (renderMergedRun is not used otherwise), but taking the worst state
// keeps the marker honest if that ever changes.
func runState(cards []*toolCard) cardState {
	state := cardSuccess
	for _, c := range cards {
		if c == nil {
			continue
		}
		if c.state == cardWarn {
			return cardWarn
		}
		if c.state == cardRunning {
			state = cardRunning
		}
	}
	return state
}

// mergedRunHeader builds the text of a merged run's single row: the tool name,
// the number of calls, and a preview of the first few arguments so the row
// still says what the batch was aimed at, e.g. "bash × 14(ls, cat go.mod…)".
// The count is what replaces the elided calls; the preview is only a hint.
func mergedRunHeader(cards []*toolCard) string {
	name := ""
	for _, c := range cards {
		if c != nil {
			name = c.name
			break
		}
	}
	head := fmt.Sprintf("%s × %d", name, len(cards))
	preview := make([]string, 0, mergedRunArgPreview)
	elided := false
	for _, c := range cards {
		if c == nil {
			continue
		}
		arg := c.primaryArg()
		if arg == "" {
			continue
		}
		if len(preview) >= mergedRunArgPreview {
			elided = true
			break
		}
		preview = append(preview, arg)
	}
	if len(preview) == 0 {
		return head
	}
	args := strings.Join(preview, ", ")
	if elided {
		args += ", " + toolEllipsis
	}
	return head + "(" + args + ")"
}

// renderMergedRun draws a run of same-tool calls as a single transcript row:
// one status marker (see runState), the tool name with its call count, and the
// argument preview (see mergedRunHeader). It is what keeps a fourteen-call
// parallel batch - or any run of look-alike calls from one assistant message -
// from spending a row per call on what is one step of the turn. Nothing is
// hidden by the merge: no call in a merged run failed, and an expanded run is
// rendered card by card instead (see renderRun in transcript.go).
func renderMergedRun(cards []*toolCard, theme Theme, width int) string {
	return strings.Join(renderToolHeader(runState(cards), mergedRunHeader(cards), theme, width), "\n")
}

// renderCompactOutput renders one tool output block under a ⎿ gutter: the
// first line begins with toolResultPrefix, and every continuation line (from
// wrapping or additional output rows) hangs under the text using
// toolResultHang. Response-tree depth adds two spaces per level while preserving
// the same hanging alignment. maxRows caps the physical rows emitted (0 means
// uncapped); the boolean reports whether content was left over, so the caller
// can append an ellipsis without rendering the rows it is going to drop.
func renderCompactOutput(theme Theme, width int, rows []compactOutputRow, maxRows int) ([]string, bool) {
	if len(rows) == 0 {
		return nil, false
	}
	prefix := "  " + theme.ToolBody.Render("⎿") + " "
	out := make([]string, 0, len(rows))
	first := true
	for _, row := range rows {
		depthIndent := strings.Repeat("  ", row.depth)
		bodyWidth := 0
		if width > 0 {
			bodyWidth = width - toolResultPrefixWidth - ui.Width(depthIndent)
			if bodyWidth < 1 {
				bodyWidth = 1
			}
		}
		for _, part := range strings.Split(WrapToWidth(row.text, bodyWidth), "\n") {
			if maxRows > 0 && len(out) >= maxRows {
				return out, true
			}
			if first {
				out = append(out, prefix+depthIndent+row.style.Render(part))
				first = false
				continue
			}
			out = append(out, row.style.Render(toolResultHang+depthIndent+part))
		}
	}
	return out, false
}

// responseRows returns at most limit response nodes and reports whether any
// were left over, so an over-long result is never laid out past the cap.
func responseRows(nodes []respNode, limit int) ([]respNode, bool) {
	if limit <= 0 || len(nodes) <= limit {
		return nodes, false
	}
	return nodes[:limit], true
}

// firstLines splits s into at most limit lines and reports whether more remain.
// Splitting lazily keeps a huge diff (a replace_all over a large file) from
// being split, classified, and wrapped in full only to be capped at the end.
func firstLines(s string, limit int) ([]string, bool) {
	s = strings.TrimRight(s, "\n")
	if limit <= 0 {
		return strings.Split(s, "\n"), false
	}
	lines := make([]string, 0, limit)
	rest := s
	for len(lines) < limit {
		i := strings.IndexByte(rest, '\n')
		if i < 0 {
			return append(lines, rest), false
		}
		lines = append(lines, rest[:i])
		rest = rest[i+1:]
	}
	return lines, rest != ""
}

// primaryArgKeys maps a tool name to the argument keys that best summarize the
// call in the card header (FR-6), most salient first: the command for bash, the
// file path for the file tools, the query for the search tools. Tools absent
// from the table fall back to their first scalar argument (see primaryArg).
var primaryArgKeys = map[string][]string{
	"bash":            {"command"},
	"bash_output":     {"bash_id"},
	"kill_bash":       {"bash_id"},
	"read":            {"path", "file_path"},
	"write":           {"path", "file_path"},
	"edit":            {"path", "file_path"},
	"multiedit":       {"path", "file_path"},
	"grep":            {"pattern", "path"},
	"find":            {"path", "glob"},
	"ls":              {"path"},
	"webfetch":        {"url"},
	"websearch":       {"query"},
	"web_search":      {"query"},
	"memory_search":   {"query"},
	"task":            {"description", "prompt"},
	"schedule_create": {"prompt"},
	"schedule_delete": {"id"},
}

// primaryArg returns the most salient call argument to inline in the card header
// so the user can see what the tool is operating on at a glance (FR-6), e.g.
// Bash(cd /x && git add -A). It follows primaryArgKeys, then falls back to the
// first scalar argument in sorted-key order. Returns "" when the call carried no
// arguments, or when the payload itself is the argument (todo's checklist).
func (c toolCard) primaryArg() string {
	if len(c.input) == 0 {
		return ""
	}
	name := strings.ToLower(c.name)
	if name == "todo" {
		// The checklist is the tool's whole payload; echoing it as a JSON dump
		// in the header adds a row of noise and no information.
		return ""
	}
	for _, key := range primaryArgKeys[name] {
		if v, ok := c.input[key]; ok {
			if s := argPreview(v); s != "" {
				return s
			}
		}
	}
	keys := sortedKeys(c.input)
	for _, key := range keys {
		if s := argPreview(c.input[key]); s != "" {
			return s
		}
	}
	return ""
}

// argPreview renders one call argument for the card header: scalars through %v
// and structured values (the open-ended todo list, a nested filter object) as
// compact JSON, so the header never leaks Go's map[...] syntax. Empty values
// yield "", letting the caller try the next candidate key.
func argPreview(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return val
	case map[string]any, []any:
		b, err := json.Marshal(val)
		if err != nil {
			return ""
		}
		return string(b)
	default:
		return fmt.Sprintf("%v", val)
	}
}

// sortedKeys returns the map keys in a stable (sorted) order so the fallback
// primaryArg renders deterministically instead of in Go's random map order.
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// diffLineStyle picks the theme style for one unified-diff line, mapping the
// shared ui.ClassifyDiffLine kind onto the card's palette so the TUI and the
// compact REPL color a diff identically: dim file headers and context, cyan @@
// hunk markers, red removals, green additions.
func diffLineStyle(theme Theme, line string) lipgloss.Style {
	switch ui.ClassifyDiffLine(line) {
	case ui.DiffLineMeta:
		return theme.DiffCtx
	case ui.DiffLineHunk:
		return theme.DiffHunk
	case ui.DiffLineDel:
		return theme.DiffDel
	case ui.DiffLineAdd:
		return theme.DiffAdd
	default:
		return theme.DiffCtx
	}
}

// stripDiffTail removes the trailing unified diff from a tool result text so
// the card's response block keeps only the summary line; the diff itself
// renders in its own colored result block. It cuts at the first line that can
// start a diff - a "diff --git" preamble, a "--- " file header (any target,
// including /dev/null), or an "@@" hunk marker - rather than matching the exact
// "--- a/" suffix, so a result whose diff uses another name, carries a git
// preamble, or is clipped mid-diff still splits cleanly. The cut is only
// applied when the tool reported a diff (card.diff != ""), so e.g. bash output
// of git diff is never mangled.
func stripDiffTail(text string) string {
	for offset := 0; offset < len(text); {
		end := strings.IndexByte(text[offset:], '\n')
		lineEnd := len(text)
		if end >= 0 {
			lineEnd = offset + end + 1
		}
		line := text[offset:lineEnd]
		if strings.HasPrefix(line, "diff --git ") || strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "@@ ") {
			return text[:offset]
		}
		if end < 0 {
			break
		}
		offset = lineEnd
	}
	return text
}

// isTreeTool reports whether a tool's result is a printed tree whose structure
// is carried by leading indentation. Only for these tools is indentation turned
// into render depth; for every other tool the indentation is the tool's own
// content (code, YAML, aligned columns) and is preserved verbatim.
func isTreeTool(name string) bool {
	switch strings.ToLower(name) {
	case "task", "todo":
		return true
	default:
		return false
	}
}

// parseToolResult splits a tool's textual result into response nodes, inferring
// depth from leading whitespace (every two leading spaces is one level). It is
// the tree-shaped variant used for tools that print structure that way; other
// tools render through parseToolResultFor, which leaves their indentation alone.
func parseToolResult(result string) []respNode {
	return parseToolResultDepth(result, true)
}

// parseToolResultFor splits the result of the named tool. Tree tools get depth
// inference, everything else keeps its indentation as content at depth 0.
func parseToolResultFor(name, result string) []respNode {
	return parseToolResultDepth(result, isTreeTool(name))
}

// parseToolResultDepth implements the split: blank lines are dropped, CRLF is
// normalized, and terminal carriage returns keep only the final visible segment
// so HTML/curl output does not render as a mostly-empty card or leak raw control
// characters. With tree set, leading indentation becomes render depth.
func parseToolResultDepth(result string, tree bool) []respNode {
	result = strings.ReplaceAll(result, "\r\n", "\n")
	lines := strings.Split(result, "\n")
	nodes := make([]respNode, 0, len(lines))
	for _, ln := range lines {
		ln = strings.TrimRight(ln, "\r")
		if i := strings.LastIndexByte(ln, '\r'); i >= 0 {
			ln = ln[i+1:]
		}
		ln = strings.ReplaceAll(ln, "\t", "    ")
		if strings.TrimSpace(ln) == "" {
			continue
		}
		leading := len(ln) - len(strings.TrimLeft(ln, " "))
		depth := 0
		if tree {
			depth = leading / 2
		}
		nodes = append(nodes, respNode{text: ln[leading:], depth: depth})
	}
	return nodes
}
