// This file implements the /goal command (mirrors Antigravity / pi-goal
// autonomous goal mode): given a high-level objective, pigo runs the agent
// autonomously — re-prompting it turn after turn from the loop's follow-up seam
// with an Antigravity-style deliverable-to-evidence audit reminder — until the
// model declares the goal done (goal_complete), reports a true impasse
// (goal_blocked), the user cancels it (/goal cancel|stop), or a safety guard
// (max turns / no-progress) or token budget stops it.
//
// /goal is intercepted in the REPL and TUI loops rather than routed through a
// slash Action closure because it must run agent streams and mutate shared
// context/goal state. Shared parsing, tool/reminder wiring, and formatting
// helpers are exported here so both front-ends share one implementation.
package goal

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/cli"
	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/cli/ui"
	"github.com/smallnest/pigo/internal/compaction"
	"github.com/smallnest/pigo/internal/hooks"
	"github.com/smallnest/pigo/internal/programstatus"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/runtime"
	"github.com/smallnest/pigo/internal/trust"
)

// goalMaxAutomaticTurns caps how many autonomous continuations a single /goal
// run will issue before pausing, a runaway guard (mirrors pi-goal's automaticTurns).
const goalMaxAutomaticTurns = 25

// goalMaxNoProgress pauses the run after this many consecutive tool-free
// continuations, so a model looping without acting cannot spin forever (mirrors
// pi-goal's noProgressTurns).
const goalMaxNoProgress = 3

// RunGoal parses and dispatches a /goal invocation in the REPL. setCancel
// publishes the active run's cancel func so the REPL's SIGINT handler can
// interrupt an autonomous run (same plumbing as a normal turn).
func RunGoal(setCancel func(context.CancelFunc), out io.Writer, host cli.Host, line string) {
	args := strings.TrimSpace(strings.TrimPrefix(line, "/goal"))

	switch args {
	case "", "status":
		printGoalStatus(out, host.Goal())
		return
	case "clear":
		host.Goal().Clear()
		fmt.Fprintln(out, "goal cleared")
		return
	case "pause":
		snap := host.Goal().Snapshot()
		if snap.Status != agenttool.GoalActive && snap.Status != agenttool.GoalPaused {
			fmt.Fprintln(out, "no active goal to pause")
			return
		}
		host.Goal().SetStatus(agenttool.GoalPaused)
		fmt.Fprintln(out, "goal paused — run /goal resume to continue")
		return
	case "cancel", "stop":
		snap := host.Goal().Snapshot()
		if snap.Status != agenttool.GoalActive && snap.Status != agenttool.GoalPaused && snap.Status != agenttool.GoalBudgetLimited {
			fmt.Fprintln(out, "no active goal to cancel")
			return
		}
		host.Goal().MarkCancelled()
		fmt.Fprintln(out, "goal cancelled")
		return
	case "resume":
		snap := host.Goal().Snapshot()
		if snap.Status != agenttool.GoalPaused && snap.Status != agenttool.GoalBudgetLimited {
			fmt.Fprintln(out, "no paused goal to resume")
			return
		}
		host.Goal().Resume()
		fmt.Fprintf(out, "resuming goal: %s\n", ui.OneLine(snap.Objective))
		runGoalLoop(setCancel, out, host, FormatGoalResumePrompt(snap.Objective))
		return
	}

	// Otherwise args is a new objective, optionally prefixed with --tokens N.
	objective, budget, err := ParseObjective(args)
	if err != nil {
		fmt.Fprintf(out, "pigo: %v\n", err)
		return
	}
	if strings.TrimSpace(objective) == "" {
		fmt.Fprintln(out, "usage: /goal [--tokens N] <objective> | pause | resume | cancel | clear")
		return
	}
	host.Goal().Start(NewID(), objective, budget)
	if budget > 0 {
		fmt.Fprintf(out, "goal set (token budget %d): %s\n", budget, ui.OneLine(objective))
	} else {
		fmt.Fprintf(out, "goal set: %s\n", ui.OneLine(objective))
	}
	runGoalLoop(setCancel, out, host, FormatGoalStartPrompt(objective))
}

