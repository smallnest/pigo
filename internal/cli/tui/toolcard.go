package tui

import (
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
// gutter. Collapsed cards hide their output behind a one-line hint; Ctrl+O
// expands or collapses them together (see model.go). All width math goes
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
// level (each level is rendered as two leading spaces).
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
// with a trailing ellipsis when truncated.
type toolCard struct {
	id       string
	name     string
	input    map[string]any
	response []respNode
	diff     string
	state    cardState
	expanded bool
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
)

// statusIcon returns the compact transcript marker for the card's state. The
// state is conveyed by the marker's color, rendered by styledIcon.
func (c toolCard) statusIcon() string {
	return toolMarker
}

// styledIcon renders the status marker with the state's theme color: gray while
// running, green on success, yellow/red on warn.
func (c toolCard) styledIcon(theme Theme) string {
	icon := c.statusIcon()
	switch c.state {
	case cardSuccess:
		return theme.Success.Render(icon)
	case cardWarn:
		return theme.Warn.Render(icon)
	default:
		return theme.System.Render(icon)
	}
}

// render draws the card at the given content width as compact transcript rows:
// a status-colored marker with the tool name and primary argument, then, when
// the card is expanded, the response tree under a ⎿ result gutter and - when
// the tool reported a diff (edit) - a colored diff block under the same gutter.
// Expanded output is capped at maxToolOutputLines physical rows with an
// ellipsis. A collapsed card shows no output: when there is any it appends a
// single hint row pointing at the Ctrl+O toggle. Completed cards with no output
// show a dim "(no output)" row in both collapsed and expanded states so every
// finished card has a result line. The header is always rendered.
func (c toolCard) render(theme Theme, width int) string {
	lines := c.renderHeader(theme, width)
	if !c.expanded {
		if c.hasOutput() {
			lines = append(lines, collapsedToolHint(theme, width))
		} else if c.state != cardRunning {
			lines = append(lines, emptyOutputHint(theme, width))
		}
		return strings.Join(lines, "\n")
	}

	var output []string
	if len(c.response) > 0 {
		rows := make([]compactOutputRow, 0, len(c.response))
		for _, n := range c.response {
			rows = append(rows, compactOutputRow{text: n.text, depth: n.depth, style: theme.ToolBody})
		}
		output = append(output, renderCompactOutput(theme, width, rows)...)
	}

	if c.diff != "" {
		dl := strings.Split(strings.TrimRight(c.diff, "\n"), "\n")
		rows := make([]compactOutputRow, 0, len(dl))
		for _, ln := range dl {
			rows = append(rows, compactOutputRow{text: ln, style: diffLineStyle(theme, ln)})
		}
		output = append(output, renderCompactOutput(theme, width, rows)...)
	}

	if len(output) > maxToolOutputLines {
		ellipsis := toolResultHang + theme.System.Render("...")
		if width > 0 && ui.Width(toolResultHang)+3 > width {
			ellipsis = theme.System.Render(TruncateToWidth("...", width))
		}
		output = append(output[:maxToolOutputLines-1], ellipsis)
	}
	if len(output) == 0 && c.state != cardRunning {
		output = append(output, emptyOutputHint(theme, width))
	}
	lines = append(lines, output...)

	return strings.Join(lines, "\n")
}

// hasOutput reports whether the card has any response or diff lines that
// expanding it would reveal.
func (c toolCard) hasOutput() bool {
	return len(c.response) > 0 || c.diff != ""
}

// collapsedToolHint renders the single dim row a collapsed card shows in place
// of its hidden response/diff output. It uses the same ⎿ result gutter as the
// expanded output so the hint reads as part of the card.
// emptyOutputHint renders the dim row shown under a completed tool card whose
// result had no output, in both collapsed and expanded states.
func emptyOutputHint(theme Theme, width int) string {
	const text = "(no output)"
	if width > 0 && width < ui.Width(toolResultPrefix)+ui.Width(text) {
		return theme.System.Render(TruncateToWidth(text, width))
	}
	return "  " + theme.ToolBody.Render("⎿") + " " + theme.System.Render(text)
}

func collapsedToolHint(theme Theme, width int) string {
	const hint = "(ctrl+o to expand)"
	prefix := "  " + theme.ToolBody.Render("⎿") + " "
	if width <= 0 {
		return prefix + theme.System.Render("... "+hint)
	}
	avail := width - ui.Width(toolResultPrefix)
	if avail < 3 {
		return theme.System.Render(TruncateToWidth("...", width))
	}
	if avail == 3 {
		return prefix + theme.System.Render("...")
	}
	rest := TruncateToWidth(hint, avail-4)
	if rest == "" {
		return prefix + theme.System.Render("...")
	}
	return prefix + theme.System.Render("... "+rest)
}

// renderHeader lays out the invocation header (status marker + tool name and
// primary argument). Multi-line arguments are capped at maxToolHeaderLines
// physical rows, with a trailing ellipsis row when truncated, so a heredoc
// script does not flood the transcript. Every row is width-truncated to the
// content column and continuation rows align under the first row's text.
func (c toolCard) renderHeader(theme Theme, width int) []string {
	icon := c.styledIcon(theme)
	raw := c.name
	if arg := c.primaryArg(); arg != "" {
		raw = c.name + "(" + arg + ")"
	}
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
		marker := "..."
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

// renderCompactOutput renders one tool output block under a ⎿ gutter: the
// first line begins with toolResultPrefix, and every continuation line (from
// wrapping or additional output rows) hangs under the text using
// toolResultHang. Response-tree depth adds two spaces per level while preserving
// the same hanging alignment.
func renderCompactOutput(theme Theme, width int, rows []compactOutputRow) []string {
	if len(rows) == 0 {
		return nil
	}
	prefix := "  " + theme.ToolBody.Render("⎿") + " "
	out := make([]string, 0, len(rows))
	first := true
	for _, row := range rows {
		depthIndent := strings.Repeat("  ", row.depth)
		bodyWidth := 0
		if width > 0 {
			bodyWidth = width - ui.Width(toolResultPrefix) - ui.Width(depthIndent)
			if bodyWidth < 1 {
				bodyWidth = 1
			}
		}
		for _, part := range strings.Split(WrapToWidth(row.text, bodyWidth), "\n") {
			if first {
				out = append(out, prefix+depthIndent+row.style.Render(part))
				first = false
				continue
			}
			out = append(out, row.style.Render(toolResultHang+depthIndent+part))
		}
	}
	return out
}

// primaryArg returns the most salient call argument to inline in the card header
// so the user can see what the tool is operating on at a glance (FR-6), e.g.
// Bash(cd /x && git add -A). It picks the command for bash and the file path for
// the file tools, otherwise the first argument in sorted-key order. Returns ""
// when the call carried no arguments.
func (c toolCard) primaryArg() string {
	if len(c.input) == 0 {
		return ""
	}
	var keyPrefs []string
	switch strings.ToLower(c.name) {
	case "bash":
		keyPrefs = []string{"command"}
	case "read", "write", "edit", "multiedit":
		// The file tools emit "path"; accept "file_path" as a fallback for
		// callers that use the Claude-style key.
		keyPrefs = []string{"path", "file_path"}
	}
	for _, key := range keyPrefs {
		if v, ok := c.input[key]; ok {
			return fmt.Sprintf("%v", v)
		}
	}
	keys := sortedKeys(c.input)
	return fmt.Sprintf("%v", c.input[keys[0]])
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

// diffLineStyle picks the theme style for one unified-diff line, mirroring
// ui.RenderDiffLine's compact-REPL coloring: dim file headers and context,
// cyan @@ hunk markers, red removals, green additions.
func diffLineStyle(theme Theme, line string) lipgloss.Style {
	switch {
	case strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ "):
		return theme.DiffCtx
	case strings.HasPrefix(line, "@@"):
		return theme.DiffHunk
	case strings.HasPrefix(line, "-"):
		return theme.DiffDel
	case strings.HasPrefix(line, "+"):
		return theme.DiffAdd
	default:
		return theme.DiffCtx
	}
}

// stripDiffTail removes the trailing unified diff from a tool result text so
// the card's response block keeps only the summary line; the diff itself
// renders in its own colored result block. It cuts at the diff's "--- a/" header
// rather than matching the exact suffix, so a result clipped mid-diff still
// splits cleanly. The cut is only applied when the tool reported a diff
// (card.diff != ""), so e.g. bash output of git diff is never mangled.
func stripDiffTail(text string) string {
	if i := strings.Index(text, "\n--- a/"); i >= 0 {
		return text[:i+1]
	}
	return text
}

// parseToolResult splits a tool's textual result into response tree nodes,
// inferring depth from leading whitespace (every two leading spaces is one
// level). Blank lines are dropped, CRLF is normalized, and terminal carriage
// returns keep only the final visible segment so HTML/curl output does not
// render as a mostly-empty card or leak raw control characters.
func parseToolResult(result string) []respNode {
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
		nodes = append(nodes, respNode{text: ln[leading:], depth: leading / 2})
	}
	return nodes
}
