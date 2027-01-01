package review

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/smallnest/pigo/internal/workspace"
)

type BisectStep struct {
	Commit string `json:"commit"`
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
}

type BisectReport struct {
	Hunks          []workspace.ChangeHunk `json:"hunks,omitempty"`
	HunksTruncated bool                   `json:"hunks_truncated,omitempty"`
	Reproducer     *ShrinkReport          `json:"reproducer,omitempty"`
	Version        int                    `json:"version"`
	BaseCommit     string                 `json:"base_commit"`
	TargetCommit   string                 `json:"target_commit"`
	PlanID         string                 `json:"plan_id"`
	Verdict        string                 `json:"verdict"`
	Summary        string                 `json:"summary"`
	Steps          []BisectStep           `json:"steps"`
	LastGood       string                 `json:"last_verified_good,omitempty"`
	FirstKnownBad  string                 `json:"first_known_bad,omitempty"`
	FirstBad       string                 `json:"first_bad,omitempty"`
	Subject        string                 `json:"subject,omitempty"`
	ChangedPaths   []string               `json:"changed_paths,omitempty"`
	Regressions    []BehaviorDelta        `json:"regressions,omitempty"`
}

// Anchor the search to regressions still present at TARGET. A different
// failing test halfway through the history must not move the bad boundary.
func regressionTargets(r *BehaviorReport) map[caseKey]bool {
	targets := map[caseKey]bool{}
	for _, d := range r.Deltas {
		if d.Before == "pass" && (d.Kind == "regression" || d.Kind == "contract_violation") && (len(d.Expected) == 0 || slices.Equal(d.ObservationsBefore, d.Expected)) {
			targets[caseKey{d.Check, d.Case}] = true
		}
	}
	return targets
}

func historyState(r *BehaviorReport, targets map[caseKey]bool) (string, []BehaviorDelta) {
	good := 0
	var failures []BehaviorDelta
	for _, d := range r.Deltas {
		if !targets[caseKey{d.Check, d.Case}] || d.Before != "pass" || len(d.Expected) > 0 && !slices.Equal(d.Expected, d.ObservationsBefore) {
			continue
		}
		switch d.Kind {
		case "regression", "contract_violation":
			failures = append(failures, d)
		case "unchanged":
			good++
		}
	}
	if len(failures) > 0 {
		return "bad", failures
	}
	if good == len(targets) {
		return "good", nil
	}
	return "unknown", nil
}

