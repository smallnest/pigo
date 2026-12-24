package tui

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/ui"
)

func TestStatusLinePayload(t *testing.T) {
	t.Setenv("PIGO_HOME", t.TempDir())
	store := newTestStore(t)
	s, _, err := newRunSessionWithStore(store, Options{
		Model:         "status-model",
		ProviderName:  "p",
		ThinkingLevel: agentcore.ThinkingMedium,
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
	if p.Cost == nil || p.Cost.TotalLinesAdded != 0 || p.Cost.TotalDurationMs < 0 {
		t.Fatalf("payload cost = %+v", p.Cost)
	}
	if p.Thinking == nil || !p.Thinking.Enabled {
		t.Fatalf("payload thinking = %+v", p.Thinking)
	}
	if p.Effort == nil || p.Effort.Level == "" {
		t.Fatalf("payload effort = %+v", p.Effort)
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
	msg := runStatusLineCmd("cat", payload, 7, time.Second, t.TempDir(), statusLineMirror{})()
	got, ok := msg.(statusLineMsg)
	if !ok {
		t.Fatalf("cmd returned %T, want statusLineMsg", msg)
	}
	if got.err != nil || got.seq != 7 {
		t.Fatalf("statusLineMsg = %+v", got)
	}
	if len(got.lines) != 1 {
		t.Fatalf("lines = %q, want one line", got.lines)
	}
	var decoded statusLinePayload
	if err := json.Unmarshal([]byte(got.lines[0]), &decoded); err != nil {
		t.Fatalf("stdout was not payload JSON: %v\n%s", err, got.lines[0])
	}
	if decoded.AgentName != "pigo" || decoded.SessionID != "sess-1" || decoded.Workspace == nil || decoded.Workspace.CurrentDir != "/w" {
		t.Fatalf("decoded payload = %+v", decoded)
	}
}

func TestRunStatusLineCmdCleansOutputAndReportsError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test command uses POSIX printf/sh")
	}
	msg := runStatusLineCmd(`printf '\033[32mhello\033[0m\nsecond\n'`, statusLinePayload{}, 1, time.Second, "", statusLineMirror{})()
	got := msg.(statusLineMsg)
	if got.err != nil {
		t.Fatalf("run error: %v", got.err)
	}
	if len(got.lines) != 2 || got.lines[0] != "\x1b[32mhello\x1b[0m" || got.lines[1] != "second" {
		t.Fatalf("output = %q", got.lines)
	}

	failed := runStatusLineCmd("exit 1", statusLinePayload{}, 2, time.Second, "", statusLineMirror{})().(statusLineMsg)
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

	m = apply(t, m, statusLineMsg{seq: m.statusLine.seq - 1, lines: []string{"STALE"}})
	if strings.Contains(stripANSI(m.renderStatusLine(40)), "STALE") {
		t.Fatal("stale sequence output must be ignored")
	}

	m = apply(t, m, statusLineMsg{seq: m.statusLine.seq, lines: []string{"\x1b[32mEXT LINE\x1b[0m"}})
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

func TestModelRendersMultilineExternalStatusLine(t *testing.T) {
	m := NewModel(Options{
		Model:             "builtin-model",
		StatusLineCommand: "true",
		StatusLineRefresh: time.Hour,
		StatusLineTimeout: time.Second,
	})
	next, _ := m.Update(tea.WindowSizeMsg{Width: 40, Height: 10})
	m = next.(Model)
	m = apply(t, m, statusLineMsg{seq: m.statusLine.seq, lines: []string{"\x1b[31mLINE ONE\x1b[0m", "LINE TWO"}})

	if got := m.statusLineHeight(); got != 2 {
		t.Fatalf("statusLineHeight = %d, want 2", got)
	}
	content := stripANSI(m.renderContent())
	if !strings.Contains(content, "LINE ONE") || !strings.Contains(content, "LINE TWO") {
		t.Fatalf("multiline status missing from content:\n%s", content)
	}
	if got := strings.Count(m.View().Content, "\n") + 1; got != 2+m.input.Height() {
		t.Fatalf("inline view row count = %d, want %d", got, 2+m.input.Height())
	}
	if got := m.transcript.viewportHeight(); got != 10-2-m.input.Height() {
		t.Fatalf("transcript viewport height = %d, want %d", got, 10-2-m.input.Height())
	}
}

func TestStatusLineTracksMetricsAndDiffs(t *testing.T) {
	var st statusLineState
	diff := "--- a/x\n+++ b/x\n@@ -1,2 +1,2 @@\n-old\n+new\n+extra\n"
	history := []agentcore.Message{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("prompt")}},
		agentcore.ToolResultMessage{RoleField: agentcore.RoleToolResult, Details: map[string]any{"diff": diff}},
	}
	started := time.Now().Add(-5 * time.Second)
	st.resetSessionMetrics(started, history)
	if st.messages != 1 || st.linesAdded != 2 || st.linesRemoved != 1 {
		t.Fatalf("metrics messages=%d added=%d removed=%d", st.messages, st.linesAdded, st.linesRemoved)
	}
	if got := time.Since(started).Milliseconds(); st.started.UnixMilli() > time.Now().UnixMilli()-got {
		t.Fatalf("started not applied: %v", st.started)
	}
}

