package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/cli/goal"
	"github.com/smallnest/pigo/internal/cli/ui"
	"github.com/smallnest/pigo/internal/runtime"
)

// activeMode returns the status-bar badge for the active workflow mode.
func (m Model) activeMode() string {
	if m.goalRunning {
		return "goal"
	}
	if m.session != nil && m.session.plan != nil && m.session.plan.Active() {
		return "plan"
	}
	return ""
}

// togglePlanMode switches read-only Plan Mode on/off via Shift+Tab.
func (m Model) togglePlanMode() (tea.Model, tea.Cmd) {
	if m.session == nil || m.session.plan == nil {
		m.transcript.addSystem("(plan mode unavailable: no active session)")
		m.relayout()
		return m, nil
	}
	if m.session.plan.Active() {
		m.session.plan.Exit()
		m.transcript.addSystem("plan mode off — edits and commands are enabled again")
	} else {
		m.session.plan.Enter("")
		m.transcript.addSystem("plan mode on (read-only) — mutating tools disabled until /plan proceed, /plan goal, or /plan off")
	}
	m.statusBar.SetMode(m.activeMode())
	m.relayout()
	return m, nil
}

// runPlanCommand handles /plan and its subcommands in the TUI.
func (m Model) runPlanCommand(line string) (tea.Model, tea.Cmd) {
	m.transcript.addUser(line)
	m.input.Clear()
	m.menu.close()

	if m.session == nil || m.session.plan == nil {
		m.transcript.addSystem("(plan mode unavailable: no active session)")
		m.relayout()
		return m, nil
	}
	args := strings.TrimSpace(strings.TrimPrefix(line, "/plan"))
	head, rest := splitCommandWord(args)

	switch head {
	case "":
		if m.session.plan.Active() {
			m.session.plan.Exit()
			m.transcript.addSystem("plan mode off — edits and commands are enabled again")
		} else {
			m.session.plan.Enter("")
			m.transcript.addSystem("plan mode on (read-only) — mutating tools disabled until /plan proceed, /plan goal, or /plan off")
		}
		m.statusBar.SetMode(m.activeMode())
		m.relayout()
		return m, nil
	case "on":
		m.session.plan.Enter(rest)
		m.statusBar.SetMode(m.activeMode())
		if rest == "" {
			m.transcript.addSystem("plan mode on (read-only) — mutating tools disabled until /plan proceed, /plan goal, or /plan off")
			m.relayout()
			return m, nil
		}
		m.remoteEcho("\n> " + line + "\n")
		m.relayout()
		return m.startPrompt(runtime.FormatPlanPrompt(rest))
	case "off", "exit", "cancel":
		m.session.plan.Exit()
		m.statusBar.SetMode(m.activeMode())
		m.transcript.addSystem("plan mode off — edits and commands are enabled again")
		m.relayout()
		return m, nil
	case "status":
		m.transcript.addSystem(runtime.FormatPlanStatus(m.session.plan.Snapshot()))
		m.relayout()
		return m, nil
	case "proceed", "apply", "execute", "run":
		m.session.plan.Exit()
		m.statusBar.SetMode(m.activeMode())
		m.transcript.addSystem("plan approved — exiting plan mode and executing")
		m.remoteEcho("\n> " + line + "\n")
		m.relayout()
		return m.startPrompt(runtime.FormatPlanProceedPrompt(rest))
	case "goal":
		snap := m.session.plan.Snapshot()
		m.session.plan.Exit()
		m.statusBar.SetMode(m.activeMode())
		notes, budget, err := goal.ParseObjective(rest)
		if err != nil {
			m.transcript.addSystem("pigo: " + err.Error())
			m.relayout()
			return m, nil
		}
		objective := runtime.FormatPlanGoalObjective(snap, notes)
		m.session.goal.Start(goal.NewID(), objective, budget)
		if budget > 0 {
			m.transcript.addSystem(fmt.Sprintf("plan approved — goal set (token budget %d): %s", budget, ui.OneLine(objective)))
		} else {
			m.transcript.addSystem("plan approved — goal set: " + ui.OneLine(objective))
		}
		m.remoteEcho("\n> " + line + "\n")
		m.relayout()
		return m.startGoalPrompt(goal.FormatGoalStartPrompt(objective))
	default:
		m.session.plan.Enter(args)
		m.statusBar.SetMode(m.activeMode())
		m.remoteEcho("\n> " + line + "\n")
		m.relayout()
		return m.startPrompt(runtime.FormatPlanPrompt(args))
	}
}

