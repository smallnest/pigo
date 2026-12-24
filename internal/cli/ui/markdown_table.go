package ui

import (
	"strings"
	"sync"

	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/x/ansi"
)

// GFM tables are rendered by pigo rather than glamour: glamour v1's table
// renderer disables the outer top/bottom/left/right borders and draws no row
// separators, leaving only a header rule and column pipes. Here each top-level
// table is rendered with lipgloss's full normal border plus row separators,
// while every non-table chunk still goes through the caller's glamour renderer.
// Cell inline Markdown (code spans, emphasis, links) is rendered through a
// margin-free glamour renderer so it matches the surrounding palette.

type mdTableAlign int

const (
	mdAlignLeft mdTableAlign = iota
	mdAlignCenter
	mdAlignRight
)

type markdownTable struct {
	headers []string
	rows    [][]string
	aligns  []mdTableAlign
}

type markdownSegment struct {
	text  string
	table *markdownTable
}

// RenderMarkdownDocument renders src as terminal Markdown, replacing top-level
// GFM tables with fully bordered tables. All other Markdown is delegated to
// render. width caps rendered table lines (0 means natural content width).
// When src contains no tables render is called once on the original source, so
// existing output is byte-identical.
func RenderMarkdownDocument(src string, width int, dark bool, render func(string) (string, error)) (string, error) {
	segments := splitMarkdownTables(src)
	hasTable := false
	for _, seg := range segments {
		if seg.table != nil {
			hasTable = true
			break
		}
	}
	if !hasTable {
		return renderProseWithTildeGuard(src, render)
	}
	parts := make([]string, 0, len(segments))
	for _, seg := range segments {
		if seg.table != nil {
			if out := renderMarkdownTable(*seg.table, width, dark); out != "" {
				parts = append(parts, out)
			}
			continue
		}
		if strings.TrimSpace(seg.text) == "" {
			continue
		}
		out, err := renderProseWithTildeGuard(seg.text, render)
		if err != nil {
			return "", err
		}
		if trimmed := strings.Trim(out, "\n"); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return "\n" + strings.Join(parts, "\n\n") + "\n", nil
}

func renderProseWithTildeGuard(text string, render func(string) (string, error)) (string, error) {
	masked, placeholder := maskSingleTildes(text)
	out, err := render(masked)
	if err != nil {
		return "", err
	}
	if placeholder != "" {
		out = strings.ReplaceAll(out, placeholder, "~")
	}
	return out, nil
}

func pickTildePlaceholder(src string) string {
	for r := rune(0xE07E); r <= 0xE0FF; r++ {
		s := string(r)
		if !strings.Contains(src, s) {
			return s
		}
	}
	return ""
}

// maskSingleTildes replaces standalone single '~' characters outside fenced
// code blocks, inline code spans, bare URLs, and link destinations with a
// 1-column PUA placeholder rune so goldmark's GFM single-tilde strikethrough
// extension does not turn numeric ranges (2~3°C, 1~2 级) or Unix paths (~/foo)
// into accidental <del> spans. Callers restore the placeholder to "~" after
// rendering; genuine double-tilde ~~strikethrough~~ and \~ are preserved.
func maskSingleTildes(src string) (string, string) {
	if !strings.ContainsRune(src, '~') {
		return src, ""
	}
	placeholder := pickTildePlaceholder(src)
	if placeholder == "" {
		return src, ""
	}
	lines := strings.Split(src, "\n")
	var out strings.Builder
	var prose []string
	changed := false
	flushProse := func() {
		if len(prose) == 0 {
			return
		}
		masked, didChange := maskSingleTildesProse(strings.Join(prose, "\n"), placeholder)
		if didChange {
			changed = true
		}
		out.WriteString(masked)
		prose = prose[:0]
	}

	inFence := false
	var fenceChar byte
	fenceLen := 0
	wrote := false
	writeLine := func(s string) {
		if wrote {
			out.WriteByte('\n')
		}
		out.WriteString(s)
		wrote = true
	}

	for _, line := range lines {
		if inFence {
			writeLine(line)
			if isClosingFence(line, fenceChar, fenceLen) {
				inFence = false
			}
			continue
		}
		if ch, n, ok := fenceLine(line); ok {
			if len(prose) > 0 {
				if wrote {
					out.WriteByte('\n')
				}
				flushProse()
				wrote = true
			}
			inFence = true
			fenceChar = ch
			fenceLen = n
			writeLine(line)
			continue
		}
		prose = append(prose, line)
	}
	if len(prose) > 0 {
		if wrote {
			out.WriteByte('\n')
		}
		flushProse()
	}
	if !changed {
		return src, ""
	}
	return out.String(), placeholder
}

func maskSingleTildesProse(s, placeholder string) (string, bool) {
	if !strings.ContainsRune(s, '~') {
		return s, false
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	changed := false
	for i := 0; i < len(s); {
		ch := s[i]
		if ch == '\\' {
			if i+1 < len(s) {
				b.WriteString(s[i : i+2])
				i += 2
			} else {
				b.WriteByte(ch)
				i++
			}
			continue
		}
		if ch == '`' {
			k := 0
			for i+k < len(s) && s[i+k] == '`' {
				k++
			}
			if end := findClosingBackticks(s, i+k, k); end >= 0 {
				b.WriteString(s[i : end+k])
				i = end + k
			} else {
				b.WriteString(s[i : i+k])
				i += k
			}
			continue
		}
		if ch == ']' && i+1 < len(s) && s[i+1] == '(' {
			b.WriteString("](")
			i += 2
			depth := 1
			for i < len(s) && depth > 0 && s[i] != '\n' {
				c := s[i]
				if c == '\\' && i+1 < len(s) {
					b.WriteString(s[i : i+2])
					i += 2
					continue
				}
				if c == '(' {
					depth++
				} else if c == ')' {
					depth--
				}
				b.WriteByte(c)
				i++
			}
			continue
		}
		if ch == 'h' && (strings.HasPrefix(s[i:], "https://") || strings.HasPrefix(s[i:], "http://")) {
			start := i
			for i < len(s) {
				c := s[i]
				if c == ' ' || c == '\t' || c == '\n' || c == '\r' ||
					c == ')' || c == '>' || c == ']' || c == '"' || c == '\'' {
					break
				}
				i++
			}
			b.WriteString(s[start:i])
			continue
		}
		if ch == '~' {
			n := 0
			for i+n < len(s) && s[i+n] == '~' {
				n++
			}
			if n == 1 {
				b.WriteString(placeholder)
				changed = true
			} else {
				b.WriteString(s[i : i+n])
			}
			i += n
			continue
		}
		b.WriteByte(ch)
		i++
	}
	return b.String(), changed
}

func findClosingBackticks(s string, from, width int) int {
	for i := from; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		n := 0
		for i+n < len(s) && s[i+n] == '`' {
			n++
		}
		if n == width {
			return i
		}
		i += n
	}
	return -1
}

// splitMarkdownTables splits src into prose and top-level GFM table segments.
// Fenced code blocks are tracked so pipe-delimited text inside them is left to
// the prose renderer.
func splitMarkdownTables(src string) []markdownSegment {
	lines := strings.Split(src, "\n")
	var segs []markdownSegment
	textStart := 0
	inFence := false
	var fenceChar byte
	fenceLen := 0

	emitText := func(end int) {
		if end <= textStart {
			return
		}
		segs = append(segs, markdownSegment{text: strings.Join(lines[textStart:end], "\n")})
		textStart = end
	}

	for i := 0; i < len(lines); {
		line := lines[i]
		if inFence {
			if isClosingFence(line, fenceChar, fenceLen) {
				inFence = false
			}
			i++
			continue
		}
		if ch, n, ok := fenceLine(line); ok {
			inFence = true
			fenceChar = ch
			fenceLen = n
			i++
			continue
		}
		if tbl, next, ok := parseMarkdownTable(lines, i); ok {
			emitText(i)
			copyTbl := tbl
			segs = append(segs, markdownSegment{table: &copyTbl})
			i = next
			textStart = next
			continue
		}
		i++
	}
	emitText(len(lines))
	if len(segs) == 0 {
		return []markdownSegment{{text: src}}
	}
	return segs
}

func parseMarkdownTable(lines []string, start int) (markdownTable, int, bool) {
	if start+1 >= len(lines) {
		return markdownTable{}, start, false
	}
	headerLine, delimLine := lines[start], lines[start+1]
	if !containsUnescapedPipe(headerLine) || !containsUnescapedPipe(delimLine) {
		return markdownTable{}, start, false
	}
	aligns, ok := parseTableDelimiter(delimLine)
	if !ok {
		return markdownTable{}, start, false
	}
	headers := splitTableRow(headerLine)
	if len(headers) == 0 || len(headers) != len(aligns) {
		return markdownTable{}, start, false
	}
	tbl := markdownTable{
		headers: append([]string(nil), headers...),
		aligns:  aligns,
	}
	j := start + 2
	for j < len(lines) {
		line := lines[j]
		if strings.TrimSpace(line) == "" || !containsUnescapedPipe(line) {
			break
		}
		cells := splitTableRow(line)
		if len(cells) == 0 {
			break
		}
		if len(cells) < len(headers) {
			cells = append(cells, make([]string, len(headers)-len(cells))...)
		}
		if len(cells) > len(headers) {
			cells = cells[:len(headers)]
		}
		tbl.rows = append(tbl.rows, cells)
		j++
	}
	return tbl, j, true
}

func parseTableDelimiter(line string) ([]mdTableAlign, bool) {
	if !containsUnescapedPipe(line) {
		return nil, false
	}
	cells := splitTableRow(line)
	if len(cells) == 0 {
		return nil, false
	}
	aligns := make([]mdTableAlign, len(cells))
	for i, cell := range cells {
		if cell == "" {
			return nil, false
		}
		left := strings.HasPrefix(cell, ":")
		right := strings.HasSuffix(cell, ":")
		body := cell
		if left {
			body = body[1:]
		}
		if right && len(body) > 0 {
			body = body[:len(body)-1]
		}
		if body == "" {
			return nil, false
		}
		for _, r := range body {
			if r != '-' {
				return nil, false
			}
		}
		switch {
		case left && right:
			aligns[i] = mdAlignCenter
		case right:
			aligns[i] = mdAlignRight
		default:
			aligns[i] = mdAlignLeft
		}
	}
	return aligns, true
}

func containsUnescapedPipe(s string) bool {
	escaped := false
	for i := 0; i < len(s); i++ {
		switch {
		case escaped:
			escaped = false
		case s[i] == '\\':
			escaped = true
		case s[i] == '|':
			return true
		}
	}
	return false
}

// splitTableRow splits one table row into trimmed cells, honoring backslash
// escapes and stripping the optional outer pipes.
func splitTableRow(line string) []string {
	s := strings.TrimSpace(line)
	if s == "" {
		return nil
	}
	var cells []string
	var cur strings.Builder
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			if ch == '|' {
				cur.WriteByte('|')
			} else {
				cur.WriteByte('\\')
				cur.WriteByte(ch)
			}
			escaped = false
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch == '|' {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if escaped {
		cur.WriteByte('\\')
	}
	cells = append(cells, strings.TrimSpace(cur.String()))
	if len(cells) > 0 && strings.HasPrefix(s, "|") {
		cells = cells[1:]
	}
	if len(cells) > 0 && endsWithUnescapedPipe(s) {
		cells = cells[:len(cells)-1]
	}
	return cells
}

func endsWithUnescapedPipe(s string) bool {
	if !strings.HasSuffix(s, "|") {
		return false
	}
	slashes := 0
	for i := len(s) - 2; i >= 0 && s[i] == '\\'; i-- {
		slashes++
	}
	return slashes%2 == 0
}

func fenceLine(line string) (byte, int, bool) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) >= 4 || len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	return ch, n, true
}