// NewID returns a short unique id for a goal.
func NewID() string { return newGoalID() }

func newGoalID() string { return "goal-" + strconv.FormatInt(time.Now().UnixNano(), 36) }

// ParseObjective splits an optional leading "--tokens N" flag from the
// objective text. N accepts a bare integer or a k/m suffix (100k, 1m).
func ParseObjective(args string) (objective string, budget int, err error) {
	return parseGoalObjective(args)
}

func parseGoalObjective(args string) (objective string, budget int, err error) {
	rest := args
	if strings.HasPrefix(rest, "--tokens") {
		rest = strings.TrimSpace(strings.TrimPrefix(rest, "--tokens"))
		// The value is the next whitespace-delimited token.
		var valTok string
		if i := strings.IndexAny(rest, " \t"); i >= 0 {
			valTok = rest[:i]
			rest = strings.TrimSpace(rest[i+1:])
		} else {
			valTok = rest
			rest = ""
		}
		budget, err = parseTokenBudget(valTok)
		if err != nil {
			return "", 0, err
		}
	}
	return rest, budget, nil
}

// parseTokenBudget parses a token count with an optional k/m (×1000/×1000000)
// suffix, case-insensitive. It rejects a non-positive or malformed value.
func parseTokenBudget(s string) (int, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, fmt.Errorf("--tokens requires a value (e.g. --tokens 100k)")
	}
	mult := 1
	switch {
	case strings.HasSuffix(s, "k"):
		mult = 1000
		s = strings.TrimSuffix(s, "k")
	case strings.HasSuffix(s, "m"):
		mult = 1000000
		s = strings.TrimSuffix(s, "m")
	}
	n, convErr := strconv.Atoi(s)
	if convErr != nil || n <= 0 {
		return 0, fmt.Errorf("invalid --tokens value %q (want a positive number, optionally with k/m)", s)
	}
	return n * mult, nil
}

// FormatGoalStartPrompt builds the user-role message recorded when a new goal
// starts so the objective is durable in the conversation history even on a
// fresh session.
func FormatGoalStartPrompt(objective string) string {
	return "Autonomous goal (keep working until every deliverable is verified complete):\n\n" +
		strings.TrimSpace(objective) +
		"\n\nWork autonomously without pausing for confirmation between steps. Before calling goal_complete, verify every deliverable against concrete evidence (file contents, test runs, build logs). Call goal_blocked only if you hit a true impasse with concrete evidence."
}

// FormatGoalResumePrompt builds the user-role prompt sent when resuming a
// paused or budget-limited goal.
func FormatGoalResumePrompt(objective string) string {
	return "Resume working autonomously toward this goal:\n\n" +
		strings.TrimSpace(objective) +
		"\n\nAudit what is already done against the working tree and tests, finish any remaining work, and call goal_complete only once every deliverable is verified with concrete evidence."
}

