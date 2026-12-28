package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/cli/ui"
	"github.com/smallnest/pigo/internal/swarm"
)

const (
	swarmBoardTabFeed = iota
	swarmBoardTabWorkers
	swarmBoardTabModels
)

var swarmBoardTabNames = []string{"Board", "Workers", "Models"}

const swarmBoardTickInterval = 500 * time.Millisecond

// swarmBoardTickMsg triggers periodic live refresh while the Swarm Board modal
// is open. seq prevents duplicate tick loops when closing and reopening quickly.
type swarmBoardTickMsg struct{ seq int }

// swarmBoardKillDoneMsg delivers the outcome of an async worker kill back onto
// the Bubble Tea event loop.
type swarmBoardKillDoneMsg struct {
	name   string
	notice string
	err    error
}

// swarmBoard is the full-screen interactive modal opened by bare `/swarm board`.
// It mirrors configPicker's modal lifecycle (active flag, tab bar, live filter,
// viewport scrolling, Esc to close) and adds inline detail expansion, board
// posting, clearing, and async worker termination.
type swarmBoard struct {
	active       bool
	seq          int
	tab          int
	mgr          *swarm.Manager
	entries      []swarm.BoardEntry
	workers      []swarm.WorkerSnapshot
	catalog      swarm.ModelCatalog
	title        string
	defaultModel string
	selected     int
	expanded     bool
	query        string
	searching    bool
	posting      bool
	postDraft    string
	notice       string
}

func newSwarmBoard(mgr *swarm.Manager, seq int) swarmBoard {
	b := swarmBoard{
		active: true,
		seq:    seq,
		tab:    swarmBoardTabFeed,
		mgr:    mgr,
	}
	b.refresh()
	b.refreshCatalog()
	return b
}

// refresh updates in-memory board and worker snapshots without touching disk.
// Cursor identity is preserved across live updates by Seq (Board) or Name (Workers).
func (b *swarmBoard) refresh() {
	if b.mgr == nil {
		return
	}
	var prevSeq int
	var prevWorker string
	if b.tab == swarmBoardTabFeed && b.selected >= 0 && b.selected < len(b.entries) {
		prevSeq = b.entries[b.selected].Seq
	}
	if b.tab == swarmBoardTabWorkers && b.selected >= 0 && b.selected < len(b.workers) {
		prevWorker = b.workers[b.selected].Name
	}

	b.title = b.mgr.Title()
	b.defaultModel = b.mgr.DefaultModel()
	b.entries = b.mgr.FilterBoard(swarm.BoardFilter{Query: b.query})
	// Display newest messages first so live updates appear immediately at row 0.
	for i, j := 0, len(b.entries)-1; i < j; i, j = i+1, j-1 {
		b.entries[i], b.entries[j] = b.entries[j], b.entries[i]
	}
	allWorkers := b.mgr.Status()
	q := strings.ToLower(strings.TrimSpace(b.query))
	if q == "" {
		b.workers = allWorkers
	} else {
		filtered := make([]swarm.WorkerSnapshot, 0, len(allWorkers))
		for _, w := range allWorkers {
			if strings.Contains(strings.ToLower(w.Name), q) ||
				strings.Contains(strings.ToLower(string(w.State)), q) ||
				strings.Contains(strings.ToLower(w.Model), q) ||
				strings.Contains(strings.ToLower(w.Branch), q) ||
				strings.Contains(strings.ToLower(w.Activity), q) ||
				strings.Contains(strings.ToLower(w.Brief), q) {
				filtered = append(filtered, w)
			}
		}
		b.workers = filtered
	}

	if prevSeq > 0 && b.tab == swarmBoardTabFeed {
		for i, e := range b.entries {
			if e.Seq == prevSeq {
				b.selected = i
				break
			}
		}
	}
	if prevWorker != "" && b.tab == swarmBoardTabWorkers {
		for i, w := range b.workers {
			if w.Name == prevWorker {
				b.selected = i
				break
			}
		}
	}
	b.clampSelection()
}

