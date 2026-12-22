package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/smallnest/pigo/internal/cli/ui"
)

// This file implements the optional external status line: a user-configured
// shell command (config.toml [status_line]) that receives a Claude Code-style
// JSON payload on stdin and whose stdout replaces the built-in status bar.
// The payload fields mirror what pigo-statusline and other Claude Code
// statusline commands consume.

const maxStatusLineOutput = 64 << 10

type statusLineState struct {
	command string
	refresh time.Duration
	timeout time.Duration
	seq     int
	text    string
	hasText bool
}

func newStatusLineState(opts Options) statusLineState {
	refresh := opts.StatusLineRefresh
	if refresh <= 0 {
		refresh = 2 * time.Second
	}
	timeout := opts.StatusLineTimeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	return statusLineState{
		command: strings.TrimSpace(opts.StatusLineCommand),
		refresh: refresh,
		timeout: timeout,
		seq:     1,
	}
}

func (s statusLineState) enabled() bool { return s.command != "" }

type statusLineModelInfo struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name,omitempty"`
}

type statusLineWorkspace struct {
	CurrentDir string `json:"current_dir,omitempty"`
	ProjectDir string `json:"project_dir,omitempty"`
}

type statusLineCurrentUsage struct {
	InputTokens  int64 `json:"input_tokens,omitempty"`
	OutputTokens int64 `json:"output_tokens,omitempty"`
}

type statusLineContextWindow struct {
	TotalInputTokens    int64                   `json:"total_input_tokens"`
	TotalOutputTokens   int64                   `json:"total_output_tokens"`
	ContextWindowSize   int64                   `json:"context_window_size"`
	UsedPercentage      *float64                `json:"used_percentage,omitempty"`
	RemainingPercentage *float64                `json:"remaining_percentage,omitempty"`
	CurrentUsage        *statusLineCurrentUsage `json:"current_usage,omitempty"`
}

type statusLinePayload struct {
	Model          *statusLineModelInfo     `json:"model,omitempty"`
	Workspace      *statusLineWorkspace     `json:"workspace,omitempty"`
	ContextWindow  *statusLineContextWindow `json:"context_window,omitempty"`
	Exceeds200k    bool                     `json:"exceeds_200k_tokens"`
	TerminalWidth  int                      `json:"terminal_width"`
	AgentName      string                   `json:"agent_name"`
	SessionID      string                   `json:"session_id,omitempty"`
	TranscriptPath string                   `json:"transcript_path,omitempty"`
}

type statusLineMsg struct {
	seq  int
	text string
	err  error
}

type statusLineTickMsg struct{}

func (m Model) statusLinePayload() statusLinePayload {
	p := statusLinePayload{
		TerminalWidth: m.width,
		AgentName:     "pigo",
	}
	modelID := m.statusBar.model
	if m.live != nil && m.live.Model != "" {
		modelID = m.live.Model
	}
	if modelID != "" {
		p.Model = &statusLineModelInfo{ID: modelID, DisplayName: modelID}
	}
	if m.cwd != "" {
		p.Workspace = &statusLineWorkspace{CurrentDir: m.cwd, ProjectDir: m.cwd}
	}
	if m.statusBar.window > 0 && m.statusBar.contextPct >= 0 {
		cw := &statusLineContextWindow{
			ContextWindowSize: int64(m.statusBar.window),
			TotalInputTokens:  int64(m.statusBar.inputTokens + m.statusBar.cacheReadTokens + m.statusBar.cacheWriteTokens),
		}
		used := m.statusBar.contextUtil
		remaining := 100 - used
		if remaining < 0 {
			remaining = 0
		}
		cw.UsedPercentage = &used
		cw.RemainingPercentage = &remaining
		if m.statusBar.tokens > 0 {
			cw.CurrentUsage = &statusLineCurrentUsage{InputTokens: int64(m.statusBar.tokens)}
		}
		p.ContextWindow = cw
	}
	if m.session != nil {
		p.SessionID = m.session.header.ID
		if m.session.store != nil {
			if path, err := m.session.store.Path(m.session.header.ID); err == nil {
				p.TranscriptPath = path
			}
		}
	}
	p.Exceeds200k = m.statusBar.tokens > 200000
	return p
}

