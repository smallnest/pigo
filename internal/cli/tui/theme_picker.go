package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// themePicker is the modal interactive theme chooser opened by /theme, modeled
// on Claude Code's theme command. Arrow keys move the highlight and preview the
// highlighted theme live; Enter confirms and persists it; Esc restores the
// theme that was active before the picker opened. Ctrl+T toggles syntax colors
// in the preview sample.
type themePicker struct {
	active   bool
	selected int
	original string
	syntax   bool
}

func newThemePicker(current string) themePicker {
	selected := 0
	for i, opt := range builtinThemeOptions {
		if opt.ID == current {
			selected = i
			break
		}
	}
	return themePicker{
		active:   true,
		selected: selected,
		original: current,
		syntax:   true,
	}
}

func (p themePicker) currentID() string {
	if p.selected < 0 || p.selected >= len(builtinThemeOptions) {
		return "auto"
	}
	return builtinThemeOptions[p.selected].ID
}

// handleThemePickerKey processes keys while the picker modal is open. Every
// key is consumed so typing cannot leak into the hidden composer.
func (m Model) handleThemePickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up":
		m.moveThemePicker(-1)
	case "down":
		m.moveThemePicker(1)
	case "enter":
		return m.confirmThemePicker()
	case "esc", "ctrl+c":
		return m.cancelThemePicker()
	case "ctrl+t":
		m.picker.syntax = !m.picker.syntax
	}
	return m, nil
}

// moveThemePicker moves the highlight by delta (wrapping) and live-previews the
// newly selected theme across the whole TUI.
func (m *Model) moveThemePicker(delta int) {
	n := len(builtinThemeOptions)
	if n == 0 {
		return
	}
	m.picker.selected = (m.picker.selected + delta + n) % n
	if th, ok := LookupTheme(m.picker.currentID(), m.terminalDark); ok {
		m.applyTheme(th)
	}
}

func (m Model) confirmThemePicker() (tea.Model, tea.Cmd) {
	if !m.picker.active {
		return m, nil
	}
	id := m.picker.currentID()
	m.picker.active = false
	if th, ok := LookupTheme(id, m.terminalDark); ok {
		m.applyTheme(th)
	}
	if err := m.saveTheme(id); err != nil {
		m.transcript.addSystem(fmt.Sprintf("theme set to %s (not saved: %v)", id, err))
	}
	m.relayout()
	return m, nil
}

func (m Model) cancelThemePicker() (tea.Model, tea.Cmd) {
	if !m.picker.active {
		return m, nil
	}
	original := m.picker.original
	m.picker.active = false
	if th, ok := LookupTheme(original, m.terminalDark); ok {
		m.applyTheme(th)
	}
	m.relayout()
	return m, nil
}

// renderThemePickerContent fills the whole screen with the picker, hiding the
// transcript, composer and status bar while it is open.
func (m Model) renderThemePickerContent() string {
	width := m.width
	if width <= 0 {
		width = 80
	}
	height := m.height
	if height <= 0 {
		height = 24
	}
	lines := m.picker.view(m.theme, width)
	if len(lines) > height {
		lines = lines[:height]
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

// view renders the picker panel: title, option list, dashed separators, a
// syntax-colored diff preview and the syntax-theme footer.
func (p themePicker) view(theme Theme, width int) []string {
	const base = "  "
	sepWidth := width - 4
	if sepWidth < 0 {
		sepWidth = 0
	}
	title := theme.User.Bold(true)
	subtitle := theme.ToolBody
	normal := theme.Assistant
	accent := theme.Accent.Bold(true)
	sep := theme.ToolBody.Render(strings.Repeat("─", sepWidth))

	lines := []string{
		base + title.Render("Theme"),
		base + subtitle.Render("Choose the text style that looks best with your terminal"),
		"",
	}
	for i, opt := range builtinThemeOptions {
		cursor := "  "
		label := normal.Render(opt.Label)
		if i == p.selected {
			cursor = accent.Render("❯ ")
			label = accent.Render(opt.Label)
		}
		check := "  "
		if opt.ID == theme.Name {
			check = theme.Success.Render("✓ ")
		}
		lines = append(lines, base+cursor+check+label)
	}
	lines = append(lines, "", base+sep, "")

	for _, pl := range themePreviewLines(theme, p.syntax) {
		lines = append(lines, base+"  "+pl)
	}

	lines = append(lines, "", base+sep, "")
	footer := "Syntax theme: ansi (ctrl+t to disable)"
	if !p.syntax {
		footer = "Syntax theme: plain (ctrl+t to enable)"
	}
	lines = append(lines, base+subtitle.Render(footer))
	return lines
}

// themePreviewLines builds the diff/syntax preview shown under the option list,
// using the active theme's colors.
func themePreviewLines(theme Theme, syntax bool) []string {
	plain := func(s string) string {
		if !syntax {
			return s
		}
		return theme.Assistant.Render(s)
	}
	keyword := func(s string) string {
		if !syntax {
			return s
		}
		return theme.Accent.Bold(true).Render(s)
	}
	fn := func(s string) string {
		if !syntax {
			return s
		}
		return theme.Warn.Render(s)
	}
	strDel := func(s string) string {
		if !syntax {
			return s
		}
		return theme.DiffDel.Render(s)
	}
	strAdd := func(s string) string {
		if !syntax {
			return s
		}
		return theme.DiffAdd.Render(s)
	}
	plainNo := func(n string) string { return theme.System.Render(n) }
	delNo := func(n string) string { return theme.DiffDel.Render(n) }
	addNo := func(n string) string { return theme.DiffAdd.Render(n) }

	line1 := plainNo("1") + "  " + keyword("function") + " " + fn("greet") + plain("() {")
	line2Del := delNo("2") + " " + theme.DiffDel.Render("-") + " " +
		plain("console.") + fn("log") + plain("(") + strDel(`"Hello, World!"`) + plain(");")
	line2Add := addNo("2") + " " + theme.DiffAdd.Render("+") + " " +
		plain("console.") + fn("log") + plain("(") + strAdd(`"Hello, Claude!"`) + plain(");")
	line3 := plainNo("3") + "  " + plain("}")
	return []string{line1, line2Del, line2Add, line3}
}
