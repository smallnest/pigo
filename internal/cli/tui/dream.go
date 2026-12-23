package tui

import (
	"bytes"
	"context"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/cli/dreamcmd"
	"github.com/smallnest/pigo/internal/dream"
	"github.com/smallnest/pigo/internal/programstatus"
)

// Package-level seams so TUI dream tests can drive startup and manual runs
// without spawning real LLM-backed subprocesses.
var (
	spawnDreamTUI = dreamcmd.SpawnSubprocess
	dreamNow      = time.Now
)

func (m Model) resolveDreamRoot() string {
	if m.dreamMemoryRoot != "" {
		return m.dreamMemoryRoot
	}
	if m.session != nil && m.session.memoryRoot != "" {
		return m.session.memoryRoot
	}
	return dream.ResolveMemoryRoot()
}

func (m Model) maybeStartBackgroundDreamCmd() tea.Cmd {
	root := m.resolveDreamRoot()
	if root == "" {
		return nil
	}
	if !(dream.Scheduler{}).Due(root, m.opts.Dream, dreamNow()) {
		return nil
	}
	cwd := m.cwd
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), dreamcmd.RunTimeout)
		defer cancel()
		res, err := spawnDreamTUI(ctx, cwd, false)
		return dreamDoneMsg{
			background: true,
			report:     res.Report,
			err:        err,
		}
	}
}

func (m Model) runDreamCommand(line string) (tea.Model, tea.Cmd) {
	m.transcript.addUser(line)
	m.input.Clear()
	m.menu.close()
	root := m.resolveDreamRoot()
	cfg := dreamcmd.NormalizeConfig(m.opts.Dream)

	if dreamcmd.IsStatusCommand(line) {
		var buf bytes.Buffer
		dreamcmd.RenderStatus(&buf, root, cfg, dreamNow())
		m.transcript.addSystem(strings.TrimRight(buf.String(), "\n"))
		m.relayout()
		return m, nil
	}

	if dreamcmd.LockHeld(root) {
		m.transcript.addSystem("已有 dream 在运行 (a dream consolidation is already running)")
		m.relayout()
		return m, nil
	}

	dryRun := dreamcmd.HasDryRun(line)
	label := "Consolidating memory"
	if dryRun {
		label = "Analyzing memory (dry-run)"
	}

	ctx, cancel := context.WithTimeout(context.Background(), dreamcmd.RunTimeout)
	m.dreamCancel = cancel
	m.spinner.begin(time.Now(), m.thinkingLabel())
	m.spinner.pin(label)
	m.running = true
	m.relayout()

	cwd := m.cwd
	cmd := func() tea.Msg {
		defer cancel()
		res, err := spawnDreamTUI(ctx, cwd, dryRun)
		return dreamDoneMsg{
			background: false,
			report:     res.Report,
			err:        err,
		}
	}
	return m, tea.Batch(cmd, m.tickSpinner(), m.workingStatus(label))
}

func (m Model) handleDreamDone(msg dreamDoneMsg) (tea.Model, tea.Cmd) {
	if msg.background {
		if msg.err == nil && dreamcmd.ReportHasChanges(msg.report) {
			m.transcript.addSystem(dreamcmd.RenderReportLine(msg.report))
			m.relayout()
		}
		return m, nil
	}

	m.dreamCancel = nil
	m.spinner.unpin()
	m.spinner.stop()
	m.running = false
	var statusCmd tea.Cmd
	if msg.err != nil {
		m.transcript.addSystem("dream failed: " + msg.err.Error())
		statusCmd = m.statusCmd(programstatus.Root(programstatus.StateError, msg.err.Error()))
	} else {
		var buf bytes.Buffer
		dreamcmd.RenderReportTable(&buf, msg.report)
		m.transcript.addSystem(strings.TrimRight(buf.String(), "\n"))
		statusCmd = m.statusCmd(programstatus.Root(programstatus.StateDone, "Memory consolidated"))
	}
	m.relayout()
	return m, statusCmd
}
