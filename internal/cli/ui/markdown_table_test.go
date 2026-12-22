package ui

import (
	"regexp"
	"strings"
	"testing"
)

var testANSI = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripTestANSI(s string) string { return testANSI.ReplaceAllString(s, "") }

func fakeRender(src string) (string, error) {
	return "\n" + src + "\n", nil
}

func TestRenderMarkdownDocumentFullTableBorders(t *testing.T) {
	src := "before\n\n| 项 | 现状 |\n| --- | --- |\n| 本地仓库 | `master` |\n| 主题系统 | DefaultTheme |\n\nafter"
	out, err := RenderMarkdownDocument(src, 80, true, fakeRender)
	if err != nil {
		t.Fatal(err)
	}
	plain := stripTestANSI(out)
	for _, want := range []string{"before", "after", "本地仓库", "master", "主题系统", "DefaultTheme"} {
		if !strings.Contains(plain, want) {
			t.Errorf("output missing %q:\n%s", want, plain)
		}
	}
	// Full box: top, header divider, row divider, bottom.
	for _, want := range []string{"┌", "┬", "┐", "├", "┼", "┤", "└", "┴", "┘"} {
		if !strings.Contains(plain, want) {
			t.Errorf("table output missing border glyph %q:\n%s", want, plain)
		}
	}
	lines := strings.Split(plain, "\n")
	borderLines := 0
	rowLines := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "┌") || strings.HasPrefix(trimmed, "├") || strings.HasPrefix(trimmed, "└") {
			borderLines++
		}
		if strings.HasPrefix(trimmed, "│") {
			rowLines++
			if !strings.HasSuffix(trimmed, "│") {
				t.Errorf("row line missing right border: %q", line)
			}
		}
	}
	// 2 header/body rows (header + 2 body = 3 row lines) and 4 border lines
	// (top, header divider, row divider, bottom).
	if rowLines != 3 {
		t.Errorf("row line count = %d, want 3:\n%s", rowLines, plain)
	}
	if borderLines != 4 {
		t.Errorf("border line count = %d, want 4:\n%s", borderLines, plain)
	}
	// Inline code in a cell should still be styled with ANSI escapes.
	if !strings.Contains(out, "\x1b[") {
		t.Errorf("table cells lost ANSI styling: %q", out)
	}
}

func TestRenderMarkdownDocumentNoTableDelegatesVerbatim(t *testing.T) {
	src := "# Title\n\nplain **text**\n"
	calls := 0
	var got string
	out, err := RenderMarkdownDocument(src, 80, true, func(s string) (string, error) {
		calls++
		got = s
		return "\n" + s + "\n", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || got != src {
		t.Fatalf("render calls=%d srcPassed=%q, want one call with original source", calls, got)
	}
	if strings.Contains(out, "┌") {
		t.Errorf("non-table output should not contain table borders: %q", out)
	}
}

func TestRenderMarkdownDocumentIgnoresTableInFence(t *testing.T) {
	src := "```\n| A | B |\n| --- | --- |\n| 1 | 2 |\n```\n"
	out, err := RenderMarkdownDocument(src, 80, true, fakeRender)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "┌") || strings.Contains(out, "└") {
		t.Errorf("table-like content inside a code fence was rendered as a table:\n%s", out)
	}
}

func TestRenderMarkdownDocumentWrapsTableToWidth(t *testing.T) {
	src := "| 项 | 现状 |\n| --- | --- |\n| 本地仓库 | master 在 91f94e0，但 origin/master 已到 c02cc9d |\n| 主题系统 | 只有一套写死的 DefaultTheme |\n"
	const width = 34
	out, err := RenderMarkdownDocument(src, width, true, fakeRender)
	if err != nil {
		t.Fatal(err)
	}
	plain := stripTestANSI(out)
	if !strings.Contains(plain, "┌") || !strings.Contains(plain, "┘") {
		t.Errorf("wrapped table lost borders:\n%s", plain)
	}
	wrapped := false
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		if w := Width(line); w > width {
			t.Errorf("table line width %d exceeds %d: %q", w, width, stripTestANSI(line))
		}
		if strings.Contains(stripTestANSI(line), "origin/") || strings.Contains(stripTestANSI(line), "c02cc9d") {
			wrapped = true
		}
	}
	if !wrapped {
		t.Errorf("expected long cell content to be wrapped into the table:\n%s", plain)
	}
}
