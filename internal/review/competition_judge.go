package review

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// The judge owns the frozen acceptance plan. There is no model call, score,
// ordering preference, or candidate-supplied command in the decision step.
type competitionJudge struct {
	deprecated, retired []string
	property            bool
	base                *workspace.Baseline
	scope               string
	plan                verification.ValidationPlan
	cases               []BehaviorCase
	rules               []ObservationRule
	gaps                []string
	before              competitionRun
}

// freeze selects checks strictly from the base, before any trial executes.
func (j *competitionJudge) freeze(ctx context.Context, cwd string, approve, deep bool, contract *BehaviorContract, planID func([]verification.Criterion) string) error {
	if contract != nil {
		if err := contract.validate(); err != nil {
			return err
		}
		active, deprecated, retired := contract.activeRules()
		j.deprecated, j.retired = deprecated, retired
		j.cases, j.rules = active.Cases, active.Observations
		if len(j.cases)+len(j.rules) == 0 {
			return fmt.Errorf("all contract rules retired")
		}
	}
	return withVerificationTree(ctx, j.base, func(tree string) error {
		root := filepath.Join(tree, j.scope)
		if err := validateWorkDir(tree, root); err != nil {
			return err
		}
		checks, gaps, err := suitePlan(ctx, root, j.scope, cwd, approve, deep)
		if err != nil {
			return err
		}
		if len(checks) == 0 && len(j.cases) == 0 && !j.property {
			gaps = append(gaps, "no project checks selected")
		}
		j.plan = verification.ValidationPlan{ID: planID(checks), Criteria: checks}
		j.gaps = gaps
		return nil
	})
}

type competitionRun struct {
	checks []verification.Evidence
	probes [][]verification.Evidence
}

func (j *competitionJudge) observe(ctx context.Context, snap *workspace.Baseline, patch string) (competitionRun, error) {
	var run competitionRun
	if len(j.plan.Criteria) > 0 {
		var err error
		run.checks, err = runChecks(ctx, snap, j.scope, j.base.ID, j.plan, patch, nil)
		if err != nil {
			return run, err
		}
	}
	for _, item := range j.cases {
		ev, err := item.execute(ctx, snap, j.scope, j.base.ID, j.plan.ID, patch)
		if err != nil {
			return run, err
		}
		run.probes = append(run.probes, ev)
		run.checks = append(run.checks, ev...)
	}
	return run, nil
}

func (j *competitionJudge) assess(c *Competitor, after competitionRun) {
	r := BehaviorReport{BaselineChecks: j.before.checks, Checks: after.checks, Gaps: slices.Clone(j.gaps)}
	bound := func(items []verification.Evidence, snapshot, patch string) bool {
		for _, e := range items {
			if e.BaseSnapshotID != j.base.ID || e.CandidateSnapshotID != snapshot || e.ValidationPlanID != j.plan.ID || e.PatchDigest != patch || e.Provenance != verification.ProvenanceRuntimeObserved {
				return false
			}
		}
		return true
	}
	if !bound(r.BaselineChecks, j.base.ID, "commit/"+j.base.BaseCommit) || !bound(r.Checks, c.Snapshot, c.PatchDigest) {
		c.Reason = "missing runtime provenance or mismatched evidence binding"
		return
	}
	r.compareEvidence(j.plan, j.base.ID, c.Snapshot, map[string]string{})
	// Preserve every unrelated test when an observation rule explicitly allows
	// a change. V3 diff normally discards these when selecting just one rule.
	if len(j.rules) > 0 {
		selected := BehaviorReport{Deltas: r.Deltas}
		selected.applyRules(j.rules)
		keys := map[caseKey]bool{}
		for _, rule := range j.rules {
			keys[caseKey{rule.Check, rule.Case}] = true
		}
		r.Deltas = slices.DeleteFunc(r.Deltas, func(d BehaviorDelta) bool { return keys[caseKey{d.Check, d.Case}] })
		r.Deltas = append(r.Deltas, selected.Deltas...)
	}
	for i, item := range j.cases {
		test, _ := item.template().render(item.Args, item.Expected)
		a, b := j.before.probes[i], after.probes[i]
		old, now := test.state(a, j.plan.ID, j.base.ID), test.state(b, j.plan.ID, c.Snapshot)
		if len(a) == 1 && len(b) == 1 && !sameExecution(a[0], b[0]) {
			now = "unknown"
		}
		d := BehaviorDelta{RuleID: item.id(), Check: test.criterion.ID, Case: item.label(), Before: old, After: now, Kind: behaviorKind(old, now)}
		if old == "unknown" || now == "unknown" {
			r.Gaps = append(r.Gaps, item.label()+": target absent, unsupported or comparison did not complete in the same environment")
		}
		if now == "fail" {
			d.Kind = "contract_violation"
		}
		r.Deltas = append(r.Deltas, d)
	}
	// Unlike a two-revision diff, a persistent assertion failure is also a
	// disqualifier. An unavailable runner is not an assertion failure.
	failed := false
	for _, d := range r.Deltas {
		if d.After == "fail" {
			failed = true
		}
	}
	for _, e := range r.Checks {
		if !e.IsEffectivePass(c.Snapshot) && !failed {
			r.Gaps = append(r.Gaps, fmt.Sprintf("%s: %s", e.CriterionID, evSummary(e)))
		}
	}
	r.finish()
	c.Verdict, c.Deltas, c.Gaps = r.Verdict, r.Deltas, r.Gaps
	if failed {
		c.Verdict = "violated"
	}
}