// FormatContinuation builds the Antigravity-style stop-hook reminder injected
// by GetFollowUpMessages whenever the agent settles while the goal is active.
func FormatContinuation(snap agenttool.GoalSnapshot) string {
	elapsed := "0s"
	if !snap.StartedAt.IsZero() {
		elapsed = time.Since(snap.StartedAt).Round(time.Second).String()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Goal continuation #%d (elapsed %s) — the active goal is not yet marked complete.\n", snap.Iterations, elapsed)
	if obj := strings.TrimSpace(snap.Objective); obj != "" {
		fmt.Fprintf(&b, "\nObjective: %s\n", obj)
	}
	b.WriteString("\nBefore finishing:\n")
	b.WriteString("1. Re-read the objective and map every deliverable to concrete evidence (actual file contents, test output, build logs).\n")
	b.WriteString("2. If any deliverable is incomplete, untested, or failing, continue fixing and verifying it now — do not ask the user whether to continue.\n")
	b.WriteString("3. When every deliverable is verifiably met, call goal_complete with a concise evidence-backed summary.\n")
	b.WriteString("4. If you hit a true impasse you cannot resolve, call goal_blocked with concrete evidence.")
	return b.String()
}

// GoalFollowUpDecision decides, from a goal snapshot, whether the autonomous
// loop should issue another continuation turn.
func GoalFollowUpDecision(snap agenttool.GoalSnapshot) (cont bool, terminal agenttool.GoalStatus) {
	return goalFollowUpDecision(snap)
}

func goalFollowUpDecision(snap agenttool.GoalSnapshot) (cont bool, terminal agenttool.GoalStatus) {
	switch snap.Status {
	case agenttool.GoalComplete, agenttool.GoalBlocked, agenttool.GoalCancelled:
		// A goal tool or user cancellation already ended the run; nothing to continue.
		return false, agenttool.GoalIdle
	}
	if snap.TokenBudget > 0 && snap.TokensUsed >= snap.TokenBudget {
		return false, agenttool.GoalBudgetLimited
	}
	if snap.Iterations >= goalMaxAutomaticTurns {
		return false, agenttool.GoalPaused
	}
	if snap.NoProgress >= goalMaxNoProgress {
		return false, agenttool.GoalPaused
	}
	return true, agenttool.GoalIdle
}

// runGoalLoop drives the autonomous goal run in the REPL.
func runGoalLoop(setCancel func(context.CancelFunc), out io.Writer, host cli.Host, startPrompt string) {
	goalReg := GoalToolRegistry(host.Registry(), host.Goal())
	reminders := GoalReminders(host.Reminders(), host.Registry(), host.Goal())
	status := hostStatus(host)

	if strings.TrimSpace(startPrompt) != "" {
		host.AgentCtx().Messages = append(host.AgentCtx().Messages, agentcore.UserMessage{
			RoleField: agentcore.RoleUser,
			Content:   agentcore.ContentList{agentcore.NewTextContent(startPrompt)},
		})
	}

	runCtx, cancel := context.WithCancel(context.Background())
	if status != nil {
		runCtx = programstatus.WithReporter(runCtx, status)
		status.Working("Working toward goal")
	}
	setCancel(cancel)
	defer func() {
		cancel()
		setCancel(nil)
	}()

	// lastSeen tracks how many messages we have already accounted for, so each
	// settle folds in only the assistant turns produced since the previous one:
	// their output tokens (budget) and whether any tool ran (no-progress guard).
	lastSeen := len(host.AgentCtx().Messages)

	cfg := runtime.RunConfig{
		LoopConfig: runtime.LoopConfig{
			Model:          host.Live().Model,
			Provider:       host.Live().ProviderName,
			ThinkingLevel:  host.Live().ThinkingLevel,
			Stream:         provider.StreamFnFromProvider(host.Live().Provider),
			GetAPIKey:      host.Creds().GetAPIKey,
			ContextWindow:  host.Live().ContextWindow,
			Compaction:     compaction.DefaultCompactionSettings,
			TransformTools: GoalToolTransformer(host.Goal()),
		},
		Batch: agenttool.BatchConfig{
			ToolExecutorConfig: agenttool.ToolExecutorConfig{
				Registry:       goalReg,
				BeforeToolCall: trust.BeforeToolCall(host.Trust(), host.Cwd(), host.Input(), out, host.ConfirmMu()),
			},
		},
		Reminders: reminders,
		GetFollowUpMessages: func(ctx context.Context, agentCtx *agentcore.AgentContext) []agentcore.AgentMessage {
			if lastSeen > len(agentCtx.Messages) {
				lastSeen = len(agentCtx.Messages)
			}
			outputTokens, hadTool := GoalTurnActivity(agentCtx.Messages[lastSeen:])
			lastSeen = len(agentCtx.Messages)
			host.Goal().RecordIteration(outputTokens, hadTool)

			snap := host.Goal().Snapshot()
			cont, terminal := GoalFollowUpDecision(snap)
			if !cont {
				if terminal != agenttool.GoalIdle {
					host.Goal().SetStatus(terminal)
				}
				return nil
			}
			return []agentcore.AgentMessage{agentcore.UserMessage{
				RoleField: agentcore.RoleUser,
				Content:   agentcore.ContentList{agentcore.NewTextContent(FormatContinuation(snap))},
			}}
		},
	}

	if d := host.Dispatcher(); d != nil {
		run.InstallSeams(&cfg, d, host.HookDeps())
	}

	WireDelivery(runCtx, host, &cfg, &lastSeen, func(msg string) { fmt.Fprintln(out, msg) })
	stream := runtime.StartRun(runCtx, host.AgentCtx(), cfg)
	err := drainGoalStream(runCtx, out, host, stream)
	snap := host.Goal().Snapshot()
	if status != nil {
		switch {
		case err != nil && runCtx.Err() != nil:
			status.Idle("Goal paused")
		case err != nil:
			status.Error(err.Error())
		case snap.Status == agenttool.GoalComplete:
			msg := "Goal complete"
			if snap.Summary != "" {
				msg += ": " + snap.Summary
			}
			status.Done(msg)
		case snap.Status == agenttool.GoalBlocked:
			msg := "Goal blocked"
			if snap.BlockReason != "" {
				msg += ": " + snap.BlockReason
			}
			status.Blocked(programstatus.KindQuestion, msg)
		case snap.Status == agenttool.GoalCancelled:
			status.Idle("Goal cancelled")
		case snap.Status == agenttool.GoalPaused || snap.Status == agenttool.GoalBudgetLimited:
			status.Idle("Goal paused")
		default:
			status.Done("Goal finished")
		}
	}

	printGoalOutcome(out, snap)
	if gate := host.Verification(); gate != nil && gate.LastSummary() != "" {
		fmt.Fprintln(out, gate.LastSummary())
	}
	cli.PersistTurn(out, host)
}

func hostStatus(host cli.Host) *programstatus.Reporter {
	if h, ok := host.(cli.ProgramStatusHost); ok {
		return h.ProgramStatus()
	}
	return nil
}

// GoalToolRegistry returns a registry holding every tool from base plus the two
// goal-control tools, leaving base unchanged.
func GoalToolRegistry(base *agenttool.ToolRegistry, state *agenttool.GoalState) *agenttool.ToolRegistry {
	reg := agenttool.NewToolRegistry()
	if base != nil {
		for _, t := range base.List() {
			_ = reg.Register(t)
		}
	}
	_ = reg.Register(&agenttool.GoalCompleteTool{State: state})
	_ = reg.Register(&agenttool.GoalBlockedTool{State: state})
	return reg
}

// GoalToolTransformer returns a TransformTools function that exposes
// goal_complete and goal_blocked alongside the input tools without mutating
// the input slice or duplicating already-present entries.
func GoalToolTransformer(state *agenttool.GoalState) func([]agentcore.AgentTool) []agentcore.AgentTool {
	return func(tools []agentcore.AgentTool) []agentcore.AgentTool {
		out := make([]agentcore.AgentTool, 0, len(tools)+2)
		var hasComplete, hasBlocked bool
		for _, t := range tools {
			if t == nil {
				continue
			}
			switch t.Name() {
			case "goal_complete":
				hasComplete = true
			case "goal_blocked":
				hasBlocked = true
			}
			out = append(out, t)
		}
		if !hasComplete {
			out = append(out, &agenttool.GoalCompleteTool{State: state})
		}
		if !hasBlocked {
			out = append(out, &agenttool.GoalBlockedTool{State: state})
		}
		return out
	}
}

// GoalReminders clones base (preserving date, memory, and hook reminders) and
// registers GoalReminderProvider.
func GoalReminders(base *runtime.ReminderRegistry, _ *agenttool.ToolRegistry, state *agenttool.GoalState) *runtime.ReminderRegistry {
	reg := base.Clone()
	reg.Register(&runtime.GoalReminderProvider{State: state})
	return reg
}

// GoalTurnActivity sums output tokens across assistant messages in tail and
// reports whether any tool ran in that window.
func GoalTurnActivity(tail []agentcore.AgentMessage) (outputTokens int, hadTool bool) {
	return goalTurnActivity(tail)
}

func goalTurnActivity(tail []agentcore.AgentMessage) (outputTokens int, hadTool bool) {
	for _, m := range tail {
		switch msg := m.(type) {
		case agentcore.AssistantMessage:
			if msg.Usage != nil {
				outputTokens += msg.Usage.OutputTokens
			}
			if len(msg.ToolCalls()) > 0 {
				hadTool = true
			}
		case agentcore.ToolResultMessage:
			hadTool = true
		}
	}
	return outputTokens, hadTool
}

func chainGoalEvent(host cli.Host) func(agentcore.AgentEvent) {
	notifier := host.NotifierHandle()
	d := host.Dispatcher()
	if d == nil {
		return notifier
	}
	deps := host.HookDeps()
	hookEvent := hooks.NewHookNotifier(d, deps.SessionID, deps.ProjectDir, deps.TranscriptPath).Handle
	if notifier == nil {
		return hookEvent
	}
	return func(ev agentcore.AgentEvent) {
		notifier(ev)
		hookEvent(ev)
	}
}

func drainGoalStream(ctx context.Context, out io.Writer, host cli.Host, stream *runtime.LoopEventStream) error {
	var reply strings.Builder
	flushReply := func() {
		if reply.Len() == 0 {
			return
		}
		rendered := ui.RenderMarkdown(reply.String())
		fmt.Fprint(out, rendered)
		if !strings.HasSuffix(rendered, "\n") {
			fmt.Fprintln(out)
		}
		reply.Reset()
	}
	_, err := runtime.DrainStream(ctx, stream, runtime.StreamHandler{
		OnEvent: chainGoalEvent(host),
		OnText: func(delta string) {
			reply.WriteString(delta)
		},
		OnTurnEnd: func(msg agentcore.AssistantMessage, results []agentcore.ToolResultMessage) {
			flushReply()
			for _, c := range msg.ToolCalls() {
				fmt.Fprintf(out, "  %s %s\n", ui.Colorize(ui.Enabled(), ui.Green, "→ tool:"), ui.ToolCallLabel(c))
			}
			for _, tr := range results {
				ui.RenderToolResult(out, tr)
			}
		},
	})
	flushReply()
	if err != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(out, "^C interrupted — goal paused (run /goal resume to continue)")
			host.Goal().SetStatus(agenttool.GoalPaused)
		} else {
			fmt.Fprintf(out, "error: %v\n", err)
		}
	}
	return err
}