func isClosingFence(line string, ch byte, minLen int) bool {
	trimmed := strings.TrimSpace(line)
	if len(trimmed) < minLen || trimmed[0] != ch {
		return false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	return n >= minLen && strings.TrimSpace(trimmed[n:]) == ""
}

var (
	inlineTableMu        sync.Mutex
	inlineTableRenderers = map[bool]*glamour.TermRenderer{}
)

func pickCellSentinel(src string) string {
	for r := rune(0xE000); r <= 0xE07D; r++ {
		s := string(r)
		if !strings.Contains(src, s) {
			return s
		}
	}
	return ""
}

// stripSentinelAndSpace removes the PUA inline-guard sentinel and the single
// synthetic space after it, skipping any ANSI CSI sequences emitted between
// them by glamour.
func stripSentinelAndSpace(rendered, sentinel string) string {
	idx := strings.Index(rendered, sentinel)
	if idx < 0 {
		return rendered
	}
	without := rendered[:idx] + rendered[idx+len(sentinel):]
	pos := idx
	for pos < len(without) {
		if without[pos] == '\x1b' && pos+1 < len(without) && without[pos+1] == '[' {
			j := pos + 2
			for j < len(without) && (without[j] < 0x40 || without[j] > 0x7E) {
				j++
			}
			if j < len(without) {
				pos = j + 1
				continue
			}
			break
		}
		if without[pos] == ' ' {
			return without[:pos] + without[pos+1:]
		}
		break
	}
	return without
}

// trimBlankANSILines trims leading and trailing lines that contain only
// whitespace and/or ANSI escape sequences.
func trimBlankANSILines(s string) string {
	lines := strings.Split(s, "\n")
	start := 0
	for start < len(lines) && strings.TrimSpace(ansi.Strip(lines[start])) == "" {
		start++
	}
	end := len(lines)
	for end > start && strings.TrimSpace(ansi.Strip(lines[end-1])) == "" {
		end--
	}
	return strings.Join(lines[start:end], "\n")
}

// inlineTableCell renders one cell's inline Markdown with no document margin
// or block spacing so it can be dropped into a table cell. A PUA sentinel
// prefix keeps goldmark from parsing block-level starters (#, ##, -, 1., >,
// ---, fences) inside a cell as headings/lists/quotes/rules.
func inlineTableCell(dark bool, cell string) string {
	trimmed := strings.TrimSpace(cell)
	if trimmed == "" {
		return ""
	}
	inlineTableMu.Lock()
	r := inlineTableRenderers[dark]
	if r == nil {
		cfg := MarkdownStyle(dark)
		cfg.Document.Margin = nil
		cfg.Document.BlockPrefix = ""
		cfg.Document.BlockSuffix = ""
		var err error
		r, err = glamour.NewTermRenderer(
			glamour.WithStyles(cfg),
			glamour.WithWordWrap(0),
		)
		if err != nil {
			inlineTableMu.Unlock()
			return trimmed
		}
		inlineTableRenderers[dark] = r
	}
	masked, tildePlaceholder := maskSingleTildes(trimmed)
	sentinel := pickCellSentinel(masked)
	input := masked
	if sentinel != "" {
		input = sentinel + " " + masked
	}
	out, err := r.Render(input)
	inlineTableMu.Unlock()
	if err != nil {
		return trimmed
	}
	if sentinel != "" {
		out = stripSentinelAndSpace(out, sentinel)
	}
	if tildePlaceholder != "" {
		out = strings.ReplaceAll(out, tildePlaceholder, "~")
	}
	return trimBlankANSILines(out)
}

func renderMarkdownTable(tbl markdownTable, width int, dark bool) string {
	headers := make([]string, len(tbl.headers))
	for i, cell := range tbl.headers {
		headers[i] = strings.ReplaceAll(inlineTableCell(dark, cell), "\n", " ")
	}
	rows := make([][]string, len(tbl.rows))
	for i, row := range tbl.rows {
		rows[i] = make([]string, len(row))
		for j, cell := range row {
			rows[i][j] = inlineTableCell(dark, cell)
		}
	}

	build := func(w int) string {
		t := table.New().
			Headers(headers...).
			Border(lipgloss.NormalBorder()).
			BorderRow(true).
			StyleFunc(func(_, col int) lipgloss.Style {
				st := lipgloss.NewStyle().Padding(0, 1)
				if col < len(tbl.aligns) {
					switch tbl.aligns[col] {
					case mdAlignCenter:
						st = st.Align(lipgloss.Center)
					case mdAlignRight:
						st = st.Align(lipgloss.Right)
					default:
						st = st.Align(lipgloss.Left)
					}
				}
				return st
			})
		for _, row := range rows {
			t.Row(row...)
		}
		if w > 0 {
			t.Width(w)
		}
		return t.String()
	}

	out := build(0)
	const margin = 2
	indent := strings.Repeat(" ", margin)
	if width > 0 {
		available := width - margin
		if available < 1 {
			available = width
		}
		if Width(out) > available {
			out = build(available)
		}
		if width < margin {
			indent = strings.Repeat(" ", width)
		}
	}
	lines := strings.Split(out, "\n")
	for i := range lines {
		lines[i] = indent + lines[i]
	}
	return strings.Join(lines, "\n")
}
