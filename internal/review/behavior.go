package review

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// BehaviorOptions selects two committed trees. An explicit contract selects
// only its cases, so an old release need not have a compatible test suite.
type BehaviorOptions struct {
	Cwd, Base, Target string
	Approve, Deep     bool
	Timeout           time.Duration
	Contract          *BehaviorContract
	Rule              string
}

type BehaviorReport struct {
	ContractRevision int                     `json:"contract_revision,omitempty"`
	Deprecated       []string                `json:"deprecated,omitempty"`
	Retired          []string                `json:"retired,omitempty"`
	Version          int                     `json:"version"`
	BaseCommit       string                  `json:"base_commit"`
	TargetCommit     string                  `json:"target_commit"`
	PlanID           string                  `json:"plan_id"`
	Verdict          string                  `json:"verdict"`
	Passed           bool                    `json:"passed"`
	Summary          string                  `json:"summary"`
	Deltas           []BehaviorDelta         `json:"deltas"`
	Timings          []CheckTiming           `json:"timings,omitempty"`
	Gaps             []string                `json:"gaps,omitempty"`
	BaselineChecks   []verification.Evidence `json:"baseline_checks"`
	Checks           []verification.Evidence `json:"checks"`
}

type BehaviorDelta struct {
	RuleID             string   `json:"rule_id,omitempty"`
	Expected           []string `json:"expected,omitempty"`
	Check              string   `json:"check"`
	Case               string   `json:"case"`
	Kind               string   `json:"kind"`
	Before             string   `json:"before"`
	After              string   `json:"after"`
	ObservationsBefore []string `json:"observations_before,omitempty"`
	ObservationsAfter  []string `json:"observations_after,omitempty"`
}

type CheckTiming struct {
	Check    string `json:"check"`
	BeforeMS int64  `json:"before_ms"`
	AfterMS  int64  `json:"after_ms"`
}

// DiffBehavior never resolves a moving ref twice or uses the checkout as a
// candidate. Both revisions must be trusted before calling it.
func DiffBehavior(ctx context.Context, opts BehaviorOptions) (*BehaviorReport, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = defaultGateTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	base, target, err := behaviorEndpoints(ctx, opts)
	if err != nil {
		return nil, err
	}
	return compareBehavior(ctx, opts, base, target)
}

func behaviorEndpoints(ctx context.Context, opts BehaviorOptions) (*workspace.Baseline, *workspace.Baseline, error) {
	base, err := workspace.CommitBaseline(ctx, opts.Cwd, opts.Base)
	if err != nil {
		return nil, nil, err
	}
	target, err := workspace.CommitBaseline(ctx, opts.Cwd, opts.Target)
	return base, target, err
}

func compareBehavior(ctx context.Context, opts BehaviorOptions, base, target *workspace.Baseline) (*BehaviorReport, error) {
	scope, err := moduleScope(base.RepoRoot, opts.Cwd)
	if err != nil {
		return nil, err
	}
	r := &BehaviorReport{Version: 1, BaseCommit: base.BaseCommit, TargetCommit: target.BaseCommit, Deltas: []BehaviorDelta{}}
	if opts.Rule != "" && opts.Contract == nil {
		return nil, fmt.Errorf("--rule requires --contract")
	}
	if opts.Contract != nil {
		if err := opts.Contract.validate(); err != nil {
			return nil, err
		}
		r.ContractRevision = max(1, opts.Contract.Revision)
		opts.Contract, r.Deprecated, r.Retired = opts.Contract.activeRules()
		if opts.Rule != "" {
			opts.Contract.Cases = slices.DeleteFunc(opts.Contract.Cases, func(c BehaviorCase) bool { return c.id() != opts.Rule })
			opts.Contract.Observations = slices.DeleteFunc(opts.Contract.Observations, func(o ObservationRule) bool { return o.id() != opts.Rule })
			if len(opts.Contract.Cases)+len(opts.Contract.Observations) == 0 {
				return nil, fmt.Errorf("unknown or retired rule %q", opts.Rule)
			}
		}
		if len(opts.Contract.Cases)+len(opts.Contract.Observations) == 0 {
			r.PlanID = behaviorPlanID(scope, opts.Contract)
			r.Gaps = append(r.Gaps, "all contract rules retired")
			r.finish()
			return r, nil
		}
	}
	if opts.Contract != nil && len(opts.Contract.Cases) > 0 {
		err = r.replayContract(ctx, opts.Contract, scope, base, target)
	} else {
		err = r.compareSuites(ctx, opts, scope, base, target)
		if err == nil && opts.Contract != nil {
			r.applyRules(opts.Contract.Observations)
		}
	}
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.finish()
	return r, nil
}