func TestStatusLineMirrorWritesClaudeTranscript(t *testing.T) {
	t.Setenv("PIGO_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	store := newTestStore(t)
	s, _, err := newRunSessionWithStore(store, Options{Model: "m", ProviderName: "p"})
	if err != nil {
		t.Fatalf("newRunSessionWithStore: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	msgs := agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("first")}},
		agentcore.AssistantMessage{
			RoleField: agentcore.RoleAssistant, API: "anthropic", Model: "claude-test", ResponseID: "resp-1",
			Usage: &agentcore.Usage{InputTokens: 100, OutputTokens: 20, CacheReadTokens: 30, CacheWriteTokens: 10},
		},
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("second")}},
		agentcore.AssistantMessage{
			RoleField: agentcore.RoleAssistant, API: "anthropic", Model: "claude-test", ResponseID: "resp-2",
			Usage: &agentcore.Usage{InputTokens: 50, OutputTokens: 5},
		},
	}
	if _, err := store.AppendBranch(s.header, "", msgs); err != nil {
		t.Fatalf("AppendBranch: %v", err)
	}
	m := NewModel(Options{Model: "m"}).withSession(s, nil)
	mirror := m.statusLineMirror()
	if mirror.root == "" || mirror.path == "" {
		t.Fatal("mirror paths should be resolved")
	}
	mirror.lastResponse = 3 * time.Second
	mirror.write()

	data, err := os.ReadFile(mirror.path)
	if err != nil {
		t.Fatalf("read mirror: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 4 {
		t.Fatalf("mirror lines = %d, want 4:\n%s", len(lines), data)
	}
	var firstAssistant struct {
		Type      string `json:"type"`
		RequestID string `json:"requestId"`
		Timestamp string `json:"timestamp"`
		Message   struct {
			ID    string `json:"id"`
			Model string `json:"model"`
			Usage struct {
				InputTokens   int `json:"input_tokens"`
				OutputTokens  int `json:"output_tokens"`
				CacheCreation int `json:"cache_creation_input_tokens"`
				CacheRead     int `json:"cache_read_input_tokens"`
			} `json:"usage"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &firstAssistant); err != nil {
		t.Fatalf("decode assistant line: %v", err)
	}
	if firstAssistant.Type != "assistant" || firstAssistant.Message.ID != "resp-1" || firstAssistant.Message.Model != "claude-test" {
		t.Fatalf("assistant line = %+v", firstAssistant)
	}
	if firstAssistant.Message.Usage.InputTokens != 60 || firstAssistant.Message.Usage.OutputTokens != 20 ||
		firstAssistant.Message.Usage.CacheCreation != 10 || firstAssistant.Message.Usage.CacheRead != 30 {
		t.Fatalf("mapped usage = %+v", firstAssistant.Message.Usage)
	}
	var secondUser, lastAssistant struct {
		Timestamp string `json:"timestamp"`
	}
	_ = json.Unmarshal([]byte(lines[2]), &secondUser)
	_ = json.Unmarshal([]byte(lines[3]), &lastAssistant)
	ut, _ := time.Parse(time.RFC3339Nano, secondUser.Timestamp)
	at, _ := time.Parse(time.RFC3339Nano, lastAssistant.Timestamp)
	if got := at.Sub(ut); got != 3*time.Second {
		t.Fatalf("last response timestamp delta = %v, want 3s (times %s / %s; session started %v)", got, secondUser.Timestamp, lastAssistant.Timestamp, now)
	}
}
