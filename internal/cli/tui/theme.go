package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/mattn/go-runewidth"

	"github.com/smallnest/pigo/internal/cli/ui"
)

// Theme bundles the lipgloss styles for every visual element the TUI paints so
// the transcript, tool cards and status bar share one palette instead of each
// call site hand-rolling colors (see tasks/spec-tui-agent.md Sections 2.2, 5.1).
// The reference palette is: success green, error/warn red & yellow, file/accent
// blue, and gray for secondary chrome. Styles are plain value types, so a Theme
// is cheap to copy and safe to pass by value.
type Theme struct {
	// Name is the selected theme identifier: auto, dark, light,
	// dark-colorblind, light-colorblind, dark-ansi or light-ansi.
	Name string
	// Dark reports whether the palette is designed for a dark terminal and
	// selects glamour's matching Markdown style.
	Dark bool
	// User styles the human's turns in the transcript.
	User lipgloss.Style
	// Assistant styles the model's turns in the transcript.
	Assistant lipgloss.Style
	// System styles system / meta notices (secondary gray).
	System lipgloss.Style
	// ToolHeader styles the title line of a tool invocation card.
	ToolHeader lipgloss.Style
	// ToolBody styles the body/output region of a tool card.
	ToolBody lipgloss.Style
	// Section styles the small labelled sub-sections inside a tool card
	// (Input / Response / Diff).
	Section lipgloss.Style
	// StatusBar styles the persistent bottom status bar.
	StatusBar lipgloss.Style
	// Accent styles file names and other highlighted tokens (blue).
	Accent lipgloss.Style
	// Error styles failure messages (red).
	Error lipgloss.Style
	// Warn styles warnings (yellow).
	Warn lipgloss.Style
	// Success styles successful outcomes (green).
	Success lipgloss.Style
	// ScrollThumb styles the transcript scrollbar thumb (medium gray block).
	ScrollThumb lipgloss.Style
	// ScrollTrack styles the transcript scrollbar track (dim shaded column).
	ScrollTrack lipgloss.Style
	// Spinner styles the animated "working" indicator glyph + verb (warm coral).
	Spinner lipgloss.Style
	// DiffAdd styles added lines in a rendered diff (green).
	DiffAdd lipgloss.Style
	// DiffDel styles removed lines in a rendered diff (red).
	DiffDel lipgloss.Style
	// DiffHunk styles @@ hunk markers in a rendered diff (cyan).
	DiffHunk lipgloss.Style
	// DiffCtx styles unchanged context lines and file headers in a rendered
	// diff (dim gray).
	DiffCtx lipgloss.Style

	// status is the powerline ribbon palette used by the status bar.
	status statusPalette
	// colors keeps the raw ANSI palette for components (composer border, etc.)
	// that build their own lipgloss styles instead of using a prebuilt field.
	colors themePalette
}

// Palette color numbers use the ANSI 256-color cube so the theme renders
// consistently across terminals without depending on true-color support.
const (
	colorSuccess  = "42"  // green
	colorError    = "196" // red
	colorWarn     = "214" // yellow/amber
	colorAccent   = "39"  // blue (file names, highlights)
	colorGray     = "245" // secondary / muted text
	colorScroll   = "250" // scrollbar thumb (bright gray pill, clearly visible)
	colorTrack    = "240" // scrollbar groove (dim gray, visible but recessive)
	colorUser     = "15"  // bright white
	colorAssist   = "252" // near-white
	colorStatus   = "62"  // status bar background (violet)
	colorSpinner  = "173" // spinner glyph/verb (warm coral, matches Claude Code)
	colorDiffMeta = "37"  // diff @@ hunk markers (cyan, git convention)
)

// themePalette is the raw palette a Theme is built from. All style colors are
// ANSI 256-color numbers; the status ribbon uses theme-specific RGB segments so
// each built-in theme keeps the bar readable on its intended background.
type themePalette struct {
	name      string
	dark      bool
	success   string
	err       string
	warn      string
	accent    string
	gray      string
	scroll    string
	track     string
	user      string
	assist    string
	statusBg  string
	spinner   string
	diffMeta  string
	statusBar statusPalette
}