// refreshCatalog reloads the model/connection catalog (only on open, manual
// refresh, or switching to the Models tab — never on the 500ms timer).
func (b *swarmBoard) refreshCatalog() {
	if b.mgr == nil || b.mgr.Resolver() == nil {
		return
	}
	b.defaultModel = b.mgr.DefaultModel()
	b.catalog = b.mgr.Resolver().Catalog(b.defaultModel)
	b.clampSelection()
}

func (b *swarmBoard) modelRows() []configInfoRow {
	cat := b.catalog
	rows := []configInfoRow{
		{"Main model", firstNonEmpty(cat.ParentModel, "—")},
		{"Main provider", firstNonEmpty(cat.ParentProv, "—")},
		{"Default worker model", firstNonEmpty(cat.DefaultWorker, "inherit")},
	}
	for _, a := range cat.Aliases {
		rows = append(rows, configInfoRow{"alias: " + a.Name, a.Detail})
	}
	for _, c := range cat.Connections {
		state := "missing key"
		if c.Configured {
			state = "configured"
		}
		rows = append(rows, configInfoRow{"conn: " + c.Name, c.Detail + " (" + state + ")"})
	}
	for _, p := range cat.Providers {
		rows = append(rows, configInfoRow{"provider: " + p.Name, p.Detail})
	}
	return rows
}

func (b *swarmBoard) listLen() int {
	switch b.tab {
	case swarmBoardTabFeed:
		return len(b.entries)
	case swarmBoardTabWorkers:
		return len(b.workers)
	case swarmBoardTabModels:
		return len(b.modelRows())
	default:
		return 0
	}
}

func (b *swarmBoard) clampSelection() {
	n := b.listLen()
	if n == 0 {
		b.selected = 0
		b.expanded = false
		return
	}
	if b.selected >= n {
		b.selected = n - 1
	}
	if b.selected < 0 {
		b.selected = 0
	}
}

func (b *swarmBoard) moveSelection(delta int) {
	n := b.listLen()
	if n == 0 {
		return
	}
	b.selected = (b.selected + delta + n) % n
}

func (b *swarmBoard) switchTab(delta int) {
	n := len(swarmBoardTabNames)
	b.tab = (b.tab + delta + n) % n
	b.selected = 0
	b.expanded = false
	b.searching = false
	b.posting = false
	b.notice = ""
	if b.tab == swarmBoardTabModels {
		b.refreshCatalog()
	}
}

func (b *swarmBoard) pasteText(content string) {
	clean := strings.Join(strings.Fields(content), " ")
	if clean == "" {
		return
	}
	switch {
	case b.posting:
		b.postDraft += clean
	case b.searching:
		b.query += clean
		b.refresh()
	}
}

func (m Model) tickSwarmBoard(seq int) tea.Cmd {
	return tea.Tick(swarmBoardTickInterval, func(time.Time) tea.Msg {
		return swarmBoardTickMsg{seq: seq}
	})
}

func killWorkerCmd(mgr *swarm.Manager, name string) tea.Cmd {
	return func() tea.Msg {
		notes, err := mgr.Kill(name)
		notice := ""
		if len(notes) > 0 {
			notice = strings.Join(notes, ", ")
		}
		return swarmBoardKillDoneMsg{name: name, notice: notice, err: err}
	}
}

// runSwarmBoardCommand opens the interactive full-screen Swarm Board modal.
func (m Model) runSwarmBoardCommand(_ string) (tea.Model, tea.Cmd) {
	m.input.Clear()
	m.menu.close()
	mgr := run.SwarmFromTools(m.opts.Tools)
	if mgr == nil {
		mgr = m.opts.Swarm
	}
	if mgr == nil {
		m.transcript.addSystem("swarm unavailable: tools are disabled (--no-tools)")
		m.relayout()
		return m, nil
	}
	nextSeq := m.swarmBoard.seq + 1
	m.swarmBoard = newSwarmBoard(mgr, nextSeq)
	m.relayout()
	return m, m.tickSwarmBoard(nextSeq)
}

