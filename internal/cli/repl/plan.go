package repl

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/smallnest/pigo/internal/cli"
	"github.com/smallnest/pigo/internal/cli/goal"
	"github.com/smallnest/pigo/internal/runtime"
)

// runPlan handles /plan in the REPL:
//
//	/plan                         toggle read-only plan mode on/off
//	/plan on                      enable read-only plan mode
//	/plan off | exit | cancel     exit plan mode (retains draft for proceed/goal)
//	/plan status                  show current plan mode status
//	/plan proceed [notes]         exit plan mode and execute the approved plan
//	/plan goal [--tokens N] [n]   exit plan mode and run the plan as an autonomous /goal
//	/plan <task>                  enter plan mode and draft a read-only plan for <task>
func runPlan(setCancel func(context.CancelFunc), out io.Writer, deps *replDeps, line string) {
	if deps.plan == nil {
		deps.plan = runtime.NewPlanState()
	}
	args := strings.TrimSpace(strings.TrimPrefix(line, "/plan"))
	head, rest := splitFirstWord(args)

	switch head {
	case "":
		if deps.plan.Active() {
			deps.plan.Exit()
			fmt.Fprintln(out, "plan mode off — edits and commands are enabled again")
		} else {
			deps.plan.Enter("")
			fmt.Fprintln(out, "plan mode on (read-only) — mutating tools disabled until /plan proceed, /plan goal, or /plan off")
		}
	case "on":
		deps.plan.Enter(rest)
		if rest == "" {
			fmt.Fprintln(out, "plan mode on (read-only) — mutating tools disabled until /plan proceed, /plan goal, or /plan off")
			return
		}
		runREPLPromptTurn(setCancel, out, deps, runtime.FormatPlanPrompt(rest))
	case "off", "exit", "cancel":
		deps.plan.Exit()
		fmt.Fprintln(out, "plan mode off — edits and commands are enabled again")
	case "status":
		fmt.Fprintln(out, runtime.FormatPlanStatus(deps.plan.Snapshot()))
	case "proceed", "apply", "execute", "run":
		deps.plan.Exit()
		fmt.Fprintln(out, "plan approved — exiting plan mode and executing")
		runREPLPromptTurn(setCancel, out, deps, runtime.FormatPlanProceedPrompt(rest))
	case "goal":
		snap := deps.plan.Snapshot()
		deps.plan.Exit()
		notes, budget, err := goal.ParseObjective(rest)
		if err != nil {
			fmt.Fprintf(out, "pigo: %v\n", err)
			return
		}
		objective := runtime.FormatPlanGoalObjective(snap, notes)
		goalLine := "/goal " + objective
		if budget > 0 {
			goalLine = fmt.Sprintf("/goal --tokens %d %s", budget, objective)
		}
		fmt.Fprintln(out, "plan approved — switching to autonomous /goal mode")
		goal.RunGoal(setCancel, out, deps, goalLine)
	default:
		deps.plan.Enter(args)
		runREPLPromptTurn(setCancel, out, deps, runtime.FormatPlanPrompt(args))
	}
}

func runREPLPromptTurn(setCancel func(context.CancelFunc), out io.Writer, deps *replDeps, prompt string) {
	runCtx, cancel := context.WithCancel(context.Background())
	setCancel(cancel)
	preTurnLeaf := deps.curLeaf
	streamRun(runCtx, out, *deps, prompt)
	cancel()
	setCancel(nil)
	deps.header.Model = deps.live.Model
	deps.header.Provider = deps.live.ProviderName
	cli.PersistTurn(out, deps)
	deps.snap.Commit(preTurnLeaf, rewindLabel(prompt))
}

func splitFirstWord(s string) (head, rest string) {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		return s[:i], strings.TrimSpace(s[i+1:])
	}
	return s, ""
}