// themeOption is the user-facing entry shown in the interactive /theme picker.
type themeOption struct {
	ID    string
	Label string
}

// builtinThemeOptions lists the built-in theme choices in picker display order,
// mirroring Claude Code's theme command.
var builtinThemeOptions = []themeOption{
	{ID: "auto", Label: "Auto (match terminal)"},
	{ID: "dark", Label: "Dark mode"},
	{ID: "light", Label: "Light mode"},
	{ID: "dark-colorblind", Label: "Dark mode (colorblind-friendly)"},
	{ID: "light-colorblind", Label: "Light mode (colorblind-friendly)"},
	{ID: "dark-ansi", Label: "Dark mode (ANSI colors only)"},
	{ID: "light-ansi", Label: "Light mode (ANSI colors only)"},
}

// themeAliases maps earlier config values onto the current option IDs.
var themeAliases = map[string]string{
	"":              "auto",
	"default":       "dark",
	"high-contrast": "dark-ansi",
}

var defaultStatusPalette = statusPalette{
	dirBg: rgb(0x8b, 0x45, 0x13), dirFg: rgb(0xff, 0xff, 0xff),
	gitBg: rgb(0x40, 0x40, 0x40), gitFg: rgb(0xff, 0xff, 0xff),
	modelBg: rgb(0x2d, 0x2d, 0x2d), modelFg: rgb(0xff, 0xff, 0xff),
	ctxBg: rgb(0x4a, 0x55, 0x68), ctxFg: rgb(0xcb, 0xd5, 0xe0),
	ctxWarnBg: rgb(0x92, 0x40, 0x0e), ctxWarnFg: rgb(0xfb, 0xbf, 0x24),
	ctxCritBg: rgb(0x99, 0x1b, 0x1b), ctxCritFg: rgb(0xfc, 0xa5, 0xa5),
}

var darkStatusPalette = statusPalette{
	dirBg: rgb(0x1e, 0x3a, 0x5f), dirFg: rgb(0xff, 0xff, 0xff),
	gitBg: rgb(0x37, 0x41, 0x51), gitFg: rgb(0xff, 0xff, 0xff),
	modelBg: rgb(0x1f, 0x29, 0x37), modelFg: rgb(0xff, 0xff, 0xff),
	ctxBg: rgb(0x33, 0x41, 0x55), ctxFg: rgb(0xe2, 0xe8, 0xf0),
	ctxWarnBg: rgb(0x92, 0x40, 0x0e), ctxWarnFg: rgb(0xfb, 0xbf, 0x24),
	ctxCritBg: rgb(0x99, 0x1b, 0x1b), ctxCritFg: rgb(0xfc, 0xa5, 0xa5),
}

var lightStatusPalette = statusPalette{
	dirBg: rgb(0x60, 0xa5, 0xfa), dirFg: rgb(0x0f, 0x17, 0x2a),
	gitBg: rgb(0xd1, 0xd5, 0xdb), gitFg: rgb(0x11, 0x18, 0x27),
	modelBg: rgb(0xe5, 0xe7, 0xeb), modelFg: rgb(0x11, 0x18, 0x27),
	ctxBg: rgb(0xcb, 0xd5, 0xe1), ctxFg: rgb(0x1e, 0x29, 0x3b),
	ctxWarnBg: rgb(0xfd, 0xe6, 0x8a), ctxWarnFg: rgb(0x78, 0x35, 0x0f),
	ctxCritBg: rgb(0xfe, 0xca, 0xca), ctxCritFg: rgb(0x7f, 0x1d, 0x1d),
}

var colorblindDarkStatusPalette = statusPalette{
	dirBg: rgb(0x1d, 0x4e, 0xd8), dirFg: rgb(0xff, 0xff, 0xff),
	gitBg: rgb(0x37, 0x41, 0x51), gitFg: rgb(0xff, 0xff, 0xff),
	modelBg: rgb(0x1f, 0x29, 0x37), modelFg: rgb(0xff, 0xff, 0xff),
	ctxBg: rgb(0x1e, 0x40, 0xaf), ctxFg: rgb(0xdb, 0xea, 0xfe),
	ctxWarnBg: rgb(0x9a, 0x34, 0x12), ctxWarnFg: rgb(0xff, 0xed, 0xd5),
	ctxCritBg: rgb(0x9f, 0x12, 0x39), ctxCritFg: rgb(0xff, 0xe4, 0xe6),
}