func (m Model) handleSwarmBoardKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if !m.swarmBoard.active {
		return m, nil
	}
	key := msg.String()

	if m.swarmBoard.posting {
		switch key {
		case "esc":
			m.swarmBoard.posting = false
			m.swarmBoard.postDraft = ""
		case "enter":
			draft := strings.TrimSpace(m.swarmBoard.postDraft)
			m.swarmBoard.posting = false
			m.swarmBoard.postDraft = ""
			if draft != "" && m.swarmBoard.mgr != nil {
				to, body := parseBoardPostDraft(draft)
				if body != "" {
					e := m.swarmBoard.mgr.PostBoard("user", to, "note", body)
					m.swarmBoard.notice = fmt.Sprintf("posted #%d to %s", e.Seq, e.To)
					m.swarmBoard.tab = swarmBoardTabFeed
					m.swarmBoard.selected = 0
					m.swarmBoard.refresh()
				}
			}
		case "backspace", "ctrl+h":
			r := []rune(m.swarmBoard.postDraft)
			if len(r) > 0 {
				m.swarmBoard.postDraft = string(r[:len(r)-1])
			}
		default:
			if msg.Text != "" {
				m.swarmBoard.postDraft += msg.Text
			}
		}
		return m, nil
	}

	if m.swarmBoard.searching {
		switch key {
		case "esc":
			m.swarmBoard.searching = false
			m.swarmBoard.query = ""
			m.swarmBoard.refresh()
		case "enter":
			m.swarmBoard.searching = false
		case "backspace", "ctrl+h":
			r := []rune(m.swarmBoard.query)
			if len(r) > 0 {
				m.swarmBoard.query = string(r[:len(r)-1])
			}
			m.swarmBoard.refresh()
		case "up":
			m.swarmBoard.moveSelection(-1)
		case "down":
			m.swarmBoard.moveSelection(1)
		default:
			if msg.Text != "" {
				m.swarmBoard.query += msg.Text
				m.swarmBoard.refresh()
			}
		}
		return m, nil
	}

	switch key {
	case "left", "shift+tab":
		m.swarmBoard.switchTab(-1)
	case "right", "tab":
		m.swarmBoard.switchTab(1)
	case "up":
		m.swarmBoard.moveSelection(-1)
	case "down":
		m.swarmBoard.moveSelection(1)
	case "pgup":
		m.swarmBoard.moveSelection(-5)
	case "pgdown":
		m.swarmBoard.moveSelection(5)
	case "enter", "space", " ":
		if m.swarmBoard.tab != swarmBoardTabModels && m.swarmBoard.listLen() > 0 {
			m.swarmBoard.expanded = !m.swarmBoard.expanded
		}
	case "/":
		if m.swarmBoard.tab == swarmBoardTabFeed || m.swarmBoard.tab == swarmBoardTabWorkers {
			m.swarmBoard.searching = true
		}
	case "p":
		m.swarmBoard.tab = swarmBoardTabFeed
		m.swarmBoard.posting = true
		m.swarmBoard.postDraft = ""
		m.swarmBoard.notice = ""
	case "c":
		if m.swarmBoard.mgr != nil {
			m.swarmBoard.mgr.ClearBoard()
			m.swarmBoard.notice = "board cleared"
			m.swarmBoard.refresh()
		}
	case "k":
		if m.swarmBoard.tab == swarmBoardTabWorkers && m.swarmBoard.mgr != nil && len(m.swarmBoard.workers) > 0 {
			w := m.swarmBoard.workers[m.swarmBoard.selected]
			if w.State == swarm.WorkerKilled {
				m.swarmBoard.notice = w.Name + " already killed"
			} else {
				m.swarmBoard.notice = "killing " + w.Name + "…"
				return m, killWorkerCmd(m.swarmBoard.mgr, w.Name)
			}
		}
	case "r":
		m.swarmBoard.refresh()
		m.swarmBoard.refreshCatalog()
		m.swarmBoard.notice = "refreshed"
	case "esc", "q", "ctrl+c":
		if key == "esc" && m.swarmBoard.query != "" {
			m.swarmBoard.query = ""
			m.swarmBoard.refresh()
			return m, nil
		}
		m.swarmBoard.active = false
		m.swarmBoard.seq++
		m.swarmBoard.searching = false
		m.swarmBoard.posting = false
		m.relayout()
	}
	return m, nil
}

