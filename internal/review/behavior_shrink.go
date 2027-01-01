package review

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type ShrinkReport struct {
	Version         int               `json:"version"`
	BaseCommit      string            `json:"base_commit"`
	TargetCommit    string            `json:"target_commit"`
	Verdict         string            `json:"verdict"`
	Summary         string            `json:"summary"`
	Runs            int               `json:"runs"`
	BudgetExhausted bool              `json:"budget_exhausted"`
	Inconclusive    int               `json:"inconclusive_trials"`
	Original        *BehaviorContract `json:"original,omitempty"`
	Minimized       *BehaviorContract `json:"minimized,omitempty"`
	Evidence        *BehaviorReport   `json:"evidence,omitempty"`
}

// scalarCandidates never changes the type, sign or arity. Try large
// deletions first, finishing with each single rune or integer unit.
func scalarCandidates(v any, yield func(any) bool) {
	switch x := v.(type) {
	case bool:
		if x {
			yield(false)
		}
	case json.Number:
		n, _ := x.Int64()
		if n == 0 || !yield(json.Number("0")) {
			return
		}
		for step := n / 2; step != 0; step /= 2 {
			if !yield(json.Number(strconv.FormatInt(n-step, 10))) {
				return
			}
		}
	case string:
		chars := []rune(x)
		for size := len(chars); size > 0; size /= 2 {
			for start := 0; start+size <= len(chars); start++ {
				if !yield(string(chars[:start]) + string(chars[start+size:])) {
					return
				}
			}
		}
	}
}

// isolateRegression chooses one proven regression in document order. Named
// observations have no editable input, so only the rule set is reduced.
func isolateRegression(contract *BehaviorContract, targets map[caseKey]bool) *BehaviorContract {
	for _, c := range contract.Cases {
		template, _ := c.template().render(c.Args, c.Expected)
		if targets[caseKey{template.criterion.ID, c.label()}] {
			return &BehaviorContract{Version: 1, Cases: []BehaviorCase{c}}
		}
	}
	for _, rule := range contract.Observations {
		if targets[caseKey{rule.Check, rule.Case}] {
			return &BehaviorContract{Version: 1, Observations: []ObservationRule{rule}}
		}
	}
	return nil
}

func ShrinkBehavior(ctx context.Context, opts BehaviorOptions, maxRuns int) (*ShrinkReport, error) {
	if opts.Contract == nil || maxRuns < 2 {
		return nil, fmt.Errorf("shrink requires --contract and at least two runs")
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultGateTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	base, target, err := behaviorEndpoints(ctx, opts)
	if err != nil {
		return nil, err
	}
	report := &ShrinkReport{Version: 1, BaseCommit: base.BaseCommit, TargetCommit: target.BaseCommit, Verdict: "unknown"}
	run := func(c *BehaviorContract) (*BehaviorReport, error) {
		trial := opts
		trial.Contract = c
		report.Runs++
		return compareBehavior(ctx, trial, base, target)
	}
	initial, err := run(opts.Contract)
	if err != nil {
		return nil, err
	}
	best := isolateRegression(opts.Contract, regressionTargets(initial))
	if best == nil {
		if initial.Passed {
			report.Verdict = "satisfied"
		}
		report.Summary = "No reproducible passing-before/failing-after case. " + initial.Summary
		report.Evidence = initial
		return report, nil
	}
	// Subsequent trials are single-rule drafts whose identity changes with the input.
	opts.Rule = ""
	report.Original = best
	if len(best.Cases) > 0 {
		// The fixed point is local to the scalar operations above. Never treat
		// a crash, missing test or changed baseline response as a smaller witness.
		seen := map[string]bool{}
		for {
			current := best.Cases[0]
			improved := false
			for i, value := range current.Args {
				scalarCandidates(value, func(smaller any) bool {
					c := current
					c.Args = slices.Clone(current.Args)
					c.Args[i] = smaller
					if _, ok := literal(smaller, sourceKind(c.Path)); !ok {
						return true
					}
					key := c.label()
					if seen[key] {
						return true
					}
					if report.Runs >= maxRuns-1 {
						report.BudgetExhausted = true
						return false
					}
					seen[key] = true
					candidate := &BehaviorContract{Version: 1, Cases: []BehaviorCase{c}}
					var result *BehaviorReport
					result, err = run(candidate)
					if err != nil {
						return false
					}
					if len(regressionTargets(result)) > 0 {
						best = candidate
						improved = true
						return false
					}
					if result.Verdict == "unknown" {
						report.Inconclusive++
					}
					return true
				})
				if err != nil {
					return nil, err
				}
				if improved || report.BudgetExhausted {
					break
				}
			}
			if !improved {
				break
			}
		}
	}
	// Always reserve a fresh execution for confirmation, even when a budget
	// ends the search. Never emit a contract for an unreproduced failure.
	final, err := run(best)
	if err != nil {
		return nil, err
	}
	report.Evidence = final
	if len(regressionTargets(final)) == 0 {
		report.Summary = "Regression did not reproduce on confirmation"
		return report, nil
	}
	report.Minimized = best
	report.Verdict = "violated"
	report.Summary = fmt.Sprintf("Confirmed reproducer after %d comparisons", report.Runs)
	if report.BudgetExhausted {
		report.Summary += " (budget exhausted, best so far)"
	}
	return report, nil
}

func (r *ShrinkReport) Text() string {
	var b strings.Builder
	fmt.Fprintln(&b, r.Summary)
	if r.Minimized != nil {
		if len(r.Original.Cases) > 0 {
			fmt.Fprintln(&b, "Original:", r.Original.Cases[0].label())
		}
		data, _ := json.Marshal(r.Minimized)
		fmt.Fprintln(&b, string(data))
		b.WriteString(r.Evidence.Text())
	}
	return b.String()
}
