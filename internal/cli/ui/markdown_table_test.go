package ui

import (
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/glamour"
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

func TestMaskSingleTildes(t *testing.T) {
	cases := []struct {
		name       string
		in         string
		wantMasked string
		wantActive bool
	}{
		{
			name:       "numeric ranges and paths masked",
			in:         "最高 2~3℃，最低 -4~-6℃，风力 1~2 级，路径 ~/a 和 ~/b",
			wantMasked: "最高 2\uE07E3℃，最低 -4\uE07E-6℃，风力 1\uE07E2 级，路径 \uE07E/a 和 \uE07E/b",
			wantActive: true,
		},
		{
			name:       "double tilde strikethrough preserved",
			in:         "保留 ~~已删除~~ 与 2~3℃",
			wantMasked: "保留 ~~已删除~~ 与 2\uE07E3℃",
			wantActive: true,
		},
		{
			name:       "only double tilde leaves input untouched",
			in:         "保留 ~~已删除~~",
			wantMasked: "保留 ~~已删除~~",
			wantActive: false,
		},
		{
			name:       "already escaped tilde untouched",
			in:         `already \~ escaped and 2~3`,
			wantMasked: "already \\~ escaped and 2\uE07E3",
			wantActive: true,
		},
		{
			name:       "fenced code blocks untouched",
			in:         "```\n2~3\n```\n~~~\n4~5\n~~~\n6~7",
			wantMasked: "```\n2~3\n```\n~~~\n4~5\n~~~\n6\uE07E7",
			wantActive: true,
		},
		{
			name:       "inline code spans untouched",
			in:         "代码 `2~3` 和 ``a~b`` 以及正文 4~5",
			wantMasked: "代码 `2~3` 和 ``a~b`` 以及正文 4\uE07E5",
			wantActive: true,
		},
		{
			name:       "urls and markdown link destinations untouched",
			in:         "见 https://example.com/~user 和 [home](https://example.com/~alice) 和 [dir](~/foo) 范围 1~2",
			wantMasked: "见 https://example.com/~user 和 [home](https://example.com/~alice) 和 [dir](~/foo) 范围 1\uE07E2",
			wantActive: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			masked, placeholder := maskSingleTildes(tc.in)
			if tc.wantActive && placeholder == "" {
				t.Fatalf("expected non-empty placeholder for %q", tc.in)
			}
			if !tc.wantActive && placeholder != "" {
				t.Fatalf("expected empty placeholder for %q, got %q", tc.in, placeholder)
			}
			if masked != tc.wantMasked {
				t.Errorf("maskSingleTildes(%q)\n got: %q\nwant: %q", tc.in, masked, tc.wantMasked)
			}
			if placeholder != "" {
				if got := strings.ReplaceAll(masked, placeholder, "~"); got != tc.in {
					t.Errorf("round-trip mismatch:\n got: %q\nwant: %q", got, tc.in)
				}
			}
		})
	}
}

func TestRenderMarkdownDocumentSingleTildeNoStrikethrough(t *testing.T) {
	src := strings.Join([]string{
		"| 项目 | 范围 |",
		"| --- | --- |",
		"| 温度 | 2~3℃ / -4~-6℃ |",
		"",
		"今日全天：最高气温约 2~3℃，最低气温 -4~-6℃，风力很弱（西北风、东北风，1~2 级），无降水。",
		"未来两天：西北阵风可达 5~6 级。",
		"",
		"真正删除：~~已删除~~ 链接：https://example.com/~user",
	}, "\n")

	for _, wrap := range []int{0, 60} {
		r, err := glamour.NewTermRenderer(
			glamour.WithStyles(MarkdownStyle(false)),
			glamour.WithWordWrap(wrap),
		)
		if err != nil {
			t.Fatal(err)
		}
		out, err := RenderMarkdownDocument(src, wrap, false, r.Render)
		if err != nil {
			t.Fatal(err)
		}
		plain := stripTestANSI(out)
		for _, want := range []string{"2~3℃", "-4~-6℃", "1~2 级", "5~6 级", "https://example.com/~user"} {
			if !strings.Contains(plain, want) {
				t.Errorf("wrap=%d rendered text missing %q:\n%s", wrap, want, plain)
			}
		}
		if strings.Contains(plain, `\~`) || strings.ContainsRune(plain, '\uE07E') {
			t.Errorf("wrap=%d rendered output leaked placeholder or backslash-tilde:\n%s", wrap, plain)
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "最高气温") || strings.Contains(line, "未来两天") {
				if strings.Contains(line, "\x1b[9m") || strings.Contains(line, ";9m") {
					t.Errorf("wrap=%d forecast line unexpectedly has strikethrough ANSI: %q", wrap, line)
				}
			}
			if strings.Contains(line, "已删除") {
				if !strings.Contains(line, "\x1b[9m") && !strings.Contains(line, ";9m") {
					t.Errorf("wrap=%d double-tilde strikethrough lost ANSI styling: %q", wrap, line)
				}
			}
		}
	}
}

func TestRenderMarkdownTableBlockStarterCells(t *testing.T) {
	src := strings.Join([]string{
		"| # | 结论 | 严重度 |",
		"| --- | --- | --- |",
		"| P0-1 | 降级为代码坏味道 | 整洁性 |",
		"| ## | - item | 1. |",
		"| > quote | --- | **bold** _italic_ `code` ~~del~~ |",
	}, "\n")

	out, err := RenderMarkdownDocument(src, 120, false, fakeRender)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "48;5;63") {
		t.Fatalf("header '#' must not render as purple H1 block: %q", out)
	}

	plain := stripTestANSI(out)
	rowLines := 0
	for _, ln := range strings.Split(plain, "\n") {
		trimmed := strings.TrimSpace(ln)
		if trimmed == "" {
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "┌"):
			if !strings.HasSuffix(trimmed, "┐") {
				t.Errorf("broken top border: %q", trimmed)
			}
		case strings.HasPrefix(trimmed, "├"):
			if !strings.HasSuffix(trimmed, "┤") {
				t.Errorf("broken divider border: %q", trimmed)
			}
		case strings.HasPrefix(trimmed, "└"):
			if !strings.HasSuffix(trimmed, "┘") {
				t.Errorf("broken bottom border: %q", trimmed)
			}
		case strings.HasPrefix(trimmed, "│"):
			rowLines++
			if !strings.HasSuffix(trimmed, "│") {
				t.Errorf("broken row border: %q", trimmed)
			}
		default:
			t.Errorf("unexpected borderless line in table (e.g. blank gap under header): %q\nfull:\n%s", trimmed, plain)
		}
	}
	// 1 header row + 3 body rows = 4 row lines (no extra blank row under header).
	if rowLines != 4 {
		t.Errorf("row line count = %d, want 4:\n%s", rowLines, plain)
	}
	for _, want := range []string{"│ # ", "##", "- item", "1.", "> quote", "---", "bold", "italic", "code", "del"} {
		if !strings.Contains(plain, want) {
			t.Errorf("table missing %q:\n%s", want, plain)
		}
	}
	if !strings.Contains(out, ";1mbold") && !strings.Contains(out, "\x1b[1mbold") {
		t.Errorf("inline **bold** lost ANSI styling: %q", out)
	}
	if !strings.Contains(out, ";9mdel") && !strings.Contains(out, "\x1b[9mdel") {
		t.Errorf("inline ~~del~~ lost ANSI styling: %q", out)
	}
}