// parseBoardPostDraft parses an optional leading "@target" token from an
// interactive post draft, defaulting the recipient to "all".
func parseBoardPostDraft(draft string) (to, body string) {
	draft = strings.TrimSpace(draft)
	if strings.HasPrefix(draft, "@") {
		if i := strings.IndexAny(draft, " \t"); i > 1 {
			return draft[1:i], strings.TrimSpace(draft[i+1:])
		}
		return "all", ""
	}
	return "all", draft
}

func (m Model) renderSwarmBoardContent() string {
	width := m.width
	if width <= 0 {
		width = 80
	}
	height := m.height
	if height <= 0 {
		height = 24
	}
	lines := m.swarmBoardView(width, height)
	if len(lines) > height {
		lines = lines[:height]
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

func (m Model) swarmBoardView(width, height int) []string {
	const base = "  "
	b := m.swarmBoard
	theme := m.theme
	subtitle := theme.ToolBody

	// Header tab bar + swarm summary.
	activeTab := lipgloss.NewStyle().Reverse(true).Bold(true)
	tabs := make([]string, 0, len(swarmBoardTabNames))
	for i, name := range swarmBoardTabNames {
		label := " " + name + " "
		if i == b.tab {
			tabs = append(tabs, activeTab.Render(label))
		} else {
			tabs = append(tabs, subtitle.Render(label))
		}
	}
	meta := fmt.Sprintf("%d workers · %d msgs", len(b.workers), len(b.entries))
	if b.title != "" {
		meta = b.title + " · " + meta
	}
	header := base + strings.Join(tabs, " ") + "  " + subtitle.Render(meta)
	lines := []string{TruncateToWidth(header, width), ""}

	// Post composer or filter bar.
	switch {
	case b.posting:
		lines = append(lines, TruncateToWidth(base+theme.Accent.Render("post> ")+b.postDraft+"▏ "+subtitle.Render("(optional @worker prefix, enter send, esc cancel)"), width))
	case b.query != "" || b.searching:
		q := b.query
		if b.searching {
			q += "▏"
		}
		lines = append(lines, TruncateToWidth(base+"⌕ "+theme.Accent.Render(q), width))
	default:
		lines = append(lines, base+"⌕ "+subtitle.Render("Filter board or workers… (/)"))
	}
	lines = append(lines, "")

	// Reserve 2 rows for footer (blank + footer) and 2 rows for notice if present.
	maxContent := height - 2
	if maxContent < 0 {
		maxContent = 0
	}
	reservedForNotice := 0
	if b.notice != "" {
		reservedForNotice = 2
	}
	bodyBudget := maxContent - len(lines) - reservedForNotice
	if bodyBudget < 1 {
		bodyBudget = 1
	}

	var body []string
	switch b.tab {
	case swarmBoardTabFeed:
		body = m.swarmBoardFeedLines(width, bodyBudget)
	case swarmBoardTabWorkers:
		body = m.swarmBoardWorkerLines(width, bodyBudget)
	case swarmBoardTabModels:
		body = m.swarmBoardModelLines(width, bodyBudget)
	}
	if len(body) > bodyBudget {
		body = body[:bodyBudget]
	}
	lines = append(lines, body...)

	if b.notice != "" {
		for len(lines) < maxContent-2 {
			lines = append(lines, "")
		}
		lines = append(lines, "", TruncateToWidth(base+theme.Accent.Render(b.notice), width))
	}

	footer := base + subtitle.Render("←/→ tabs · ↑/↓ navigate · enter expand · / filter · p post · k kill · c clear · r refresh · esc close")
	if height > 0 {
		if len(lines) > maxContent {
			lines = lines[:maxContent]
		}
		for len(lines) < maxContent {
			lines = append(lines, "")
		}
		lines = append(lines, "", TruncateToWidth(footer, width))
	} else {
		lines = append(lines, "", TruncateToWidth(footer, width))
	}
	return lines
}

func (m Model) swarmBoardFeedLines(width, budget int) []string {
	const base = "  "
	b := m.swarmBoard
	theme := m.theme
	subtitle := theme.ToolBody
	accent := theme.Accent.Bold(true)
	normal := theme.Assistant

	if len(b.entries) == 0 {
		if b.query != "" {
			return []string{base + subtitle.Render("No board messages match filter")}
		}
		return []string{base + subtitle.Render("Board is empty — press p to post a note or run /swarm <goal>")}
	}

	var detail []string
	if b.expanded && b.selected >= 0 && b.selected < len(b.entries) {
		e := b.entries[b.selected]
		maxDetail := budget - 3
		if maxDetail < 1 {
			maxDetail = 1
		}
		if maxDetail > 10 {
			maxDetail = 10
		}
		detail = wrapSwarmLines(e.Content, width-6, maxDetail)
	}

	itemBudget := budget - len(detail)
	if itemBudget < 1 {
		itemBudget = 1
	}
	start, end := budgetedWindow(len(b.entries), b.selected, itemBudget)
	lines := make([]string, 0, budget)
	if start > 0 {
		lines = append(lines, base+subtitle.Render(fmt.Sprintf("↑ %d newer", start)))
	}
	for i := start; i < end; i++ {
		e := b.entries[i]
		cursor := "  "
		rowStyle := normal
		if i == b.selected {
			cursor = accent.Render("❯ ")
			rowStyle = accent
		}
		route := e.From
		if e.To != "" {
			route += "→" + e.To
		}
		ts := e.At.Local().Format("15:04:05")
		prefix := fmt.Sprintf("#%d %s [%s] %s  ", e.Seq, ts, e.Kind, route)
		preview := ui.OneLine(e.Content)
		line := base + cursor + rowStyle.Render(prefix) + subtitle.Render(preview)
		lines = append(lines, TruncateToWidth(line, width))

		if i == b.selected && len(detail) > 0 {
			for _, wline := range detail {
				lines = append(lines, TruncateToWidth(base+"    "+normal.Render(wline), width))
			}
		}
	}
	if end < len(b.entries) {
		lines = append(lines, base+subtitle.Render(fmt.Sprintf("↓ %d older", len(b.entries)-end)))
	}
	return lines
}

func (m Model) swarmBoardWorkerLines(width, budget int) []string {
	const base = "  "
	b := m.swarmBoard
	theme := m.theme
	subtitle := theme.ToolBody
	accent := theme.Accent.Bold(true)
	normal := theme.Assistant

	if len(b.workers) == 0 {
		if b.query != "" {
			return []string{base + subtitle.Render("No workers match filter")}
		}
		return []string{base + subtitle.Render("No workers yet — launch with /swarm <goal>")}
	}

	type styledLine struct {
		text string
		warn bool
		dim  bool
	}
	var detail []styledLine
	if b.expanded && b.selected >= 0 && b.selected < len(b.workers) {
		w := b.workers[b.selected]
		if w.Brief != "" {
			for _, wl := range wrapSwarmLines("brief: "+w.Brief, width-6, 4) {
				detail = append(detail, styledLine{text: wl, dim: true})
			}
		}
		if w.WorkDir != "" && w.Workspace == swarm.WorkspaceWorktree {
			detail = append(detail, styledLine{text: "worktree: " + w.WorkDir, dim: true})
		}
		if w.Error != "" {
			detail = append(detail, styledLine{text: "error: " + w.Error, warn: true})
		}
		if w.LastOutput != "" {
			for _, wl := range wrapSwarmLines(w.LastOutput, width-6, 6) {
				detail = append(detail, styledLine{text: wl})
			}
		}
		maxDetail := budget - 3
		if maxDetail < 1 {
			maxDetail = 1
		}
		if len(detail) > maxDetail {
			detail = detail[:maxDetail]
		}
	}

	itemBudget := budget - len(detail)
	if itemBudget < 1 {
		itemBudget = 1
	}
	start, end := budgetedWindow(len(b.workers), b.selected, itemBudget)
	lines := make([]string, 0, budget)
	if start > 0 {
		lines = append(lines, base+subtitle.Render(fmt.Sprintf("↑ %d more", start)))
	}
	for i := start; i < end; i++ {
		w := b.workers[i]
		cursor := "  "
		nameStyle := normal
		if i == b.selected {
			cursor = accent.Render("❯ ")
			nameStyle = accent
		}
		modelLabel := w.Model
		if w.ThinkingLevel != "" && w.ThinkingLevel != "off" {
			modelLabel += "@" + w.ThinkingLevel
		}
		extra := w.Elapsed.Round(time.Millisecond).String()
		if w.Activity != "" && w.State == swarm.WorkerWorking {
			extra = w.Activity + " · " + extra
		}
		if w.Branch != "" {
			extra += " · " + w.Branch
		}
		head := fmt.Sprintf("%-14s %-8s [%s]", w.Name, w.State, modelLabel)
		lines = append(lines, TruncateToWidth(base+cursor+nameStyle.Render(head)+"  "+subtitle.Render(extra), width))

		if i == b.selected && len(detail) > 0 {
			for _, dl := range detail {
				style := normal
				if dl.warn {
					style = theme.Warn
				} else if dl.dim {
					style = subtitle
				}
				lines = append(lines, TruncateToWidth(base+"    "+style.Render(dl.text), width))
			}
		}
	}
	if end < len(b.workers) {
		lines = append(lines, base+subtitle.Render(fmt.Sprintf("↓ %d more", len(b.workers)-end)))
	}
	return lines
}

func (m Model) swarmBoardModelLines(width, budget int) []string {
	const base = "  "
	rows := m.swarmBoard.modelRows()
	if len(rows) == 0 {
		return []string{base + m.theme.ToolBody.Render("No models configured")}
	}
	start, end := budgetedWindow(len(rows), m.swarmBoard.selected, budget)
	lines := make([]string, 0, budget)
	if start > 0 {
		lines = append(lines, base+m.theme.ToolBody.Render(fmt.Sprintf("↑ %d more", start)))
	}
	rendered := m.configInfoLines(width, rows[start:end])
	for _, r := range rendered {
		lines = append(lines, TruncateToWidth(r, width))
	}
	if end < len(rows) {
		lines = append(lines, base+m.theme.ToolBody.Render(fmt.Sprintf("↓ %d more", len(rows)-end)))
	}
	return lines
}

// budgetedWindow computes [start, end) such that the rendered rows PLUS any
// leading/trailing scroll indicator lines fit strictly within budget.
func budgetedWindow(total, selected, budget int) (start, end int) {
	if budget < 1 {
		budget = 1
	}
	if total <= budget {
		return 0, total
	}
	visible := budget - 2 // reserve up to 2 rows for ↑/↓ indicators
	if visible < 1 {
		visible = 1
	}
	start = selected - visible/2
	if start < 0 {
		start = 0
	}
	if start > total-visible {
		start = total - visible
	}
	return start, start + visible
}

func wrapSwarmLines(text string, width, maxLines int) []string {
	if width <= 8 {
		width = 8
	}
	var out []string
	for _, para := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		for _, seg := range wrapToWidth(para, width) {
			out = append(out, seg)
		}
	}
	if maxLines > 0 && len(out) > maxLines {
		out = out[:maxLines]
		out[maxLines-1] = TruncateToWidth(out[maxLines-1], width-1) + "…"
	}
	return out
}