func behaviorPlanID(scope string, spec any) string {
	data, _ := json.Marshal([]any{"behavior.v1", filepath.ToSlash(scope), spec})
	return fmt.Sprintf("behavior-%x", sha256.Sum256(data))
}

// suitePlan reads only the trusted base tree. Callers decide whether a
// contract narrows the plan (diff) or augments it (competition).
func suitePlan(ctx context.Context, root, scope, cwd string, approve, deep bool) ([]verification.Criterion, []string, error) {
	cfg, err := loadChecks(root)
	if err != nil {
		return nil, nil, err
	}
	if cfg != nil {
		if err := cfg.authorize(cwd, approve, false); err != nil {
			return nil, nil, err
		}
		checks, _, _ := cfg.selectChecks(nil, true, deep)
		return checks, nil, nil
	}
	groups, err := workspaceProjects(ctx, root, scope)
	if err != nil {
		return nil, nil, err
	}
	mode := "standard"
	if deep {
		mode = "thorough"
	}
	checks, _, gaps := projectPlan(root, mode, groups)
	return checks, gaps, nil
}

func (r *BehaviorReport) compareSuites(ctx context.Context, opts BehaviorOptions, scope string, base, target *workspace.Baseline) error {
	// Plan once in the base worktree. Never load a candidate-supplied command
	// or silently authorize a historical configuration via today's checkout.
	var plan verification.ValidationPlan
	err := withVerificationTree(ctx, base, func(tree string) error {
		root := filepath.Join(tree, scope)
		if err := validateWorkDir(tree, root); err != nil {
			return err
		}
		var err error
		plan.Criteria, r.Gaps, err = suitePlan(ctx, root, scope, opts.Cwd, opts.Approve, opts.Deep || opts.Contract != nil && exists(root, checksPath))
		if err != nil {
			return err
		}
		if opts.Contract != nil {
			plan.Criteria = slices.DeleteFunc(plan.Criteria, func(c verification.Criterion) bool {
				return !slices.ContainsFunc(opts.Contract.Observations, func(rule ObservationRule) bool { return rule.Check == c.ID })
			})
		}
		plan.ID = behaviorPlanID(scope, []any{plan.Criteria, opts.Contract})
		r.PlanID = plan.ID
		r.BaselineChecks, err = runInTree(ctx, base, tree, scope, base.ID, plan, "commit/"+base.BaseCommit, nil)
		return err
	})
	if err != nil || len(plan.Criteria) == 0 {
		return err
	}
	paths, err := workspace.ChangedPaths(ctx, base, target)
	if err != nil {
		return err
	}
	unstable := map[string]string{}
	for _, path := range paths {
		rel, err := filepath.Rel(scope, filepath.FromSlash(path))
		if err != nil || !filepath.IsLocal(rel) || filepath.ToSlash(rel) == checksPath {
			continue
		}
		for _, c := range plan.Criteria {
			local, err := filepath.Rel(c.Dir, rel)
			if err != nil || !filepath.IsLocal(local) {
				continue
			}
			if testSource(filepath.ToSlash(rel)) || runnerChanged(filepath.ToSlash(rel), []verification.Criterion{c}) {
				if unstable[c.ID] == "" {
					unstable[c.ID] = fmt.Sprintf("test or runner changed (%s)", rel)
				}
			}
		}
	}
	r.Checks, err = runChecks(ctx, target, scope, base.ID, plan, "commit/"+target.BaseCommit, nil)
	if err != nil {
		return err
	}
	r.compareEvidence(plan, base.ID, target.ID, unstable)
	return nil
}

func sameExecution(a, b verification.Evidence) bool {
	return a.EnvironmentDigest == b.EnvironmentDigest && a.Executor == b.Executor && a.WorkingDir == b.WorkingDir && a.ToolchainVersion == b.ToolchainVersion && slices.Equal(a.Argv, b.Argv)
}