// runGoalCommand handles /goal and its control subcommands in the TUI.
func (m Model) runGoalCommand(line string, clearInput bool) (tea.Model, tea.Cmd) {
	if m.running {
		m.transcript.addUserMidRun(line)
	} else {
		m.transcript.addUser(line)
	}
	if clearInput {
		m.input.Clear()
		m.menu.close()
	}

	if m.session == nil || m.session.goal == nil {
		m.transcript.addSystem("(goal mode unavailable: no active session)")
		m.relayout()
		return m, nil
	}
	args := strings.TrimSpace(strings.TrimPrefix(line, "/goal"))

	if m.running {
		switch args {
		case "", "status":
			m.transcript.addSystem(goal.FormatStatus(m.session.goal.Snapshot()))
		case "pause":
			if !m.goalRunning {
				m.transcript.addSystem("no active goal to pause")
			} else {
				m.session.goal.SetStatus(agenttool.GoalPaused)
				m.runInterrupted = true
				if m.interruptFn != nil {
					m.interruptFn()
				}
				m.transcript.addSystem("goal paused — run /goal resume to continue")
			}
		case "cancel", "stop":
			snap := m.session.goal.Snapshot()
			if m.goalRunning {
				m.session.goal.MarkCancelled()
				m.runInterrupted = true
				if m.interruptFn != nil {
					m.interruptFn()
				}
				m.transcript.addSystem("goal cancelled")
			} else if snap.Status == agenttool.GoalActive || snap.Status == agenttool.GoalPaused || snap.Status == agenttool.GoalBudgetLimited {
				m.session.goal.MarkCancelled()
				m.transcript.addSystem("goal cancelled")
			} else {
				m.transcript.addSystem("no active goal to cancel")
			}
		case "clear":
			if m.goalRunning {
				m.runInterrupted = true
				if m.interruptFn != nil {
					m.interruptFn()
				}
			}
			m.session.goal.Clear()
			m.statusBar.SetMode(m.activeMode())
			m.transcript.addSystem("goal cleared")
		default:
			m.transcript.addSystem("run in progress: use /steer <instructions>, /goal cancel, or Esc to interrupt")
		}
		m.relayout()
		return m, nil
	}

	switch args {
	case "", "status":
		m.transcript.addSystem(goal.FormatStatus(m.session.goal.Snapshot()))
		m.relayout()
		return m, nil
	case "clear":
		m.session.goal.Clear()
		m.statusBar.SetMode(m.activeMode())
		m.transcript.addSystem("goal cleared")
		m.relayout()
		return m, nil
	case "pause":
		snap := m.session.goal.Snapshot()
		if snap.Status != agenttool.GoalActive && snap.Status != agenttool.GoalPaused {
			m.transcript.addSystem("no active goal to pause")
			m.relayout()
			return m, nil
		}
		m.session.goal.SetStatus(agenttool.GoalPaused)
		m.transcript.addSystem("goal paused — run /goal resume to continue")
		m.relayout()
		return m, nil
	case "cancel", "stop":
		snap := m.session.goal.Snapshot()
		if snap.Status != agenttool.GoalActive && snap.Status != agenttool.GoalPaused && snap.Status != agenttool.GoalBudgetLimited {
			m.transcript.addSystem("no active goal to cancel")
			m.relayout()
			return m, nil
		}
		m.session.goal.MarkCancelled()
		m.transcript.addSystem("goal cancelled")
		m.relayout()
		return m, nil
	case "resume":
		snap := m.session.goal.Snapshot()
		if snap.Status != agenttool.GoalPaused && snap.Status != agenttool.GoalBudgetLimited {
			m.transcript.addSystem("no paused goal to resume")
			m.relayout()
			return m, nil
		}
		if m.session.plan != nil && m.session.plan.Active() {
			m.session.plan.Exit()
			m.transcript.addSystem("(exited plan mode to resume goal)")
		}
		m.session.goal.Resume()
		m.transcript.addSystem("resuming goal: " + ui.OneLine(snap.Objective))
		m.remoteEcho("\n> " + line + "\n")
		m.relayout()
		return m.startGoalPrompt(goal.FormatGoalResumePrompt(snap.Objective))
	}

	objective, budget, err := goal.ParseObjective(args)
	if err != nil {
		m.transcript.addSystem("pigo: " + err.Error())
		m.relayout()
		return m, nil
	}
	if strings.TrimSpace(objective) == "" {
		m.transcript.addSystem("usage: /goal [--tokens N] <objective> | pause | resume | cancel | clear")
		m.relayout()
		return m, nil
	}
	if m.session.plan != nil && m.session.plan.Active() {
		m.session.plan.Exit()
		m.transcript.addSystem("(exited plan mode to run goal)")
	}
	m.session.goal.Start(goal.NewID(), objective, budget)
	if budget > 0 {
		m.transcript.addSystem(fmt.Sprintf("goal set (token budget %d): %s", budget, ui.OneLine(objective)))
	} else {
		m.transcript.addSystem("goal set: " + ui.OneLine(objective))
	}
	m.remoteEcho("\n> " + line + "\n")
	m.relayout()
	return m.startGoalPrompt(goal.FormatGoalStartPrompt(objective))
}

func (m Model) startGoalPrompt(prompt string) (tea.Model, tea.Cmd) {
	m.invalidatePrediction()
	m.prediction.prefill = ""
	if m.startGoalRunFn == nil {
		m.transcript.addSystem("(goal run not wired up)")
		return m, nil
	}
	m.invalidateRecap()
	m.statusLine.messages++
	ch, cmd := m.startGoalRunFn(prompt)
	m.runCh = ch
	m.running = true
	m.goalRunning = true
	m.runInterrupted = false
	m.runTurnError = ""
	m.runTools = 0
	m.statusBar.SetMode("goal")
	m.spinner.begin(time.Now(), m.thinkingLabel())
	m.relayout()
	return m, tea.Batch(cmd, m.tickSpinner(), m.workingStatus("Working toward goal"))
}

func splitCommandWord(s string) (head, rest string) {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		return s[:i], strings.TrimSpace(s[i+1:])
	}
	return s, ""
}