// FormatOutcome returns a one-line summary banner for a settled goal state, or
// "" when the goal is idle or still active.
func FormatOutcome(snap agenttool.GoalSnapshot) string {
	switch snap.Status {
	case agenttool.GoalComplete:
		return "goal complete: " + snap.Summary
	case agenttool.GoalBlocked:
		return "goal blocked: " + snap.BlockReason
	case agenttool.GoalCancelled:
		return "goal cancelled"
	case agenttool.GoalBudgetLimited:
		return fmt.Sprintf("goal paused — token budget reached (%d / %d). Run /goal resume to continue.",
			snap.TokensUsed, snap.TokenBudget)
	case agenttool.GoalPaused:
		return fmt.Sprintf("goal paused after %d turns. Run /goal resume to continue, or /goal clear to drop it.",
			snap.Iterations)
	default:
		return ""
	}
}

func printGoalOutcome(out io.Writer, snap agenttool.GoalSnapshot) {
	color := ui.Enabled()
	switch snap.Status {
	case agenttool.GoalComplete:
		fmt.Fprintf(out, "%s %s\n", ui.Colorize(color, ui.Green, "✓"), FormatOutcome(snap))
	case agenttool.GoalBlocked:
		fmt.Fprintf(out, "%s %s\n", ui.Colorize(color, ui.Red, "⚠"), FormatOutcome(snap))
	case agenttool.GoalCancelled:
		fmt.Fprintf(out, "%s %s\n", ui.Colorize(color, ui.Dim, "⊘"), FormatOutcome(snap))
	case agenttool.GoalBudgetLimited, agenttool.GoalPaused:
		fmt.Fprintf(out, "%s %s\n", ui.Colorize(color, ui.Yellow, "⏸"), FormatOutcome(snap))
	}
}