func namedGoFailure(e verification.Evidence) bool {
	l := e.Ledger
	return e.Status == verification.StatusFailed && e.ExitCode == 1 && l != nil &&
		len(l.FailedTests) > 0 && len(l.SkippedTests)+len(l.ErroredTests)+len(l.MissingTests) == 0 &&
		len(l.ExecutedTests) == len(l.PassedTests)+len(l.FailedTests) && !l.BuildFailed && !l.RaceDetected
}

// The normal suite already accounts for these failing assertions. A race-only
// failure or a different test set must still block a successful comparison.
func raceRepeatsFailure(race verification.Evidence, checks map[string]verification.Evidence) bool {
	regular := checks[strings.TrimSuffix(race.CriterionID, "/race")+"/go_test"]
	return regular.Executor == "go_test" && race.Executor == "race" &&
		namedGoFailure(regular) && namedGoFailure(race) &&
		slices.Equal(regular.Ledger.FailedTests, race.Ledger.FailedTests) &&
		slices.Equal(regular.Ledger.PassedTests, race.Ledger.PassedTests)
}

func (r *BehaviorReport) compareEvidence(plan verification.ValidationPlan, base, target string, unstable map[string]string) {
	index := func(items []verification.Evidence, snapshot string) map[string]verification.Evidence {
		m := map[string]verification.Evidence{}
		for _, ev := range items {
			if ev.CandidateSnapshotID != snapshot || ev.BaseSnapshotID != base || ev.ValidationPlanID != plan.ID || ev.Provenance != verification.ProvenanceRuntimeObserved {
				continue
			}
			if _, ok := m[ev.CriterionID]; ok {
				unstable[ev.CriterionID] = "duplicate execution evidence"
			}
			m[ev.CriterionID] = ev
		}
		return m
	}
	before, after := index(r.BaselineChecks, base), index(r.Checks, target)
	for _, c := range plan.Criteria {
		a, ok1 := before[c.ID]
		b, ok2 := after[c.ID]
		if !ok1 || !ok2 {
			r.Gaps = append(r.Gaps, c.ID+": missing execution evidence")
			continue
		}
		if !sameExecution(a, b) {
			r.Gaps = append(r.Gaps, c.ID+": execution environment or command changed")
			continue
		}
		r.Timings = append(r.Timings, CheckTiming{c.ID, a.FinishedAt.Sub(a.StartedAt).Milliseconds(), b.FinishedAt.Sub(b.StartedAt).Milliseconds()})
		if reason := unstable[c.ID]; reason != "" {
			r.Gaps = append(r.Gaps, c.ID+": "+reason)
			continue
		}
		switch c.Verifier {
		case "race":
			if !(a.IsEffectivePass(base) || raceRepeatsFailure(a, before)) || !(b.IsEffectivePass(target) || raceRepeatsFailure(b, after)) {
				r.Gaps = append(r.Gaps, fmt.Sprintf("%s: %s → %s", c.ID, a.Status, b.Status))
			}
			continue
		case "build", "python_compile", "node_lint", "node_typecheck", "node_build":
			if !a.IsEffectivePass(base) || !b.IsEffectivePass(target) {
				r.Gaps = append(r.Gaps, fmt.Sprintf("%s: %s → %s", c.ID, a.Status, b.Status))
			}
			continue
		}
		r.compareCheck(a, b)
	}
}

func (r *BehaviorReport) compareCheck(a, b verification.Evidence) {
	for _, ev := range []verification.Evidence{a, b} {
		if ev.Ledger == nil || len(ev.Ledger.ExecutedTests) == 0 || (ev.Status != verification.StatusPassed && !(ev.Status == verification.StatusFailed && len(ev.Ledger.FailedTests) > 0)) {
			r.Gaps = append(r.Gaps, fmt.Sprintf("%s (%s): no complete named results, %s", ev.CriterionID, ev.CandidateSnapshotID, evSummary(ev)))
		}
	}
	old := namedCases([]verification.Evidence{a}, a.ValidationPlanID, a.CandidateSnapshotID)
	now := namedCases([]verification.Evidence{b}, b.ValidationPlanID, b.CandidateSnapshotID)
	prev, next := observations([]verification.Evidence{a}), observations([]verification.Evidence{b})
	keys := map[caseKey]bool{}
	for k := range old {
		keys[k] = true
	}
	for k := range now {
		keys[k] = true
	}
	for k := range prev {
		keys[k] = true
	}
	for k := range next {
		keys[k] = true
	}
	for k := range keys {
		d := BehaviorDelta{Check: k.check, Case: strings.TrimPrefix(k.name, k.check+"/"), Before: old[k], After: now[k], ObservationsBefore: prev[k], ObservationsAfter: next[k]}
		// Unittest and TAP emit observation lines at suite scope, so never
		// attribute those observations to a particular test.
		if d.Before == "" && d.After == "" {
			if slices.Equal(prev[k], next[k]) {
				continue
			}
			d.Case = "(suite observations)"
			d.Kind = "changed"
		} else {
			d.Kind = behaviorKind(d.Before, d.After)
			if d.Kind == "unchanged" && !slices.Equal(prev[k], next[k]) {
				d.Kind = "changed"
			}
		}
		r.Deltas = append(r.Deltas, d)
	}
}