var colorblindLightStatusPalette = statusPalette{
	dirBg: rgb(0x93, 0xc5, 0xfd), dirFg: rgb(0x0f, 0x17, 0x2a),
	gitBg: rgb(0xd1, 0xd5, 0xdb), gitFg: rgb(0x11, 0x18, 0x27),
	modelBg: rgb(0xe5, 0xe7, 0xeb), modelFg: rgb(0x11, 0x18, 0x27),
	ctxBg: rgb(0xbf, 0xdb, 0xfe), ctxFg: rgb(0x1e, 0x3a, 0x8a),
	ctxWarnBg: rgb(0xfe, 0xd7, 0xaa), ctxWarnFg: rgb(0x7c, 0x2d, 0x12),
	ctxCritBg: rgb(0xfe, 0xca, 0xca), ctxCritFg: rgb(0x7f, 0x1d, 0x1d),
}

var builtinThemes = map[string]themePalette{
	"dark": {
		name: "dark", dark: true,
		success: colorSuccess, err: colorError, warn: colorWarn, accent: colorAccent,
		gray: colorGray, scroll: colorScroll, track: colorTrack, user: colorUser,
		assist: colorAssist, statusBg: colorStatus, spinner: colorSpinner,
		diffMeta: colorDiffMeta, statusBar: defaultStatusPalette,
	},
	"light": {
		name: "light", dark: false,
		success: "28", err: "160", warn: "130", accent: "27", gray: "240",
		scroll: "242", track: "252", user: "234", assist: "235", statusBg: "24",
		spinner: "130", diffMeta: "30", statusBar: lightStatusPalette,
	},
	"dark-colorblind": {
		name: "dark-colorblind", dark: true,
		success: "39", err: "208", warn: "220", accent: "45", gray: "246",
		scroll: "252", track: "238", user: "231", assist: "255", statusBg: "24",
		spinner: "214", diffMeta: "44", statusBar: colorblindDarkStatusPalette,
	},
	"light-colorblind": {
		name: "light-colorblind", dark: false,
		success: "25", err: "166", warn: "136", accent: "31", gray: "240",
		scroll: "242", track: "252", user: "234", assist: "235", statusBg: "24",
		spinner: "166", diffMeta: "30", statusBar: colorblindLightStatusPalette,
	},
	"dark-ansi": {
		name: "dark-ansi", dark: true,
		success: "10", err: "9", warn: "11", accent: "12", gray: "8",
		scroll: "15", track: "8", user: "15", assist: "15", statusBg: "4",
		spinner: "11", diffMeta: "14", statusBar: darkStatusPalette,
	},
	"light-ansi": {
		name: "light-ansi", dark: false,
		success: "2", err: "1", warn: "3", accent: "4", gray: "8",
		scroll: "0", track: "7", user: "0", assist: "0", statusBg: "4",
		spinner: "3", diffMeta: "6", statusBar: lightStatusPalette,
	},
}

// ThemeNames returns the built-in theme option IDs in display order.
func ThemeNames() []string {
	out := make([]string, len(builtinThemeOptions))
	for i, opt := range builtinThemeOptions {
		out[i] = opt.ID
	}
	return out
}

// LookupTheme resolves a built-in theme by name (case-insensitive), resolving
// "auto" against the terminal's background. ok is false for an unknown name.
func LookupTheme(name string, terminalDark bool) (Theme, bool) {
	id := strings.ToLower(strings.TrimSpace(name))
	if alias, ok := themeAliases[id]; ok {
		id = alias
	}
	if id == "auto" {
		base := "light"
		if terminalDark {
			base = "dark"
		}
		p := builtinThemes[base]
		p.name = "auto"
		p.dark = terminalDark
		return themeFromPalette(p), true
	}
	p, ok := builtinThemes[id]
	if !ok {
		return Theme{}, false
	}
	return themeFromPalette(p), true
}

