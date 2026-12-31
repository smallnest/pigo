package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// writeUpdateCache seeds the selfupdate cache under a temp PIGO_HOME so the
// banner's cached-latest lookup is deterministic.
func writeUpdateCache(t *testing.T, latest string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PIGO_HOME", dir)
	data, _ := json.Marshal(map[string]any{
		"checked_at": time.Now(),
		"latest":     latest,
	})
	if err := os.WriteFile(filepath.Join(dir, "update-check.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRenderBannerShowsVersion(t *testing.T) {
	t.Setenv("PIGO_HOME", t.TempDir()) // empty cache: no upgrade hint
	out := renderBanner(DefaultTheme(), Options{Version: "v0.3.1"}, "/tmp/proj")
	if !strings.Contains(out, "Version") || !strings.Contains(out, "v0.3.1") {
		t.Errorf("banner missing Version row: %q", out)
	}
	if strings.Contains(out, "Run pigo update to upgrade") {
		t.Error("banner should not show upgrade hint with empty cache")
	}
}

// TestRenderBannerBrandMark verifies the splash paints the ASCII jet mark
// instead of the retired single-cell 𝛑 glyph or the block π that replaced it.
func TestRenderBannerBrandMark(t *testing.T) {
	t.Setenv("PIGO_HOME", t.TempDir())
	out := ansi.Strip(renderBanner(DefaultTheme(), Options{Version: "dev"}, "/tmp/proj"))
	for _, want := range []string{"/<>\\", "/ /\\  /\\ \\"} {
		if !strings.Contains(out, want) {
			t.Errorf("banner missing the ASCII jet mark %q:\n%s", want, out)
		}
	}
	for _, gone := range []string{"𝛑", "████████████████"} {
		if strings.Contains(out, gone) {
			t.Errorf("banner still renders the retired %q logo:\n%s", gone, out)
		}
	}
}

// TestLogoRowsShape pins the geometry of the brand mark: a seven-row jet whose
// nose is centered over a widening fuselage, with the cockpit and intake glyphs
// the accent color lights.
func TestLogoRowsShape(t *testing.T) {
	if len(logoRows) != len(logoRampDark) || len(logoRows) != len(logoRampLight) {
		t.Fatalf("logoRows has %d rows, but the ramps have %d and %d shades",
			len(logoRows), len(logoRampDark), len(logoRampLight))
	}
	checks := []struct {
		y, col int
		want   rune
		what   string
	}{
		{0, 12, '/', "the left slope of the nose"},
		{0, 13, '\\', "the right slope of the nose"},
		{1, 12, '<', "the left cockpit glass"},
		{1, 13, '>', "the right cockpit glass"},
		{2, 11, '=', "the left intake band"},
		{2, 14, '=', "the right intake band"},
		{4, 8, '/', "the left wing edge"},
		{6, 7, '\\', "the left tail fin"},
		{6, 18, '/', "the right tail fin"},
	}
	for _, c := range checks {
		row := []rune(logoRows[c.y])
		if c.col >= len(row) {
			t.Errorf("row %d is only %d columns wide, want at least %d for %s", c.y, len(row), c.col+1, c.what)
			continue
		}
		if row[c.col] != c.want {
			t.Errorf("(%d,%d) is %q, want %q for %s", c.y, c.col, row[c.col], c.want, c.what)
		}
	}
	// Every cell is either blank or a glyph of the mark, so nothing unexpected
	// slips into the splash unnoticed.
	for y, row := range logoRows {
		for _, r := range row {
			if r == ' ' || strings.ContainsRune("/\\<>=", r) {
				continue
			}
			t.Fatalf("logoRows[%d] uses %q, which is not part of the mark", y, r)
		}
	}
}

// TestLogoRampFollowsTheme checks the mark swaps its shading with the terminal
// family, so a sky-blue nose never lands on a sky-blue background.
func TestLogoRampFollowsTheme(t *testing.T) {
	if len(logoRampDark) == 0 || logoRampDark[0] == logoRampLight[0] {
		t.Fatal("both terminal families paint the mark with the same ramp")
	}
	dark, light := DefaultTheme(), DefaultTheme()
	dark.Dark, light.Dark = true, false
	if renderLogo(dark) == renderLogo(light) {
		t.Error("the mark should not paint identically on light and dark terminals")
	}
}

// TestRenderLogoCells checks the mark keeps one cell per glyph, one text line
// per row, and leaves the empty column left of the nose blank.
func TestRenderLogoCells(t *testing.T) {
	lines := strings.Split(ansi.Strip(renderLogo(DefaultTheme())), "\n")
	if len(lines) != len(logoRows) {
		t.Fatalf("logo has %d text lines, want %d", len(lines), len(logoRows))
	}
	for i, line := range lines {
		if got, want := utf8.RuneCountInString(line), utf8.RuneCountInString(logoRows[i]); got != want {
			t.Errorf("logo line %d is %d cells wide, want %d", i, got, want)
		}
	}
	if r := []rune(lines[0])[0]; r != ' ' {
		t.Errorf("logo top-left cell is %q, want a blank cell", r)
	}
}

func TestRenderBannerDevNoHint(t *testing.T) {
	writeUpdateCache(t, "v9.9.9") // even with a newer tag cached...
	out := renderBanner(DefaultTheme(), Options{Version: "dev"}, "/tmp/proj")
	if !strings.Contains(out, "dev") {
		t.Errorf("banner should show dev version: %q", out)
	}
	if strings.Contains(out, "Run pigo update to upgrade") {
		t.Error("dev build must not show an upgrade hint")
	}
}

func TestRenderBannerUpgradeHint(t *testing.T) {
	writeUpdateCache(t, "v0.4.0")
	out := renderBanner(DefaultTheme(), Options{Version: "v0.3.1"}, "/tmp/proj")
	if !strings.Contains(out, "v0.4.0") {
		t.Errorf("banner should highlight newer version v0.4.0: %q", out)
	}
	if !strings.Contains(out, "Run pigo update to upgrade") {
		t.Errorf("banner should show upgrade hint: %q", out)
	}
}

func TestRenderBannerUpToDate(t *testing.T) {
	writeUpdateCache(t, "v0.3.1")
	out := renderBanner(DefaultTheme(), Options{Version: "v0.3.1"}, "/tmp/proj")
	if strings.Contains(out, "Run pigo update to upgrade") {
		t.Error("up-to-date build must not show an upgrade hint")
	}
}

// TestRenderBannerProtocolLabel verifies the Protocol row shows the concrete
// OpenAI wire variant: a bare "openai" is surfaced as "openai/chat" (explicit
// Chat Completions), "openai/resp_api" passes through, and an unset protocol
// falls back to the em dash rather than showing an empty row.
func TestRenderBannerProtocolLabel(t *testing.T) {
	cases := []struct {
		protocol string
		want     string
	}{
		{"openai", "openai/chat"},
		{"openai/chat", "openai/chat"},
		{"openai/resp_api", "openai/resp_api"},
		{"anthropic", "anthropic"},
		{"", "—"},
	}
	for _, c := range cases {
		t.Setenv("PIGO_HOME", t.TempDir())
		out := renderBanner(DefaultTheme(), Options{Version: "dev", Protocol: c.protocol}, "/tmp/proj")
		if !strings.Contains(out, c.want) {
			t.Errorf("protocol %q: banner should show %q, got: %q", c.protocol, c.want, out)
		}
	}
}
