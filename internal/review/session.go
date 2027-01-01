package review

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/workspace"
)

// Keep the last code task across conversational turns. A new question must
// neither replace its dirty starting point nor replay its automatic checks.
type task struct {
	review       *reviewPlan
	budget       reviewBudget
	standalone   *VerifyOptions
	goalID       string
	title        string
	contract     contract
	base         *workspace.Baseline
	baselineErr  string
	initialFiles string
	paths        map[string]bool
}

func (g *DeliveryGate) BeginRun(ctx context.Context) { g.BeginTask(ctx, "", "Code changes", true) }

func (g *DeliveryGate) BeginTask(ctx context.Context, session, title string, allowed bool) {
	g.Start(ctx, session, "", title, allowed)
}

// Start reuses the frozen baseline when an autonomous goal is resumed.
func (g *DeliveryGate) Start(ctx context.Context, session, goalID, title string, allowed bool) {
	t := &task{goalID: goalID, title: strings.Join(strings.Fields(title), " "), paths: map[string]bool{}}
	t.contract = taskContract(title)
	if allowed && g.cfg.Cwd != "" {
		var err error
		t.base, err = workspace.CaptureBaseline(ctx, g.cfg.Cwd, workspace.BaselineOptions{})
		if err != nil {
			t.baselineErr = err.Error()
			t.initialFiles = fingerprint(ctx, g.cfg.Cwd)
		} else {
			cfg, err := loadChecks(g.cfg.Cwd)
			if err != nil {
				t.baselineErr = err.Error()
			}
			t.contract.freeze(t.base.ID, t.title, cfg)
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if session != g.session {
		g.recent = nil
		g.lastReport = nil
		g.goalTask = nil
	}
	if goalID != "" {
		if g.goalTask != nil && g.goalTask.goalID == goalID {
			t = g.goalTask
		} else {
			g.goalTask = t
		}
	}
	g.session = session
	g.active = t
	g.allowed = allowed
	g.mutated = make(map[string]struct{})
	g.retries = 0
	g.lastCheckedDigest = ""
	g.lastOutcome = nil
}

// Deny records a policy refusal without starting a verifier or a subprocess.
func (g *DeliveryGate) Deny() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active == nil || g.cfg.ManualOnly || len(g.mutated) == 0 {
		return
	}
	g.recent = g.active
	g.lastOutcome = unknown(g.active, "trusted project and allowed bash tool required")
	g.lastReport = g.lastOutcome
}

func (g *DeliveryGate) EndRun(reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lastOutcome != nil {
		g.lastOutcome.Report += "\nRun ended: " + reason
	} else if g.active != nil && len(g.mutated) > 0 && !g.cfg.ManualOnly && reason != "settled" && reason != "terminated" {
		s := "Verification unassessed: " + reason
		g.lastOutcome = &GateOutcome{Verdict: "unassessed", Summary: s, Report: s}
		g.lastReport = g.lastOutcome
	}
}

const usage = "usage: /verify [--deep [--agent CONNECTION] | --diff | --last | --status]"

// Verify is the sole interactive entry point. It never returns a repair message.
func (g *DeliveryGate) Verify(ctx context.Context, session, line string, allowed, readOnly bool) string {
	return g.VerifyWithReviewer(ctx, session, line, allowed, readOnly, nil)
}

func (g *DeliveryGate) VerifyWithReviewer(ctx context.Context, session, line string, allowed, readOnly bool, reviewer Reviewer) string {
	args := strings.Fields(line)
	if len(args) < 1 || args[0] != "/verify" || len(args) > 2 {
		return usage
	}
	mode := "standard"
	if len(args) == 2 {
		switch args[1] {
		case "--status":
			auto := !g.cfg.ManualOnly
			adaptive := auto && g.cfg.Adaptive
			status := fmt.Sprintf("[review] enabled=%t level=%s adaptive=%t learn=%t", auto, g.cfg.Level, adaptive, adaptive && g.cfg.Learn)
			if readOnly {
				status += "\nRead-only plan mode: checks paused."
			}
			if !allowed {
				status += "\nChecks blocked: trusted project and allowed bash tool required."
			}
			return status
		case "--last":
			g.mu.Lock()
			defer g.mu.Unlock()
			r := g.lastReport
			if session != g.session || r == nil {
				return "No verification report in this session."
			}
			if r.fingerprint != "" && (r.task != g.recent || r.fingerprint != fingerprint(ctx, g.cfg.Cwd)) {
				return "STALE — historical evidence only. Run /verify again.\n" + r.Report
			}
			return r.Report
		case "--deep":
			mode = "thorough"
		case "--diff":
			mode = "diff"
		default:
			return usage
		}
	}
	if readOnly {
		return "Read-only plan mode: use /verify --last or /verify --status."
	}
	if !allowed {
		return "Verification unknown: trusted project and allowed bash tool required."
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if session != g.session || g.recent == nil {
		return "Verification unassessed: no recent code task in this session."
	}
	r := g.evaluate(ctx, g.recent, mode, false, reviewer)
	if r == nil {
		return "Verification unknown: no applicable checks."
	}
	g.lastReport = r
	return r.Report
}

// TrackReviewUsage charges only new automatic completions to the goal.
func (g *DeliveryGate) TrackReviewUsage(remaining int, charge func(int)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active != nil {
		g.active.budget = reviewBudget{remaining: remaining, charge: charge}
	}
}

// FollowUpMessages remains available to callers without a goal state machine.
func (g *DeliveryGate) FollowUpMessages(ctx context.Context, _ *agentcore.AgentContext) []agentcore.AgentMessage {
	return g.Deliver(ctx, true)
}

func (g *DeliveryGate) Deliver(ctx context.Context, canRepair bool) []agentcore.AgentMessage {
	g.mu.Lock()
	var notify func()
	defer func() {
		g.mu.Unlock()
		if notify != nil {
			notify()
		}
	}()
	if ctx.Err() != nil || g.active == nil {
		return nil
	}
	t := g.active
	for p := range g.mutated {
		t.paths[p] = true
	}
	if !g.allowed || t.base == nil {
		if len(t.paths) > 0 || (t.initialFiles != "" && t.initialFiles != fingerprint(ctx, g.cfg.Cwd)) {
			g.recent = t
			if !g.cfg.ManualOnly {
				g.lastOutcome = unknown(t, "no authorized Git baseline")
				g.lastReport = g.lastOutcome
			}
		}
		return nil
	}
	r := g.evaluate(ctx, t, g.cfg.Level, true, g.cfg.Reviewer)
	if r == nil || g.cfg.ManualOnly {
		return nil
	}
	g.lastOutcome = r
	g.lastReport = r
	if !canRepair || ctx.Err() != nil || r.Verdict != "violated" || g.retries >= g.cfg.MaxRetries {
		return nil
	}
	g.retries++
	if cb := g.onNotice; cb != nil {
		msg := fmt.Sprintf("delivery gate: %s — asking agent to fix (%d/%d)…", firstShortReason([]string{r.Summary}), g.retries, g.cfg.MaxRetries)
		notify = func() { cb(msg) }
	}
	prompt := r.remediationPrompt()
	return []agentcore.AgentMessage{agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent(prompt)}}}
}

func pathsOf(t *task) []string {
	paths := make([]string, 0, len(t.paths))
	for p := range t.paths {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}
