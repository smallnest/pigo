package tui

import (
	"encoding/json"
	"errors"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/cli/ui"
)

func TestStatusLinePayload(t *testing.T) {
	t.Setenv("PIGO_HOME", t.TempDir())
	store := newTestStore(t)
	s, _, err := newRunSessionWithStore(store, Options{
		Model:        "status-model",
		ProviderName: "p",
	})
	if err != nil {
		t.Fatalf("newRunSessionWithStore: %v", err)
	}
	m := NewModel(Options{Model: "status-model", ProviderName: "p"}).withSession(s, nil)
	m.width = 132
	m.cwd = "/work/project"
	m.statusBar.SetTelemetry(telemetryEventView{
		util:             0.4212,
		window:           200000,
		tokens:           84240,
		inputTokens:      1000,
		cacheReadTokens:  200,
		cacheWriteTokens: 50,
	})

	p := m.statusLinePayload()
	if p.AgentName != "pigo" || p.TerminalWidth != 132 {
		t.Fatalf("payload identity = %+v", p)
	}
	if p.Model == nil || p.Model.ID != "status-model" || p.Model.DisplayName != "status-model" {
		t.Fatalf("payload model = %+v", p.Model)
	}
	if p.Workspace == nil || p.Workspace.CurrentDir != "/work/project" || p.Workspace.ProjectDir != "/work/project" {
		t.Fatalf("payload workspace = %+v", p.Workspace)
	}
	if p.SessionID != s.header.ID || !strings.HasSuffix(p.TranscriptPath, s.header.ID+".jsonl") {
		t.Fatalf("payload session = %q transcript=%q", p.SessionID, p.TranscriptPath)
	}
	cw := p.ContextWindow
	if cw == nil || cw.ContextWindowSize != 200000 || cw.TotalInputTokens != 1250 {
		t.Fatalf("payload context window = %+v", cw)
	}
	if cw.UsedPercentage == nil || math.Abs(*cw.UsedPercentage-42.12) > 0.001 {
		t.Fatalf("used percentage = %v, want 42.12", cw.UsedPercentage)
	}
	if cw.RemainingPercentage == nil || math.Abs(*cw.RemainingPercentage-57.88) > 0.001 {
		t.Fatalf("remaining percentage = %v, want 57.88", cw.RemainingPercentage)
	}
	if cw.CurrentUsage == nil || cw.CurrentUsage.InputTokens != 84240 {
		t.Fatalf("current usage = %+v", cw.CurrentUsage)
	}
	if p.Exceeds200k {
		t.Fatal("tokens below 200k should not set exceeds_200k_tokens")
	}
}

func TestRunStatusLineCmdFeedsPayloadOnStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test command uses POSIX cat")
	}
	payload := statusLinePayload{
		Model:         &statusLineModelInfo{ID: "m", DisplayName: "m"},
		Workspace:     &statusLineWorkspace{CurrentDir: "/w", ProjectDir: "/w"},
		TerminalWidth: 120,
		AgentName:     "pigo",
		SessionID:     "sess-1",
	}
	msg := runStatusLineCmd("cat", payload, 7, time.Second, t.TempDir())()
	got, ok := msg.(statusLineMsg)
	if !ok {
		t.Fatalf("cmd returned %T, want statusLineMsg", msg)
	}
	if got.err != nil || got.seq != 7 {
		t.Fatalf("statusLineMsg = %+v", got)
	}
	var decoded statusLinePayload
	if err := json.Unmarshal([]byte(got.text), &decoded); err != nil {
		t.Fatalf("stdout was not payload JSON: %v\n%s", err, got.text)
	}
	if decoded.AgentName != "pigo" || decoded.SessionID != "sess-1" || decoded.Workspace == nil || decoded.Workspace.CurrentDir != "/w" {
		t.Fatalf("decoded payload = %+v", decoded)
	}
}