// FormatStatus renders a multi-line summary of the current goal state.
func FormatStatus(snap agenttool.GoalSnapshot) string {
	if snap.Status == agenttool.GoalIdle {
		return "no goal set — run /goal <objective> to start one"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "goal:       %s\n", snap.Objective)
	fmt.Fprintf(&b, "status:     %s\n", snap.Status)
	fmt.Fprintf(&b, "iterations: %d", snap.Iterations)
	if snap.TokenBudget > 0 {
		fmt.Fprintf(&b, "\ntokens:     %d / %d", snap.TokensUsed, snap.TokenBudget)
	} else {
		fmt.Fprintf(&b, "\ntokens:     %d (no budget)", snap.TokensUsed)
	}
	if !snap.StartedAt.IsZero() {
		fmt.Fprintf(&b, "\nelapsed:    %s", time.Since(snap.StartedAt).Round(time.Second))
	}
	if snap.Summary != "" {
		fmt.Fprintf(&b, "\nsummary:    %s", snap.Summary)
	}
	if snap.BlockReason != "" {
		fmt.Fprintf(&b, "\nblocked:    %s", snap.BlockReason)
	}
	return b.String()
}

func printGoalStatus(out io.Writer, goal *agenttool.GoalState) {
	fmt.Fprintln(out, FormatStatus(goal.Snapshot()))
}

