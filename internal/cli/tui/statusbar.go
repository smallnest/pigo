package tui

import (
	"fmt"
	"os"
	"strings"

	"github.com/smallnest/pigo/internal/cli/ui"
)

// statusBar renders the persistent bottom line in the pigo-statusline layout:
// directory, git, model, and context usage on one powerline ribbon. It keeps
// its own palette so the ribbon matches the Claude Code statusLine output
// rather than the Theme's other transcript styles.
//
// The ribbon mirrors pigo-statusline's default config: powerline style, dark
// theme, blocks bar, unicode symbols, short dir style, compact_at=88, and the
// same 24-bit-vs-256 color detection. Width fitting uses ui.Width so CJK and
// emoji count as two columns.
type statusBar struct {
	theme Theme

	// Static-ish config sourced from Options.
	model    string
	thinking string

	// cwd is the launch directory with $HOME already abbreviated to "~".
	cwd string

	// git is the latest probe result; rendered only when git.ok is true.
	git gitInfoMsg

	// contextPct is the latest context-window utilization in percent [0,100],
	// derived from telemetryMsg (ContextUtilization * 100). -1 means unknown, so
	// the segment is hidden until the first telemetry arrives.
	contextPct int

	// tokens is the most recently observed context-token count (ContextTokens),
	// shown as the used side of "(used/window)". 0 means unknown.
	tokens int

	// window is the context-window size from telemetry. 0 means unknown.
	window int

	// contextUtil is the unrounded context utilization percentage (0..100) and
	// the token totals behind it, exposed to an external statusline command.
	contextUtil      float64
	inputTokens      int
	cacheReadTokens  int
	cacheWriteTokens int

	// task is the current activity text. The statusline layout has no slot for
	// it, so it is retained only so callers can keep setting it.
	task string

	// mode is the active workflow badge ("plan" or "goal"); empty hides it.
	mode string
}

// newStatusBar builds a status bar from the theme, resolved Options, and the
// launch directory. contextPct starts at -1 (unknown) so the context segment
// stays hidden until telemetry arrives.
func newStatusBar(theme Theme, opts Options, cwd string) statusBar {
	return statusBar{
		theme:      theme,
		model:      opts.Model,
		thinking:   string(opts.ThinkingLevel),
		cwd:        abbreviateHome(cwd),
		contextPct: -1,
	}
}

// SetGit stores the latest git probe result.
func (s *statusBar) SetGit(g gitInfoMsg) { s.git = g }

// SetModel updates the displayed model name after a /model switch.
func (s *statusBar) SetModel(model string) { s.model = model }

// SetThinking updates the reasoning-effort level after a /think switch. The
// statusline ribbon does not display it; the setter stays for existing callers.
func (s *statusBar) SetThinking(level string) { s.thinking = level }

// SetTelemetry updates the context-usage percentage from a telemetry event.
// A zero/unknown window (ContextWindow == 0) leaves the segment hidden.
func (s *statusBar) SetTelemetry(ev telemetryEventView) {
	s.inputTokens = ev.inputTokens
	s.cacheReadTokens = ev.cacheReadTokens
	s.cacheWriteTokens = ev.cacheWriteTokens
	if ev.window <= 0 {
		s.contextPct = -1
		s.tokens = 0
		s.window = 0
		s.contextUtil = 0
		return
	}
	utilPct := ev.util * 100
	if utilPct < 0 {
		utilPct = 0
	}
	if utilPct > 100 {
		utilPct = 100
	}
	pct := int(utilPct + 0.5)
	s.contextPct = pct
	s.contextUtil = utilPct
	s.window = ev.window
	if ev.tokens > 0 {
		s.tokens = ev.tokens
	}
}

// SetTask records the current activity text (not rendered in the ribbon).
func (s *statusBar) SetTask(task string) { s.task = task }

// SetMode sets the active mode badge ("plan", "goal", or "" to hide).
func (s *statusBar) SetMode(mode string) { s.mode = mode }

// telemetryEventView is the minimal projection of agentcore.TelemetryEvent the
// status bar needs, so the caller (model.go) adapts the event rather than this
// file depending on agentcore directly for a two-field read.
type telemetryEventView struct {
	util             float64
	window           int
	tokens           int
	inputTokens      int
	cacheReadTokens  int
	cacheWriteTokens int
}

// Glyphs mirror pigo-statusline's unicode symbol set.
const (
	sbGlyphModel   = "✦"
	sbGlyphBranch  = "⎇"
	sbGlyphDirty   = "●"
	sbGlyphContext = "◔"
	sbGlyphArrow   = "→"
	sbSepArrow     = "\ue0b0"
	sbEllipsis     = "…"
)

// statusPalette is one theme's powerline ribbon colors. DefaultTheme matches
// pigo-statusline's default "dark" theme; other built-in themes carry their own
// palette so the bar stays readable on light and high-contrast terminals.
type statusPalette struct {
	dirBg, dirFg         sbRGB
	gitBg, gitFg         sbRGB
	modelBg, modelFg     sbRGB
	ctxBg, ctxFg         sbRGB
	ctxWarnBg, ctxWarnFg sbRGB
	ctxCritBg, ctxCritFg sbRGB
}