// statusLineCmd builds the command that runs the external status line once with
// the given sequence number. The sequence number lets Update discard output
// from a superseded invocation.
func (m Model) statusLineCmd(seq int) tea.Cmd {
	if !m.statusLine.enabled() {
		return nil
	}
	payload := m.statusLinePayload()
	return runStatusLineCmd(m.statusLine.command, payload, seq, m.statusLine.timeout, m.cwd)
}

// requestStatusLine advances the sequence and returns a fresh invocation.
func (m *Model) requestStatusLine() tea.Cmd {
	if !m.statusLine.enabled() {
		return nil
	}
	m.statusLine.seq++
	return m.statusLineCmd(m.statusLine.seq)
}

func (m Model) statusLineTick() tea.Cmd {
	if !m.statusLine.enabled() {
		return nil
	}
	refresh := m.statusLine.refresh
	return tea.Tick(refresh, func(time.Time) tea.Msg { return statusLineTickMsg{} })
}

func runStatusLineCmd(command string, payload statusLinePayload, seq int, timeout time.Duration, dir string) tea.Cmd {
	return func() tea.Msg {
		data, err := json.Marshal(payload)
		if err != nil {
			return statusLineMsg{seq: seq, err: err}
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		name, args := statusLineShell(command)
		cmd := exec.CommandContext(ctx, name, args...)
		if dir != "" {
			cmd.Dir = dir
		}
		cmd.Env = append(os.Environ(),
			"PIGO_SESSION_ID="+payload.SessionID,
			"PIGO_PROJECT_DIR="+dir,
		)
		cmd.Stdin = bytes.NewReader(data)
		cmd.Stderr = io.Discard
		var out limitedBuffer
		out.limit = maxStatusLineOutput
		cmd.Stdout = &out
		cmd.WaitDelay = 200 * time.Millisecond

		runErr := cmd.Run()
		if ctx.Err() == context.DeadlineExceeded {
			return statusLineMsg{seq: seq, err: context.DeadlineExceeded}
		}
		if runErr != nil {
			return statusLineMsg{seq: seq, err: runErr}
		}
		return statusLineMsg{seq: seq, text: cleanStatusLineOutput(out.String())}
	}
}

func statusLineShell(command string) (string, []string) {
	if runtime.GOOS == "windows" {
		return "powershell", []string{"-NoProfile", "-Command", command}
	}
	return "sh", []string{"-c", command}
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return b.buf.Write(p)
	}
	room := b.limit - b.buf.Len()
	if room <= 0 {
		return len(p), nil
	}
	if len(p) > room {
		p = p[:room]
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func (b *limitedBuffer) String() string { return b.buf.String() }

func cleanStatusLineOutput(out string) string {
	out = strings.ReplaceAll(out, "\r\n", "\n")
	out = strings.ReplaceAll(out, "\r", "\n")
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, " \t")
		if strings.TrimSpace(ansi.Strip(line)) != "" {
			return line
		}
	}
	return ""
}

// renderExternalStatusLine fits the command output to one terminal row,
// preserving ANSI styling and truncating on visible width rather than bytes.
func renderExternalStatusLine(text string, width int) string {
	if width <= 0 || text == "" {
		return ""
	}
	out := ansi.Truncate(text, width, "…")
	out += ansiReset
	if w := ui.Width(out); w < width {
		out += strings.Repeat(" ", width-w)
	}
	return out
}

func (m Model) renderStatusLine(width int) string {
	if m.statusLine.enabled() && m.statusLine.hasText {
		return renderExternalStatusLine(m.statusLine.text, width)
	}
	return m.statusBar.Render(width)
}