// WireDelivery keeps goal completion independent from the follow-up hook,
// which terminating tools intentionally bypass.
func WireDelivery(ctx context.Context, h cli.Host, cfg *runtime.RunConfig, lastSeen *int, notice func(string)) {
	gate := h.Verification()
	if gate == nil {
		return
	}
	gate.SetOnNotice(notice)
	state := h.Goal()
	snap := state.Snapshot()
	cli.WireDelivery(ctx, h, cfg, snap.Objective, snap.ID)
	deliver := cfg.BeforeDelivery
	cfg.BeforeDelivery = func(ctx context.Context, ac *agentcore.AgentContext, terminated bool) []agentcore.AgentMessage {
		if state.Snapshot().Status != agenttool.GoalComplete {
			return nil
		}
		if terminated {
			if *lastSeen > len(ac.Messages) {
				*lastSeen = 0
			}
			tokens, activity := GoalTurnActivity(ac.Messages[*lastSeen:])
			*lastSeen = len(ac.Messages)
			state.RecordIteration(tokens, activity)
		}
		snap := state.Snapshot()
		if snap.TokenBudget > 0 && snap.TokensUsed >= snap.TokenBudget {
			state.SetStatus(agenttool.GoalBudgetLimited)
			return nil
		}
		if snap.Iterations >= goalMaxAutomaticTurns {
			state.SetStatus(agenttool.GoalPaused)
			return nil
		}
		gate.TrackReviewUsage(max(0, snap.TokenBudget-snap.TokensUsed), state.RecordReviewTokens)
		msgs := deliver(ctx, ac, terminated)
		if snap.TokenBudget > 0 && state.Snapshot().TokensUsed >= snap.TokenBudget {
			state.SetStatus(agenttool.GoalBudgetLimited)
			return nil
		}
		if len(msgs) > 0 {
			state.SetStatus(agenttool.GoalActive)
		}
		if result := gate.LastOutcome(); result != nil && !result.Passed && state.Snapshot().Status == agenttool.GoalComplete {
			state.SetStatus(agenttool.GoalPaused)
		}
		return msgs
	}
	cfg.OnRunEnd = func(reason string) {
		switch state.Snapshot().Status {
		case agenttool.GoalBudgetLimited:
			reason = "budget"
		case agenttool.GoalCancelled:
			reason = "cancelled"
		}
		gate.EndRun(reason)
	}
}