type sbRGB struct{ r, g, b uint8 }

func rgb(r, g, b uint8) sbRGB { return sbRGB{r: r, g: g, b: b} }

func (s statusBar) palette() statusPalette {
	if s.theme.status == (statusPalette{}) {
		return defaultStatusPalette
	}
	return s.theme.status
}

// Truncation priority: higher survives longer when the terminal is too narrow.
const (
	prioCwd   = 0
	prioGit   = 1
	prioModel = 2
	prioMode  = 3
	prioCtx   = 4
)

type segment struct {
	text     string
	fg, bg   sbRGB
	priority int
}

// Render lays the bar out as a single powerline ribbon in pigo-statusline
// order (directory, git, model, context). Each segment is a filled block
// joined to the next by an arrow drawn in the left block's background color;
// the ribbon closes with an arrow back to the terminal background and the tail
// is padded with spaces so the row spans the full width. Narrow terminals drop
// whole segments from lowest to highest priority and, as a last resort,
// hard-truncate the highest-priority segment. The rendered row's display
// width is always exactly width for width > 0; a non-positive width yields "".
func (s statusBar) Render(width int) string {
	if width <= 0 {
		return ""
	}
	compact := width < 88
	tc := sbTrueColor()
	segs := s.segments(compact)
	for len(segs) > 0 {
		ribbon, w := renderRibbon(segs, tc)
		if w <= width {
			return ribbon + strings.Repeat(" ", width-w)
		}
		if len(segs) == 1 {
			break
		}
		segs = dropLowest(segs)
	}

	// Even a single highest-priority segment overflows: hard-truncate its text
	// onto its own block.
	if len(segs) == 0 {
		return strings.Repeat(" ", width)
	}
	seg := segs[0]
	if width == 1 {
		return sbFg(seg.fg, tc) + sbBg(seg.bg, tc) + " " + ansiReset
	}
	body := sbFg(seg.fg, tc) + sbBg(seg.bg, tc) + " " + TruncateToWidth(seg.text, max(0, width-2)) + " " + ansiReset
	return body + strings.Repeat(" ", max(0, width-ui.Width(body)))
}

// segments builds the visible ribbon segments in display order.
func (s statusBar) segments(compact bool) []segment {
	p := s.palette()
	var segs []segment
	if s.cwd != "" {
		segs = append(segs, segment{text: sbDirText(s.cwd), fg: p.dirFg, bg: p.dirBg, priority: prioCwd})
	}
	if s.git.ok && s.git.branch != "" {
		text := sbGlyphBranch + " " + s.git.branch
		if s.git.dirty > 0 {
			text += " " + sbGlyphDirty
		}
		segs = append(segs, segment{text: text, fg: p.gitFg, bg: p.gitBg, priority: prioGit})
	}
	if s.model != "" {
		segs = append(segs, segment{text: sbGlyphModel + " " + s.model, fg: p.modelFg, bg: p.modelBg, priority: prioModel})
	}
	if s.mode != "" {
		fg, bg := p.ctxWarnFg, p.ctxWarnBg
		if s.mode == "goal" {
			fg, bg = p.gitFg, p.gitBg
		}
		segs = append(segs, segment{text: s.mode, fg: fg, bg: bg, priority: prioMode})
	}
	if s.contextPct >= 0 {
		fg, bg := s.contextColors(p)
		text := sbGlyphContext + " " + sbBar(s.contextPct, 8, fg, bg)
		text += fmt.Sprintf(" \x1b[1m%d%%\x1b[22m", s.contextPct)
		if !compact && s.window > 0 && s.tokens > 0 {
			text += fmt.Sprintf(" (%s/%s)", sbCount(int64(s.tokens)), sbCount(int64(s.window)))
		}
		if s.contextPct >= 90 {
			text += " \x1b[1m" + sbGlyphArrow + " /compact\x1b[22m"
		}
		segs = append(segs, segment{text: text, fg: fg, bg: bg, priority: prioCtx})
	}
	return segs
}

func (s statusBar) contextColors(p statusPalette) (fg, bg sbRGB) {
	switch {
	case s.contextPct >= 90:
		return p.ctxCritFg, p.ctxCritBg
	case s.contextPct >= 75:
		return p.ctxWarnFg, p.ctxWarnBg
	default:
		return p.ctxFg, p.ctxBg
	}
}

// sbDirText applies pigo-statusline's "short" dir style: $HOME is already ~,
// and paths deeper than three components collapse the middle to an ellipsis.
func sbDirText(p string) string {
	parts := strings.Split(p, "/")
	if len(parts) <= 3 {
		return p
	}
	return strings.Join([]string{parts[0], sbEllipsis, parts[len(parts)-2], parts[len(parts)-1]}, "/")
}

