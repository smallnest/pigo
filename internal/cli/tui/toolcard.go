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
// argument, followed by the tool's response and - for tools that report a diff
// (edit, #560) - a colored diff block under the same ⎿ result gutter. Cards are
// created on toolStartMsg, completed on toolEndMsg, and toggled between a
// capped and a full output view with Ctrl+O (see model.go). All width math goes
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
// expanded flips the response and diff between a capped preview and the full
// output.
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

// collapsedResponseLines is how many response lines a card shows before it is
// expanded; past this the preview is truncated and a Ctrl+O hint is appended.
const collapsedResponseLines = 5

// collapsedDiffLines is the same cap for the diff block. It is larger than
// the response cap because a hunk spends lines on file headers, the @@ marker
// and context around the actual change.
const collapsedDiffLines = 12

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
// a status-colored marker with the tool name and primary argument, then the
// response tree under a ⎿ result gutter and - when the tool reported a diff
// (edit) - a colored diff block under the same gutter. When not expanded the
// response is capped to collapsedResponseLines (the diff to
// collapsedDiffLines) with a "(Ctrl+O for more)" hint; when expanded every
// line is shown.
func (c toolCard) render(theme Theme, width int) string {
	var lines []string

	icon := c.styledIcon(theme)
	header := c.name
	if arg := c.primaryArg(); arg != "" {
		header = c.name + "(" + arg + ")"
	}
	if width > 0 {
		nameBudget := width - ui.Width(icon) - 1
		if nameBudget < 1 {
			nameBudget = 1
		}
		header = TruncateToWidth(header, nameBudget)
	}
	lines = append(lines, icon+" "+theme.ToolHeader.Render(header))

	if len(c.response) > 0 {
		resp := c.response
		truncated := false
		if !c.expanded && len(resp) > collapsedResponseLines {
			resp = resp[:collapsedResponseLines]
			truncated = true
		}
		rows := make([]compactOutputRow, 0, len(resp))
		for _, n := range resp {
			rows = append(rows, compactOutputRow{text: n.text, depth: n.depth, style: theme.ToolBody})
		}
		lines = append(lines, renderCompactOutput(theme, width, rows)...)
		if truncated {
			lines = append(lines, toolResultHang+theme.System.Render("↳ (Ctrl+O for more)"))
		}
	}

	if c.diff != "" {
		dl := strings.Split(strings.TrimRight(c.diff, "\n"), "\n")
		truncated := false
		if !c.expanded && len(dl) > collapsedDiffLines {
			dl = dl[:collapsedDiffLines]
			truncated = true
		}
		rows := make([]compactOutputRow, 0, len(dl))
		for _, ln := range dl {
			rows = append(rows, compactOutputRow{text: ln, style: diffLineStyle(theme, ln)})
		}
		lines = append(lines, renderCompactOutput(theme, width, rows)...)
		if truncated {
			lines = append(lines, toolResultHang+theme.System.Render("↳ (Ctrl+O for more)"))
		}
	}

	return strings.Join(lines, "\n")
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
// level). Trailing empty lines are trimmed so the card does not render blank
// tail rows.
func parseToolResult(result string) []respNode {
	lines := strings.Split(result, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	nodes := make([]respNode, 0, len(lines))
	for _, ln := range lines {
		leading := len(ln) - len(strings.TrimLeft(ln, " "))
		nodes = append(nodes, respNode{text: ln[leading:], depth: leading / 2})
	}
	return nodes
}
