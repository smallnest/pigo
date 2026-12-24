package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/smallnest/pigo/internal/cli/ui"
)

// btwPanel renders /btw as a bottom overlay panel matching Claude Code's UX:
// a full-width horizontal rule, bold /btw + question header, indented wrapped
// body (scrollable when taller than the panel cap), and a muted footer hint
// line. It never writes into the main transcript and stays open until Esc.
type btwPanel struct {
	active   bool
	loading  bool
	seq      uint64
	question string
	answer   string
	warning  string
	errText  string
	scroll   int
	copied   bool
}

func (p *btwPanel) openLoading(question string, seq uint64) {
	p.active = true
	p.loading = true
	p.seq = seq
	p.question = question
	p.answer = ""
	p.warning = ""
	p.errText = ""
	p.scroll = 0
	p.copied = false
}

func (p *btwPanel) openStatic(question, answer, warning, errText string) {
	p.active = true
	p.loading = false
	p.question = question
	p.answer = answer
	p.warning = warning
	p.errText = errText
	p.scroll = 0
	p.copied = false
}

func (p *btwPanel) applyDone(msg btwDoneMsg) {
	if !p.active || p.seq != msg.seq {
		return
	}
	p.loading = false
	p.warning = msg.warning
	p.scroll = 0
	p.copied = false
	if msg.err != nil {
		p.errText = fmt.Sprintf("error: %v", msg.err)
		p.answer = ""
		return
	}
	p.errText = ""
	if msg.answer != "" {
		p.answer = msg.answer
	} else {
		p.answer = "(no reply)"
	}
}

func (p *btwPanel) close() {
	p.active = false
	p.loading = false
	p.scroll = 0
	p.copied = false
}

func (p btwPanel) copyableText() string {
	if p.loading || p.errText != "" || strings.TrimSpace(p.answer) == "" {
		return ""
	}
	return p.answer
}

func (p btwPanel) buildBodyLines(theme Theme, width int) []string {
	bodyWidth := width - 6
	if bodyWidth < 1 {
		bodyWidth = 1
	}
	const indent = "    "

	if p.loading {
		return []string{indent + theme.System.Render("Answering…")}
	}

	var out []string
	appendWrapped := func(text string, style lipgloss.Style, styled bool) {
		if text == "" {
			return
		}
		wrapped := text
		if !styled || !ui.Enabled() {
			wrapped = ansi.Wordwrap(wrapped, bodyWidth, "")
		}
		wrapped = ansi.Hardwrap(wrapped, bodyWidth, false)
		for _, ln := range strings.Split(wrapped, "\n") {
			if ln == "" {
				out = append(out, "")
				continue
			}
			if styled {
				out = append(out, indent+style.Render(ln))
			} else {
				out = append(out, indent+ln)
			}
		}
	}

	if p.warning != "" {
		appendWrapped(p.warning, theme.Warn, true)
	}
	if p.errText != "" {
		if len(out) > 0 {
			out = append(out, "")
		}
		appendWrapped(p.errText, theme.Error, true)
	} else if p.answer != "" {
		if len(out) > 0 {
			out = append(out, "")
		}
		rendered := renderMarkdown(p.answer, bodyWidth)
		appendWrapped(rendered, lipgloss.Style{}, false)
	}
	if len(out) == 0 {
		out = []string{""}
	}
	return out
}

// layout is the single source of truth for both relayout() and renderContent()
// so the reserved transcript height and rendered panel height never drift.
func (p btwPanel) layout(theme Theme, width, maxHeight int) (rendered string, height int, totalBody int, visibleBody int) {
	if !p.active {
		return "", 0, 0, 0
	}
	if width < 1 {
		width = 1
	}
	const chromeLines = 5 // rule + header + blank + blank + footer
	maxBody := maxHeight - chromeLines
	if maxBody < 1 {
		maxBody = 1
	}

	bodyLines := p.buildBodyLines(theme, width)
	totalBody = len(bodyLines)
	if totalBody == 0 {
		bodyLines = []string{""}
		totalBody = 1
	}
	visibleBody = totalBody
	if visibleBody > maxBody {
		visibleBody = maxBody
	}

	maxScroll := totalBody - visibleBody
	offset := p.scroll
	if offset < 0 {
		offset = 0
	}
	if offset > maxScroll {
		offset = maxScroll
	}

	rule := lipgloss.NewStyle().
		Foreground(lipgloss.Color(theme.colors.assist)).
		Render(strings.Repeat("━", width))

	btwLabel := lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color(theme.colors.user)).
		Render("/btw")
	header := "  " + btwLabel
	if q := singleLine(p.question); q != "" {
		qLimit := width - 8
		if qLimit < 4 {
			qLimit = 4
		}
		header += " " + theme.System.Render(ansi.Truncate(q, qLimit, "…"))
	}
	header = TruncateToWidth(header, width)

	var hints []string
	if p.copyableText() != "" {
		if p.copied {
			hints = append(hints, theme.Success.Render("copied"))
		} else {
			hints = append(hints, theme.System.Render("c to copy"))
		}
	}
	if totalBody > visibleBody {
		hints = append(hints, theme.System.Render("↑/↓ to scroll"))
	}
	hints = append(hints, theme.System.Render("esc to close"))
	footer := TruncateToWidth("  "+strings.Join(hints, theme.System.Render(" · ")), width)

	lines := make([]string, 0, chromeLines+visibleBody)
	lines = append(lines, rule, header, "")
	lines = append(lines, bodyLines[offset:offset+visibleBody]...)
	lines = append(lines, "", footer)

	return strings.Join(lines, "\n"), len(lines), totalBody, visibleBody
}

func (p btwPanel) panelHeight(theme Theme, width, maxHeight int) int {
	_, h, _, _ := p.layout(theme, width, maxHeight)
	return h
}

func (p btwPanel) view(theme Theme, width, maxHeight int) string {
	rendered, _, _, _ := p.layout(theme, width, maxHeight)
	return rendered
}

func (p *btwPanel) scrollBy(delta int, theme Theme, width, maxHeight int) {
	if !p.active {
		return
	}
	_, _, totalBody, visibleBody := p.layout(theme, width, maxHeight)
	maxScroll := totalBody - visibleBody
	if maxScroll < 0 {
		maxScroll = 0
	}
	p.scroll += delta
	if p.scroll < 0 {
		p.scroll = 0
	}
	if p.scroll > maxScroll {
		p.scroll = maxScroll
	}
}