func TestRunStatusLineCmdCleansOutputAndReportsError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test command uses POSIX printf/sh")
	}
	msg := runStatusLineCmd(`printf '\033[32mhello\033[0m\nsecond\n'`, statusLinePayload{}, 1, time.Second, "")()
	got := msg.(statusLineMsg)
	if got.err != nil {
		t.Fatalf("run error: %v", got.err)
	}
	if got.text != "\x1b[32mhello\x1b[0m" {
		t.Fatalf("output = %q", got.text)
	}

	failed := runStatusLineCmd("exit 1", statusLinePayload{}, 2, time.Second, "")().(statusLineMsg)
	if failed.err == nil {
		t.Fatal("nonzero command should report an error")
	}
}

func TestRenderExternalStatusLineFitsWidth(t *testing.T) {
	out := renderExternalStatusLine("\x1b[32mhello\x1b[0m", 10)
	if w := ui.Width(out); w != 10 {
		t.Fatalf("width = %d, want 10 (%q)", w, out)
	}
	if !strings.Contains(stripANSI(out), "hello") || !strings.HasPrefix(out, "\x1b[32m") {
		t.Fatalf("styled text lost: %q", out)
	}

	truncated := renderExternalStatusLine("abcdefghij", 5)
	if w := ui.Width(truncated); w != 5 {
		t.Fatalf("truncated width = %d, want 5 (%q)", w, truncated)
	}
	if !strings.Contains(stripANSI(truncated), "…") {
		t.Fatalf("truncated output missing ellipsis: %q", truncated)
	}
}

func TestModelUsesExternalStatusLineAndIgnoresStaleOutput(t *testing.T) {
	m := NewModel(Options{
		Model:             "builtin-model",
		StatusLineCommand: "true",
		StatusLineRefresh: time.Hour,
		StatusLineTimeout: time.Second,
	})
	next, cmd := m.Update(tea.WindowSizeMsg{Width: 40, Height: 8})
	m = next.(Model)
	if cmd == nil {
		t.Fatal("resize with an external statusline should request a refresh")
	}
	if !strings.Contains(stripANSI(m.renderStatusLine(40)), "builtin-model") {
		t.Fatalf("before external output the built-in bar should render: %q", m.renderStatusLine(40))
	}

	m = apply(t, m, statusLineMsg{seq: m.statusLine.seq - 1, text: "STALE"})
	if strings.Contains(stripANSI(m.renderStatusLine(40)), "STALE") {
		t.Fatal("stale sequence output must be ignored")
	}

	m = apply(t, m, statusLineMsg{seq: m.statusLine.seq, text: "\x1b[32mEXT LINE\x1b[0m"})
	got := m.renderStatusLine(40)
	if !strings.Contains(stripANSI(got), "EXT LINE") {
		t.Fatalf("external output not rendered: %q", got)
	}
	if w := ui.Width(got); w != 40 {
		t.Fatalf("external status width = %d, want 40", w)
	}
	if strings.Contains(stripANSI(m.renderContent()), "builtin-model") {
		t.Fatalf("external statusline should replace the built-in bar:\n%s", stripANSI(m.renderContent()))
	}

	m = apply(t, m, statusLineMsg{seq: m.statusLine.seq, err: errors.New("boom")})
	if !strings.Contains(stripANSI(m.renderStatusLine(40)), "EXT LINE") {
		t.Fatal("a failed refresh should keep the last successful output")
	}
}

func TestStatusLineDisabledByDefault(t *testing.T) {
	m := NewModel(Options{})
	if m.statusLineTick() != nil {
		t.Fatal("disabled statusline must not schedule ticks")
	}
	if m.statusLineCmd(m.statusLine.seq) != nil {
		t.Fatal("disabled statusline must not run a command")
	}
	enabled := NewModel(Options{StatusLineCommand: "echo hi"})
	if enabled.statusLineTick() == nil || enabled.statusLineCmd(enabled.statusLine.seq) == nil {
		t.Fatal("configured statusline should schedule ticks and run a command")
	}
}
