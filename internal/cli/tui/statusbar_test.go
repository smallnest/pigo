package tui

import (
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/ui"
)

// newTestStatusBar builds a status bar with a known cwd (already ~-abbreviated
// by the caller's intent) so tests do not depend on the real $HOME.
func newTestStatusBar() statusBar {
	opts := Options{Model: "claude-opus", ThinkingLevel: agentcore.ThinkingHigh}
	s := newStatusBar(DefaultTheme(), opts, "/tmp/project")
	s.cwd = "~/project"
	return s
}

func TestStatusBarRendersAllFields(t *testing.T) {
	s := newTestStatusBar()
	s.SetGit(gitInfoMsg{branch: "master", dirty: 3, ahead: 4, ok: true})
	s.SetTelemetry(telemetryEventView{util: 0.42, window: 200000, tokens: 84000})
	s.SetTask("running: Read")

	const width = 200
	out := s.Render(width)

	for _, want := range []string{
		"~/project",                   // cwd
		sbGlyphBranch + " master",     // git branch
		sbGlyphDirty,                  // dirty marker
		sbGlyphModel + " claude-opus", // model
		sbGlyphContext,                // context usage icon
		"42%",                         // context usage
		"(84.0k/200.0k)",              // token detail
		sbSepArrow,                    // powerline separator
	} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q; got %q", want, out)
		}
	}

	if w := ui.Width(out); w > width {
		t.Errorf("render width %d exceeds terminal width %d", w, width)
	}
}

func TestStatusBarHidesGitWhenNotRepo(t *testing.T) {
	s := newTestStatusBar()
	s.SetGit(gitInfoMsg{ok: false})

	out := s.Render(120)
	if strings.Contains(out, "master") || strings.Contains(out, sbGlyphBranch) {
		t.Errorf("git segment should be hidden when ok=false; got %q", out)
	}
}

func TestStatusBarHidesContextWhenUnknown(t *testing.T) {
	s := newTestStatusBar()
	// No telemetry set (window 0) → context segment hidden.
	s.SetTelemetry(telemetryEventView{util: 0.5, window: 0})

	out := s.Render(120)
	if strings.Contains(out, sbGlyphContext) {
		t.Errorf("context segment should be hidden when window unknown; got %q", out)
	}
}

func TestStatusBarTruncationKeepsPriorityFields(t *testing.T) {
	s := newTestStatusBar()
	s.SetGit(gitInfoMsg{branch: "master", dirty: 3, ahead: 4, ok: true})
	s.SetTelemetry(telemetryEventView{util: 0.42, window: 200000})

	// Narrow width: the context readout has the highest priority, so it should
	// survive while cwd/git/model are dropped.
	const width = 24
	out := s.Render(width)

	if w := ui.Width(out); w > width {
		t.Fatalf("truncated render width %d exceeds %d: %q", w, width, out)
	}
	if !strings.Contains(out, "42%") {
		t.Errorf("highest-priority context field dropped under truncation: %q", out)
	}
}

func TestStatusBarVeryNarrowNeverOverflows(t *testing.T) {
	s := newTestStatusBar()
	s.SetTask("a-fairly-long-task-description-that-cannot-fit")

	for _, width := range []int{1, 2, 3, 5, 8} {
		out := s.Render(width)
		if w := ui.Width(out); w > width {
			t.Errorf("width %d: render width %d overflows: %q", width, w, out)
		}
	}
}

func TestStatusBarZeroWidthEmpty(t *testing.T) {
	s := newTestStatusBar()
	if out := s.Render(0); out != "" {
		t.Errorf("zero width should render empty, got %q", out)
	}
}

// TestStatusBarContextTokenCount checks the context segment shows the compact
// token detail once telemetry reports tokens and the width is not compact.
func TestStatusBarContextTokenCount(t *testing.T) {
	s := newTestStatusBar()
	s.SetTelemetry(telemetryEventView{util: 0.46, window: 200000, tokens: 90866})

	out := s.Render(200)
	for _, want := range []string{sbGlyphContext, "46%", "(90.9k/200.0k)"} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q; got %q", want, out)
		}
	}

	compactOut := s.Render(60)
	if strings.Contains(compactOut, "90.9k") {
		t.Errorf("compact render should omit token detail, got %q", compactOut)
	}
}

func TestStatusBarContextEscalatesAtNinetyPercent(t *testing.T) {
	s := newTestStatusBar()
	s.SetTelemetry(telemetryEventView{util: 0.95, window: 200000})

	out := s.Render(160)
	if !strings.Contains(out, "/compact") {
		t.Errorf("expected /compact hint at 95%%, got %q", out)
	}
}

func TestHumanizeInt(t *testing.T) {
	cases := map[int]string{0: "0", 90866: "90,866", 1000: "1,000", 999: "999", 1234567: "1,234,567"}
	for in, want := range cases {
		if got := humanizeInt(in); got != want {
			t.Errorf("humanizeInt(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestAbbreviateHome(t *testing.T) {
	home := homeDir()
	if home == "" {
		t.Skip("no home dir available")
	}
	if got := abbreviateHome(home); got != "~" {
		t.Errorf("abbreviateHome(home) = %q, want ~", got)
	}
	if got := abbreviateHome(home + "/foo/bar"); got != "~/foo/bar" {
		t.Errorf("abbreviateHome(home/foo/bar) = %q, want ~/foo/bar", got)
	}
	if got := abbreviateHome("/etc/passwd"); got != "/etc/passwd" {
		t.Errorf("abbreviateHome(/etc/passwd) = %q, want unchanged", got)
	}
}

// TestStatusBarGitDirtyMarker checks the dirty dot appears only when dirty > 0.
func TestStatusBarGitDirtyMarker(t *testing.T) {
	s := newTestStatusBar()
	s.SetGit(gitInfoMsg{branch: "main", ok: true})
	out := s.Render(120)
	if strings.Contains(out, sbGlyphDirty) {
		t.Errorf("clean tree should show no dirty marker: %q", out)
	}
	if !strings.Contains(out, "main") {
		t.Errorf("branch name missing: %q", out)
	}
}

func TestStatusBarShortDirCollapsesLongPaths(t *testing.T) {
	if got := sbDirText("~/a/b/project"); got != "~/…/b/project" {
		t.Errorf("sbDirText long path = %q", got)
	}
	if got := sbDirText("~/project"); got != "~/project" {
		t.Errorf("sbDirText short path = %q", got)
	}
}

func TestStatusBarModeIndicatorAndPriority(t *testing.T) {
	s := newTestStatusBar()
	s.SetTelemetry(telemetryEventView{util: 0.42, window: 200000})

	// Empty mode omits any badge.
	plain := s.Render(120)
	if strings.Contains(plain, "plan") || strings.Contains(plain, "goal") {
		t.Errorf("empty mode should not render badge: %q", plain)
	}

	s.SetMode("plan")
	if out := s.Render(120); !strings.Contains(out, "plan") {
		t.Errorf("plan mode badge missing: %q", out)
	}

	s.SetMode("goal")
	if out := s.Render(120); !strings.Contains(out, "goal") {
		t.Errorf("goal mode badge missing: %q", out)
	}

	// Narrow width keeps context (prioCtx > prioMode).
	narrow := s.Render(24)
	if !strings.Contains(narrow, "42%") {
		t.Errorf("context readout should outrank mode badge at narrow width: %q", narrow)
	}
}