func behaviorKind(old, now string) string {
	switch {
	case old == "pass" && now == "fail":
		return "regression"
	case old == "fail" && now == "pass":
		return "fixed"
	case old == "fail" && now == "fail":
		return "persistent_failure"
	case old == "pass" && now == "pass":
		return "unchanged"
	case old == "":
		return "added"
	case now == "":
		return "missing"
	default:
		return "unknown"
	}
}

func (r *BehaviorReport) finish() {
	slices.SortFunc(r.Deltas, func(a, b BehaviorDelta) int {
		if a.Check != b.Check {
			return strings.Compare(a.Check, b.Check)
		}
		return strings.Compare(a.Case, b.Case)
	})
	if len(r.Deltas) == 0 {
		r.Gaps = append(r.Gaps, "no comparable behavior cases")
	}
	counts := map[string]int{}
	for _, d := range r.Deltas {
		counts[d.Kind]++
	}
	failures := counts["regression"] + counts["contract_violation"]
	unknown := len(r.Deltas) - failures - counts["fixed"] - counts["unchanged"] - counts["accepted"]
	switch {
	case failures > 0:
		r.Verdict = "violated"
	case unknown > 0 || len(r.Gaps) > 0:
		r.Verdict = "unknown"
	default:
		r.Verdict = "satisfied"
		r.Passed = true
	}
	r.Summary = fmt.Sprintf("Behavior [%s] · %d violations, %d fixed, %d unchanged, %d accepted, %d unresolved, %d gaps", r.Verdict, failures, counts["fixed"], counts["unchanged"], counts["accepted"], unknown, len(r.Gaps))
}

func (r *BehaviorReport) Text() string {
	var out strings.Builder
	fmt.Fprintf(&out, "%s\n%s → %s\n", r.Summary, r.BaseCommit, r.TargetCommit)
	if r.ContractRevision > 0 {
		fmt.Fprintf(&out, "Contract r%d\n", r.ContractRevision)
	}
	for _, id := range r.Deprecated {
		fmt.Fprintln(&out, "Deprecated (still enforced):", id)
	}
	for _, id := range r.Retired {
		fmt.Fprintln(&out, "Retired (skipped):", id)
	}
	for _, d := range r.Deltas {
		if d.Kind == "unchanged" {
			continue
		}
		fmt.Fprintf(&out, "[%s] %s/%s", d.Kind, d.Check, d.Case)
		if d.RuleID != "" {
			fmt.Fprintf(&out, " (%s)", d.RuleID)
		}
		if d.Before != "" || d.After != "" {
			fmt.Fprintf(&out, " %s → %s", d.Before, d.After)
		}
		if len(d.Expected) > 0 {
			fmt.Fprintf(&out, " expected %q", d.Expected)
		}
		if !slices.Equal(d.ObservationsBefore, d.ObservationsAfter) || len(d.Expected) > 0 {
			fmt.Fprintf(&out, " %q → %q", d.ObservationsBefore, d.ObservationsAfter)
		}
		out.WriteByte('\n')
	}
	for _, gap := range r.Gaps {
		fmt.Fprintln(&out, "Unknown:", gap)
	}
	for _, t := range r.Timings {
		fmt.Fprintf(&out, "Timing %s: %d → %d ms\n", t.Check, t.BeforeMS, t.AfterMS)
	}
	return out.String()
}