// BisectBehavior uses a detached tree per execution. It never writes Git's
// bisect state, changes HEAD or substitutes the next commit for an unknown.
func BisectBehavior(ctx context.Context, opts BehaviorOptions, maxSteps int) (*BisectReport, error) {
	if maxSteps < 1 {
		return nil, fmt.Errorf("max-steps must be positive")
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
	commits, err := workspace.FirstParentRange(ctx, base, target)
	if err != nil {
		return nil, err
	}
	end, err := compareBehavior(ctx, opts, base, target)
	if err != nil {
		return nil, err
	}
	r := &BisectReport{Version: 1, BaseCommit: base.BaseCommit, TargetCommit: target.BaseCommit, PlanID: end.PlanID, Verdict: "unknown"}
	targets := regressionTargets(end)
	if len(targets) == 0 {
		if end.Passed {
			r.Verdict = "satisfied"
		}
		r.Summary = "No confirmed new regression at target. " + end.Summary
		r.Steps = []BisectStep{{Commit: target.BaseCommit, State: end.Verdict, Detail: strings.Join(end.Gaps, "; ")}}
		return r, nil
	}
	_, r.Regressions = historyState(end, targets)
	last := len(commits) - 1
	states := map[int]string{0: "good", last: "bad"}
	r.Steps = []BisectStep{{Commit: base.BaseCommit, State: "good"}, {Commit: target.BaseCommit, State: "bad"}}
	test := func(i int) (string, error) {
		if state, ok := states[i]; ok {
			return state, nil
		}
		if len(states)-1 >= maxSteps {
			return "budget", nil
		}
		snap, err := workspace.CommitBaseline(ctx, opts.Cwd, commits[i])
		if err != nil {
			return "", err
		}
		result, err := compareBehavior(ctx, opts, base, snap)
		if err != nil {
			return "", err
		}
		if result.PlanID != r.PlanID {
			return "", fmt.Errorf("baseline plan changed during bisection")
		}
		state, failures := historyState(result, targets)
		step := BisectStep{Commit: snap.BaseCommit, State: state}
		if state == "unknown" {
			step.Detail = result.Summary + " " + strings.Join(result.Gaps, "; ")
		}
		if state == "bad" {
			r.Regressions = failures
		}
		states[i] = state
		r.Steps = append(r.Steps, step)
		return state, nil
	}
	low, high := 0, last
	for high-low > 1 {
		mid := low + (high-low)/2
		state, err := test(mid)
		if err != nil {
			return nil, err
		}
		if state == "bad" {
			high = mid
		} else if state == "good" {
			low = mid
		} else {
			break
		}
	}
	// An earlier regression may have been fixed and introduced again. Certify
	// the entire prefix before calling any commit the first one.
	verified := 0
	for i := 1; i < high; i++ {
		state, err := test(i)
		if err != nil {
			return nil, err
		}
		if state == "bad" {
			high = i
			break
		}
		if state == "budget" {
			break
		}
		if state == "good" && verified == i-1 {
			verified = i
		}
	}
	r.LastGood, r.FirstKnownBad = commits[verified], commits[high]
	if verified != high-1 {
		r.Summary = "Unresolved interval (unknown result or step budget): " + r.LastGood + " .. " + r.FirstKnownBad
		return r, nil
	}
	r.FirstBad = r.FirstKnownBad
	r.Verdict = "violated"
	prev, err := workspace.CommitBaseline(ctx, opts.Cwd, r.LastGood)
	if err != nil {
		return nil, err
	}
	bad, err := workspace.CommitBaseline(ctx, opts.Cwd, r.FirstBad)
	if err != nil {
		return nil, err
	}
	r.Subject, err = workspace.CommitSubject(ctx, bad)
	if err != nil {
		return nil, err
	}
	r.ChangedPaths, err = workspace.ChangedPaths(ctx, prev, bad)
	if err != nil {
		return nil, err
	}
	r.Hunks, r.HunksTruncated, err = workspace.ChangedHunks(ctx, prev, bad)
	if err != nil {
		return nil, err
	}
	r.Summary = fmt.Sprintf("First bad commit %s %q", r.FirstBad, r.Subject)
	return r, nil
}

func (r *BisectReport) Shrink(ctx context.Context, opts BehaviorOptions, runs int) error {
	if r.FirstBad == "" {
		return nil
	}
	if opts.Contract == nil {
		return fmt.Errorf("shrink requires --contract")
	}
	targets := map[caseKey]bool{}
	for _, d := range r.Regressions {
		targets[caseKey{d.Check, d.Case}] = true
	}
	opts.Contract = isolateRegression(opts.Contract, targets)
	opts.Base, opts.Target = r.LastGood, r.FirstBad
	var err error
	r.Reproducer, err = ShrinkBehavior(ctx, opts, runs)
	return err
}

func (r *BisectReport) Text() string {
	var s strings.Builder
	fmt.Fprintln(&s, r.Summary)
	for _, step := range r.Steps {
		fmt.Fprintf(&s, "[%s] %s %s\n", step.State, step.Commit, step.Detail)
	}
	for _, d := range r.Regressions {
		fmt.Fprintf(&s, "[%s] %s/%s\n", d.Kind, d.Check, d.Case)
	}
	for _, path := range r.ChangedPaths {
		fmt.Fprintf(&s, "  %q", path)
		for _, h := range r.Hunks {
			if h.Path == path {
				fmt.Fprintf(&s, "  -%d,%d +%d,%d", h.OldStart, h.OldLines, h.NewStart, h.NewLines)
			}
		}
		s.WriteByte('\n')
	}
	if r.HunksTruncated {
		s.WriteString("Only the first 200 hunks are shown.\n")
	}
	if r.FirstBad != "" {
		fmt.Fprintf(&s, "Inspect: git diff %s %s\n", r.LastGood, r.FirstBad)
	}
	if r.Reproducer != nil {
		s.WriteString(r.Reproducer.Text())
	}
	return s.String()
}
