package tui

import (
	"fmt"
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/selfupdate"
)

// This file builds the startup splash shown at the top of the transcript: the
// pigo logo with the session's basic configuration (model, provider, protocol,
// thinking effort, directory) laid out beside it. It is seeded once by
// withSession so it scrolls up as the conversation grows, like a shell's login
// banner.

// logoRows is the pigo startup mark: a jet climbing, drawn as ASCII so its
// outline stays crisp in any terminal font and floats on the terminal
// background instead of sitting inside a filled tile. renderLogo shades the
// seven rows so the same outline reads as a colored aircraft.
var logoRows = []string{
	"            /\\",
	"           /<>\\",
	"          /=  =\\",
	"         /      \\",
	"        / /\\  /\\ \\",
	"       / /  \\/  \\ \\",
	"       \\/   /\\   \\/",
}

// logoRampDark and logoRampLight shade the mark from its nose down to its
// tail, an azure-to-violet sweep that lands on the wordmark's brand violet.
// The light variant steps the same sweep a few shades deeper so a plane
// painted on a bright terminal keeps its contrast.
var (
	logoRampDark  = []string{"#7fd4ff", "#5cb0ff", "#5c92ff", "#6f7bff", "#8a70ff", "#a184ff", "#b79cff"}
	logoRampLight = []string{"#0b7ea8", "#0d63c9", "#3b4fe0", "#5741d6", "#6d3fd4", "#7c3aed", "#8b5cf6"}
)

// logoAccentDark and logoAccentLight light the cockpit glass (< >) and the
// intake bands (=) with a warm tone so the small window and the vents stand
// out from the cool fuselage.
const (
	logoAccentDark  = "#ffd98a"
	logoAccentLight = "#b45309"
)

// renderLogo paints logoRows one glyph per cell, keeping each row's column
// layout intact and shading it from the theme's ramp. Blank cells stay spaces,
// so the jet floats on whatever background the terminal already has.
func renderLogo(theme Theme) string {
	var out strings.Builder
	for y, row := range logoRows {
		if y > 0 {
			out.WriteByte('\n')
		}
		for _, r := range row {
			c, ok := logoColor(r, y, theme)
			if !ok {
				out.WriteByte(' ')
				continue
			}
			out.WriteString(lipgloss.NewStyle().Bold(true).Foreground(c).Render(string(r)))
		}
	}
	return out.String()
}

// logoColor resolves one rune of logoRows into a paintable color: the cockpit
// and intake glyphs take the theme's accent, every other stroke takes its row's
// shade from the theme's ramp. The second result is false for spaces, which
// paint nothing at all.
func logoColor(r rune, row int, theme Theme) (color.Color, bool) {
	if r == ' ' {
		return lipgloss.NoColor{}, false
	}
	ramp, accent := logoRampDark, logoAccentDark
	if !theme.Dark {
		ramp, accent = logoRampLight, logoAccentLight
	}
	if r == '<' || r == '>' || r == '=' {
		return lipgloss.Color(accent), true
	}
	return lipgloss.Color(ramp[row%len(ramp)]), true
}

// wordmarkRamp is the brand violet the "pigo" title is shaded with, left to
// right. The rest of the panel keeps the Theme's palette; only the lockup that
// pairs with the mark above it is painted in brand colors, so the splash reads
// as one logo instead of a mark next to unrelated chrome.
var wordmarkRamp = []string{"#6f4dff", "#7c5cff", "#8f6fff", "#a280ff"}

// renderWordmark paints the "pigo" title through wordmarkRamp.
func renderWordmark() string {
	var out strings.Builder
	for i, r := range "pigo" {
		c := wordmarkRamp[i%len(wordmarkRamp)]
		out.WriteString(lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(c)).Render(string(r)))
	}
	return out.String()
}

// renderBanner paints the pigo mark and joins it with a config panel showing the
// session basics. Its only I/O is a single cheap read of the local update-check
// cache (no network here, via CachedLatest); it never panics, so it is safe to
// build eagerly at startup.
func renderBanner(theme Theme, opts Options, cwd string) string {
	label := theme.ToolBody
	value := theme.User

	rows := [][2]string{
		{"Version", firstNonEmpty(opts.Version, "dev")},
		{"Model", firstNonEmpty(opts.Model, "—")},
		{"Provider", firstNonEmpty(opts.ProviderName, "—")},
		{"Protocol", firstNonEmpty(provider.ProtocolLabel(opts.Protocol), "—")},
		{"Thinking", firstNonEmpty(string(opts.ThinkingLevel), "off")},
		{"Directory", firstNonEmpty(cwd, "—")},
	}

	// When the cached latest-release check says a newer version exists, append a
	// highlighted "-> vX.Y.Z" and an upgrade hint to the Version row. The check is
	// read from the local cache only (no network here); a background refresh keeps
	// it current for the next launch. dev/unparseable versions never trigger this.
	upgradeHint := ""
	if latest, _ := selfupdate.CachedLatest(); latest != "" {
		if avail, comparable := selfupdate.UpdateAvailable(opts.Version, latest); comparable && avail {
			newVer := theme.Warn.Bold(true).Render(latest)
			rows[0][1] = rows[0][1] + "  →  " + newVer
			upgradeHint = label.Render(strings.Repeat(" ", 11)) +
				theme.Warn.Render("Run pigo update to upgrade")
		}
	}

	var info strings.Builder
	info.WriteString(renderWordmark() + "  " + theme.System.Render("Terminal AI coding agent") + "\n\n")
	for i, r := range rows {
		if i > 0 {
			info.WriteByte('\n')
		}
		info.WriteString(label.Render(fmt.Sprintf("%-10s ", r[0])) + value.Render(r[1]))
	}
	if upgradeHint != "" {
		info.WriteString("\n" + upgradeHint)
	}

	return lipgloss.JoinHorizontal(lipgloss.Center, renderLogo(theme), "   ", info.String())
}

// firstNonEmpty returns s when it is non-empty, otherwise the fallback.
func firstNonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