// ResolveTheme returns the named built-in theme, falling back to auto when
// name is unrecognized.
func ResolveTheme(name string, terminalDark bool) Theme {
	if th, ok := LookupTheme(name, terminalDark); ok {
		return th
	}
	th, _ := LookupTheme("auto", terminalDark)
	return th
}

func themeFromPalette(p themePalette) Theme {
	return Theme{
		Name: p.name,
		Dark: p.dark,
		User: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.user)).
			Bold(true),
		Assistant: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.assist)),
		System: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.gray)).
			Italic(true),
		ToolHeader: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.accent)).
			Bold(true),
		ToolBody: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.gray)),
		Section: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.gray)).
			Bold(true),
		StatusBar: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.user)).
			Background(lipgloss.Color(p.statusBg)),
		Accent: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.accent)),
		Error: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.err)).
			Bold(true),
		Warn: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.warn)),
		Success: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.success)),
		ScrollThumb: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.scroll)),
		ScrollTrack: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.track)),
		Spinner: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.spinner)).
			Bold(true),
		DiffAdd: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.success)),
		DiffDel: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.err)),
		DiffHunk: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.diffMeta)),
		DiffCtx: lipgloss.NewStyle().
			Foreground(lipgloss.Color(p.gray)),
		status: p.statusBar,
		colors: p,
	}
}

// DefaultTheme returns the dark built-in palette (success green, error/warn red
// & yellow, file/accent blue, gray for secondary chrome). It performs no I/O
// and never panics, so callers can construct it eagerly at startup.
func DefaultTheme() Theme {
	return themeFromPalette(builtinThemes["dark"])
}

// ellipsis is the single rune appended to truncated strings. It is itself a
// single display column, so it is cheap to reserve room for.
const ellipsis = "…"

// WrapToWidth wraps s to at most width display columns per line, measuring width
// by terminal cells (CJK and emoji count as two) via ui.Width rather than byte
// length. It never splits inside a multi-byte rune or a double-width character:
// a rune that would overflow the current line starts a new line instead. Any
// existing newlines in s are preserved as hard breaks. A non-positive width is
// treated as "no wrapping" and s is returned unchanged.
func WrapToWidth(s string, width int) string {
	if width <= 0 {
		return s
	}

	var out strings.Builder
	lines := strings.Split(s, "\n")
	for li, line := range lines {
		if li > 0 {
			out.WriteByte('\n')
		}
		wrapLine(&out, line, width)
	}
	return out.String()
}

// wrapLine wraps a single newline-free line into out, breaking on rune
// boundaries so no double-width rune is ever cut in half.
func wrapLine(out *strings.Builder, line string, width int) {
	cur := 0 // display width accumulated on the current output line
	first := true
	for _, r := range line {
		rw := runewidth.RuneWidth(r)
		if !first && cur+rw > width {
			out.WriteByte('\n')
			cur = 0
		}
		out.WriteRune(r)
		cur += rw
		first = false
	}
}

// TruncateToWidth returns s clipped to at most width display columns, appending
// an ellipsis "…" when it removes content. Width is measured in terminal cells
// (CJK and emoji count as two) via ui.Width, and truncation happens on rune
// boundaries so a double-width character is never sliced. The returned string's
// display width is guaranteed to be <= width. A non-positive width yields the
// empty string.
func TruncateToWidth(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if ui.Width(s) <= width {
		return s
	}

	// Reserve room for the ellipsis. If width is too small to even hold the
	// ellipsis plus one column, fall back to fitting bare runes into width.
	budget := width - ui.Width(ellipsis)
	if budget <= 0 {
		return fitRunes(s, width)
	}

	var b strings.Builder
	used := 0
	for _, r := range s {
		rw := ui.Width(string(r))
		if used+rw > budget {
			break
		}
		b.WriteRune(r)
		used += rw
	}
	b.WriteString(ellipsis)
	return b.String()
}

// fitRunes packs as many leading runes of s as fit within width columns without
// any ellipsis, breaking on rune boundaries.
func fitRunes(s string, width int) string {
	var b strings.Builder
	used := 0
	for _, r := range s {
		rw := ui.Width(string(r))
		if used+rw > width {
			break
		}
		b.WriteRune(r)
		used += rw
	}
	return b.String()
}
