package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/glamour"
	"github.com/muesli/termenv"
)

// In tests stdout is not a terminal, so Enabled() is false and RenderMarkdown
// must return the source verbatim — this is the contract that keeps piped
// output, CI logs, and golden tests free of ANSI escapes.
func TestRenderMarkdownRawWhenNotTerminal(t *testing.T) {
	src := "# Heading\n\nSome **bold** text.\n"
	if got := RenderMarkdown(src); got != src {
		t.Fatalf("RenderMarkdown on non-terminal = %q, want raw source unchanged", got)
	}
}

// An empty (or whitespace-only) reply must pass through untouched so the caller
// never prints a stray rendered blank block.
func TestRenderMarkdownEmptyPassthrough(t *testing.T) {
	for _, src := range []string{"", "   ", "\n\t\n"} {
		if got := RenderMarkdown(src); got != src {
			t.Fatalf("RenderMarkdown(%q) = %q, want unchanged", src, got)
		}
	}
}

// Inline code spans should stay colored text without the opaque background
// block (and its padding spaces) that glamour's default palette paints.
func TestMarkdownStyleInlineCodeHasNoBackground(t *testing.T) {
	for _, dark := range []bool{true, false} {
		r, err := glamour.NewTermRenderer(
			glamour.WithStyles(MarkdownStyle(dark)),
			glamour.WithColorProfile(termenv.TrueColor),
			glamour.WithWordWrap(0),
		)
		if err != nil {
			t.Fatalf("dark=%v: NewTermRenderer: %v", dark, err)
		}
		out, err := r.Render("run `/theme` now")
		if err != nil {
			t.Fatalf("dark=%v: Render: %v", dark, err)
		}
		if strings.Contains(out, "48;") {
			t.Fatalf("dark=%v: rendered inline code contains a background escape: %q", dark, out)
		}
		if !strings.Contains(out, "/theme") {
			t.Fatalf("dark=%v: rendered output lost code text: %q", dark, out)
		}
	}
}