// sbBar draws pigo-statusline's blocks bar: filled cells in the segment
// foreground, empty cells in a muted mix of the segment background and
// foreground. It uses foreground-only escapes so the segment background holds.
func sbBar(pct, width int, fg, bg sbRGB) string {
	if width <= 0 {
		return ""
	}
	pct = clampInt(pct, 0, 100)
	filled := (pct*width*2 + 100) / 200
	empty := lerpRGB(bg, fg, 0.35)
	tc := sbTrueColor()
	var b strings.Builder
	b.WriteString(sbFg(fg, tc))
	inEmpty := false
	for i := 0; i < width; i++ {
		if i < filled {
			if inEmpty {
				b.WriteString(sbFg(fg, tc))
				inEmpty = false
			}
		} else if !inEmpty {
			b.WriteString(sbFg(empty, tc))
			inEmpty = true
		}
		b.WriteString("▰")
	}
	if inEmpty {
		b.WriteString(sbFg(fg, tc))
	}
	return b.String()
}

func sbCount(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

const (
	ansiReset   = "\x1b[0m"
	ansiBoldOn  = "\x1b[1m"
	ansiBoldOff = "\x1b[22m"
)

func sbBg(c sbRGB, truecolor bool) string {
	if truecolor {
		return fmt.Sprintf("\x1b[48;2;%d;%d;%dm", c.r, c.g, c.b)
	}
	return fmt.Sprintf("\x1b[48;5;%dm", sb256(c))
}

func sbFg(c sbRGB, truecolor bool) string {
	if truecolor {
		return fmt.Sprintf("\x1b[38;2;%d;%d;%dm", c.r, c.g, c.b)
	}
	return fmt.Sprintf("\x1b[38;5;%dm", sb256(c))
}

func sb256(c sbRGB) uint8 {
	to6 := func(v uint8) int {
		if v < 48 {
			return 0
		}
		if v < 115 {
			return 1
		}
		return (int(v) - 35) / 40
	}
	return uint8(16 + 36*to6(c.r) + 6*to6(c.g) + to6(c.b))
}

// sbTrueColor mirrors pigo-statusline's detectTrueColor so both bars pick the
// same color depth for the same terminal.
func sbTrueColor() bool {
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("PIGO_STATUSLINE_COLOR"))); v != "" {
		return v == "truecolor" || v == "24bit"
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("TERM_PROGRAM"))) {
	case "apple_terminal":
		return false
	case "iterm.app", "wezterm", "vscode", "warpterminal", "ghostty", "alacritty", "kitty", "hyper", "tabby", "rio":
		return true
	}
	ct := strings.ToLower(strings.TrimSpace(os.Getenv("COLORTERM")))
	if ct == "truecolor" || ct == "24bit" {
		return true
	}
	term := strings.ToLower(strings.TrimSpace(os.Getenv("TERM")))
	if strings.Contains(term, "truecolor") || strings.Contains(term, "24bit") || strings.Contains(term, "direct") {
		return true
	}
	return !strings.HasSuffix(term, "256color") && term != "dumb"
}

func lerpRGB(a, b sbRGB, t float64) sbRGB {
	return sbRGB{
		r: uint8(float64(a.r) + (float64(b.r)-float64(a.r))*t),
		g: uint8(float64(a.g) + (float64(b.g)-float64(a.g))*t),
		b: uint8(float64(a.b) + (float64(b.b)-float64(a.b))*t),
	}
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func renderRibbon(segs []segment, tc bool) (string, int) {
	var b strings.Builder
	vis := 0
	for i, seg := range segs {
		content := " " + seg.text + " "
		b.WriteString(sbBg(seg.bg, tc))
		b.WriteString(sbFg(seg.fg, tc))
		b.WriteString(content)
		b.WriteString(ansiReset)
		vis += ui.Width(content)
		if i+1 < len(segs) {
			b.WriteString(sbBg(segs[i+1].bg, tc))
			b.WriteString(sbFg(seg.bg, tc))
			b.WriteString(sbSepArrow)
		} else {
			b.WriteString(sbFg(seg.bg, tc))
			b.WriteString(sbSepArrow)
			b.WriteString(ansiReset)
		}
		vis += ui.Width(sbSepArrow)
	}
	return b.String(), vis
}

func dropLowest(segs []segment) []segment {
	if len(segs) == 0 {
		return segs
	}
	lowIdx := 0
	for i, seg := range segs {
		if seg.priority < segs[lowIdx].priority {
			lowIdx = i
		}
	}
	out := make([]segment, 0, len(segs)-1)
	out = append(out, segs[:lowIdx]...)
	out = append(out, segs[lowIdx+1:]...)
	return out
}

// humanizeInt renders n with thousands separators, e.g. 90866 → "90,866".
func humanizeInt(n int) string {
	s := fmt.Sprintf("%d", n)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	for i, r := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// abbreviateHome replaces a leading $HOME in path with "~" so the status bar
// stays compact. It leaves paths outside $HOME untouched and never fails.
func abbreviateHome(path string) string {
	home := homeDir()
	if home == "" || path == "" {
		return path
	}
	if path == home {
		return "~"
	}
	if strings.HasPrefix(path, home+"/") {
		return "~" + strings.TrimPrefix(path, home)
	}
	return path
}

// homeDir returns the user's home directory, or "" when it cannot be
// determined. Kept as a tiny wrapper so abbreviateHome stays testable.
func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return h
}
