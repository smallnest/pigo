package review

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// History must work even in plan mode. Do not shell out to Git or Go here.
func fingerprint(ctx context.Context, root string) string {
	h := sha256.New()
	fmt.Fprintln(h, runtime.Version(), verification.CheckEnvironment())
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", ".venv", "target":
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == ".git" {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintln(h, path, info.Size(), info.Mode(), info.ModTime().UnixNano())
		if kind := sourceKind(path); info.Mode().IsRegular() && kind != "" && kind != "other" && info.Size() <= 16<<20 {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			h.Write(b)
		}
		return nil
	})
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func unknown(t *task, reason string) *GateOutcome {
	s := "Verification unknown: " + reason
	r := newOutcome(t)
	r.Summary = s
	r.Report = s
	r.Verdict = "unknown"
	r.ExecutionError = true
	if t.base != nil {
		lines, _ := r.assess(t.contract, "", "", false)
		if len(lines) > 0 {
			r.Report += "\n" + strings.Join(lines, "\n")
		}
	}
	return r
}

// evaluate is shared by automatic delivery and explicit /verify. Only the
// caller of Deliver can schedule another model turn.
func (g *DeliveryGate) evaluate(ctx context.Context, t *task, mode string, auto bool, reviewer Reviewer) *GateOutcome {
	ctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()
	if t.base == nil {
		return unknown(t, "task has no saved baseline. "+t.baselineErr)
	}
	cwd := g.cfg.Cwd
	current, err := workspace.CaptureBaseline(ctx, cwd, workspace.BaselineOptions{})
	if err != nil {
		return unknown(t, err.Error())
	}
	if t.standalone == nil && current.BaseCommit != t.base.BaseCommit {
		g.recent = t
		return unknown(t, "HEAD changed during task")
	}
	if auto && len(t.paths) == 0 && current.ID == t.base.ID {
		return nil
	}
	scope, err := moduleScope(current.RepoRoot, cwd)
	if err != nil {
		return unknown(t, err.Error())
	}
	var ps *workspace.PatchSet
	if t.standalone != nil {
		ps, err = workspace.DiffFromCommit(ctx, t.base, current)
	} else {
		ps, err = workspace.DiffAgainstBaseline(ctx, t.base, current.RepoRoot, current.ID)
	}
	if err != nil {
		return unknown(t, err.Error())
	}
	scoped := ps.Changes[:0]
	for _, ch := range ps.Changes {
		inScope := false
		for _, path := range []string{ch.Path, ch.OldPath} {
			if path == "" {
				continue
			}
			local, err := filepath.Rel(scope, filepath.FromSlash(path))
			if err == nil && filepath.IsLocal(local) {
				t.paths[filepath.ToSlash(local)] = true
				inScope = true
			}
		}
		if inScope {
			scoped = append(scoped, ch)
		}
	}
	ps.Changes = scoped
	full := t.standalone != nil && t.standalone.Base == ""
	cfg, err := loadChecks(cwd)
	if err != nil {
		g.recent = t
		return unknown(t, err.Error())
	}
	digest := ""
	if cfg != nil {
		digest = cfg.digest
	}
	if t.baselineErr != "" || digest != t.contract.configDigest {
		g.recent = t
		return unknown(t, "verification config changed since task start. Review .pigo/verify.toml, run pigo verify --trust-config and start a new task")
	}
	var strategy *Strategy
	if auto && !g.cfg.ManualOnly && g.cfg.Adaptive {
		policy := classify(t.title, pathsOf(t), false, mode == "thorough")
		if g.cfg.Learn {
			if rows, e := Experiences(cwd, false); e == nil {
				policy.learn(rows)
			} else {
				policy.Reasons = append(policy.Reasons, "project experience unavailable")
			}
		}
		if policy.Deep && mode != "thorough" {
			// Automatic escalation must not activate a source-sharing connection.
			mode = "thorough"
			reviewer = nil
		}
		strategy = &policy
	}
	checks, labels, rest := cfg.selectChecks(pathsOf(t), full, mode == "thorough")
	var groups map[project][]string
	if full && cfg == nil {
		groups, err = workspaceProjects(ctx, cwd, scope)
		if err != nil {
			return unknown(t, err.Error())
		}
	} else {
		groups = projects(cwd, rest)
	}
	if len(groups) == 0 && len(checks) == 0 {
		if len(t.contract.selected(nil).items) > 0 && len(t.paths) > 0 {
			g.recent = t
			return noChecks(t, "no applicable checks for selected paths")
		}
		if t.standalone != nil && t.standalone.RememberConfig && cfg == nil {
			return unknown(t, "no "+checksPath+" to approve")
		}
		return nil
	}
	g.recent = t
	if auto && g.cfg.ManualOnly {
		return nil
	}
	for _, path := range append(slices.Clone(t.base.Skipped), current.Skipped...) {
		local, e := filepath.Rel(scope, filepath.FromSlash(path))
		if e != nil || !filepath.IsLocal(local) || excludedCache(path) {
			continue
		}
		if kind := sourceKind(path); kind != "" && kind != "other" {
			return unknown(t, "incomplete snapshot (excluded source files)")
		}
	}
	if len(checks) > 0 {
		once := t.standalone != nil && t.standalone.ApproveConfig
		remember := t.standalone != nil && t.standalone.RememberConfig
		if err := cfg.authorize(cwd, once, remember); err != nil {
			return unknown(t, err.Error())
		}
	} else if t.standalone != nil && t.standalone.RememberConfig {
		return unknown(t, "no selected checks in "+checksPath)
	}
	builtins, projectLabels, gaps := projectPlan(cwd, mode, groups)
	checks = append(checks, builtins...)
	labels = append(labels, projectLabels...)
	if len(checks) == 0 {
		return noChecks(t, strings.Join(gaps, "; "))
	}
	contract := t.contract.selected(checks)
	plan := verification.ValidationPlan{Title: t.title, Criteria: checks}
	planBytes, _ := json.Marshal(plan.Criteria)
	plan.ID = fmt.Sprintf("%s/%s/%x", t.base.ID, mode, sha256.Sum256(append(planBytes, contract.id...)))
	stamp := fingerprint(ctx, cwd)
	if stamp == "" {
		return unknown(t, "cannot fingerprint project")
	}
	if mode != "thorough" {
		reviewer = nil
	}
	key := plan.ID + ":" + current.ID
	if reviewer != nil {
		key += "/independent"
	}
	if auto && key == g.lastCheckedDigest {
		return nil
	}
	if auto {
		g.lastCheckedDigest = key
	}
	// Local interpreters, installed packages and build caches can change
	// independently of the Git snapshot. Rerun non-Go suites on request.
	goOnly := cfg == nil && len(gaps) == 0
	for p := range groups {
		goOnly = goOnly && p.kind == "go"
	}
	if prev := g.lastReport; reviewer == nil && goOnly && !auto && prev != nil && prev.task == t && prev.key == key && prev.fingerprint == stamp && prev.Verdict == "satisfied" {
		return prev
	}
	report := newOutcome(t)
	report.Packages, report.Retries, report.fingerprint, report.key = labels, g.retries, stamp, key
	report.Candidate = current.ID
	var before []verification.Evidence
	var replayGaps []string
	baseline := t.base
	paired := mode == "diff" || contract.needsReplay()
	if paired {
		baseline, report.ReplayedTests, replayGaps, err = prepareReplay(t.base, scope, ps, checks)
		if err != nil {
			return unknown(t, err.Error())
		}
		before, err = runChecks(ctx, baseline, scope, t.base.ID, plan, "baseline/"+baseline.ID, nil)
		if err != nil {
			return unknown(t, err.Error())
		}
		report.BaselineChecks = before
	}
	items, err := runChecks(ctx, current, scope, t.base.ID, plan, ps.Digest(), nil)
	if err != nil {
		return unknown(t, err.Error())
	}
	if ctx.Err() != nil {
		return unknown(t, ctx.Err().Error())
	}
	if reviewer != nil {
		report.Independent = t.independent(ctx, reviewer, auto, scope, ps, contract, items, current)
		if ctx.Err() != nil {
			return unknown(t, ctx.Err().Error())
		}
	}
	report.checkExamples(ctx, contract, scope, ps, t.base, current)
	if ctx.Err() != nil {
		return unknown(t, ctx.Err().Error())
	}
	if stamp != fingerprint(ctx, cwd) {
		return unknown(t, "files changed during verification")
	}
	report.Checks = items
	if g.cfg.Evidence != nil {
		g.cfg.Evidence.RecordAll(before...)
		g.cfg.Evidence.RecordAll(items...)
	}
	var lines, failures []string
	racePassed := false
	contractLines, missing := report.assess(contract, plan.ID, baseline.ID, len(replayGaps) == 0 && current.ID != baseline.ID)
	lines = append(lines, contractLines...)
	for _, req := range report.Requirements {
		if req.Source == "example" && req.Status == "violated" {
			failures = append(failures, req.Text+" · "+req.Reason)
		}
	}
	gaps = append(gaps, missing...)
	if paired {
		lines = append(lines, "Baseline "+t.base.ID+" → "+current.ID)
		if len(report.ReplayedTests) > 0 {
			lines = append(lines, "Tests replayed on baseline "+baseline.ID+": "+strings.Join(report.ReplayedTests, ", "))
		}
		gaps = append(gaps, replayGaps...)
	}
	for _, ev := range items {
		desc := ev.CriterionID + " · " + strings.ReplaceAll(ev.Executor, "_", " ") + " " + string(ev.Status) + " — " + evSummary(ev)
		if len(ev.Argv) > 0 {
			desc += " [" + strings.Join(ev.Argv, " ") + "]"
		}
		if ev.Ledger != nil && len(ev.Ledger.FailedTests) > 0 {
			desc += " " + strings.Join(ev.Ledger.FailedTests, ", ")
		}
		lines = append(lines, desc)
		switch {
		case ev.Status == verification.StatusFailed:
			failures = append(failures, desc)
		case !ev.IsEffectivePass(current.ID) || ev.ValidationPlanID != plan.ID:
			gaps = append(gaps, desc)
		case ev.Ledger != nil && len(ev.Ledger.SkippedTests) > 0:
			gaps = append(gaps, "skipped: "+strings.Join(ev.Ledger.SkippedTests, ", "))
		case ev.Executor == "race":
			racePassed = true
		}
	}
	if len(items) < len(plan.Criteria) {
		gaps = append(gaps, "remaining checks not run")
	}
	if mode == "diff" {
		deltas, missing := compareTests(before, items, plan.ID, baseline.ID, current.ID)
		for _, ev := range append(slices.Clone(before), items...) {
			if ev.Executor == "node_test" && ev.Status == verification.StatusPassed && ev.Ledger == nil {
				missing = append(missing, ev.CriterionID+": summary only, no named tests to compare")
			}
		}
		for _, ev := range before {
			knownFailure := ev.Status == verification.StatusFailed && ev.Ledger != nil && len(ev.Ledger.FailedTests) > 0
			if ev.Status != verification.StatusPassed && !knownFailure {
				missing = append(missing, "baseline unavailable: "+ev.CriterionID+" "+evSummary(ev))
			}
		}
		lines = append(lines, deltas...)
		gaps = append(gaps, missing...)
	}
	if len(t.base.Skipped)+len(current.Skipped) > 0 {
		lines = append(lines, "Snapshot excludes sensitive or oversized files.")
	}
	if report.Independent != nil {
		details, missing, regressions := report.Independent.describe()
		lines = append(lines, details...)
		gaps = append(gaps, missing...)
		failures = append(failures, regressions...)
	}
	if strategy != nil {
		report.Strategy = strategy
		lines = append(lines, fmt.Sprintf("Adaptive review: %s/%s, %s · %s", strategy.Risk, strategy.Category, mode, strings.Join(strategy.Reasons, ", ")))
	}
	report.Gaps = gaps
	report.Risks = AnalyzeRisks(ps, racePassed)
	for _, risk := range report.Risks {
		msg := fmt.Sprintf("%s (%s): %s", risk.Kind, risk.Location, risk.Message)
		lines = append(lines, msg)
		if risk.Kind == "test_weakened" {
			failures = append(failures, msg)
		}
	}
	switch {
	case len(failures) > 0:
		report.failures = failures
		report.Verdict = "violated"
		report.Summary = "⚠ Delivery gate unresolved: " + firstShortReason(failures)
	case len(gaps) > 0:
		report.Verdict = "unknown"
		report.Summary = "Verification unknown: " + firstShortReason(gaps)
	default:
		report.Verdict = "satisfied"
		report.Passed = true
		report.Summary = fmt.Sprintf("✓ Verified: %s checks PASS (%s)", mode, strings.Join(labels, ", "))
	}
	if strategy != nil && g.cfg.Learn && ctx.Err() == nil {
		if e := remember(cwd, t.base.ID+current.ID, "gate-"+mode, report.Verdict, *strategy, false, 0); e != nil {
			lines = append(lines, "Could not record project outcome: "+e.Error())
		}
	}
	if c := report.Coverage; c != nil {
		report.Summary += fmt.Sprintf(" · coverage %d/%d, %d satisfied", c.Covered, c.Total, c.Satisfied)
	}
	report.Report = fmt.Sprintf("%s [%s]\nTask: %.240s\nCandidate: %s · %s\n%s", report.Summary, report.Verdict, t.title, current.ID, strings.Join(labels, ", "), strings.Join(lines, "\n"))
	for _, gap := range gaps {
		if !strings.Contains(report.Report, gap) {
			report.Report += "\nUnknown: " + gap
		}
	}
	return report
}

func runChecks(ctx context.Context, b *workspace.Baseline, scope, base string, plan verification.ValidationPlan, patch string, test *probe) ([]verification.Evidence, error) {
	var items []verification.Evidence
	err := withVerificationTree(ctx, b, func(tree string) error {
		var err error
		items, err = runInTree(ctx, b, tree, scope, base, plan, patch, test)
		return err
	})
	return items, err
}

func withVerificationTree(ctx context.Context, b *workspace.Baseline, use func(string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "pigo-verify-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	mgr := workspace.NewManager(b, dir)
	cand, err := mgr.CreateCandidate(ctx, "verify")
	if err != nil {
		return err
	}
	defer mgr.Destroy(nil, cand)
	return use(cand.Dir)
}

func runInTree(ctx context.Context, b *workspace.Baseline, tree, scope, base string, plan verification.ValidationPlan, patch string, test *probe) ([]verification.Evidence, error) {
	root := filepath.Join(tree, scope)
	var out []verification.Evidence
	blocked := map[string]bool{}
	copied := map[string]error{}
	for _, c := range plan.Criteria {
		group := strings.TrimSuffix(c.ID, "/"+c.Verifier)
		if c.Report != "" {
			group = c.ID
		}
		if blocked[group] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var v verification.Verifier = verification.SuiteVerifier{}
		switch c.Verifier {
		case "build":
			v = verification.BuildVerifier{}
		case "go_test", "race":
			v = verification.GoTestVerifier{Race: c.Verifier == "race"}
		}
		wd := filepath.Join(root, c.Dir)
		err := validateWorkDir(tree, wd)
		if err == nil && test != nil {
			err = test.install(wd)
		}
		if err == nil && (strings.HasPrefix(c.Verifier, "node_") || c.Report != "" && exists(wd, "package.json")) {
			err = prepareNode(ctx, b.RepoRoot, tree, filepath.Join(scope, c.Dir), copied)
		}
		if err != nil {
			out = append(out, verification.Evidence{BaseSnapshotID: base, CandidateSnapshotID: b.ID, PatchDigest: patch, ValidationPlanID: plan.ID, CriterionID: c.ID, Executor: c.Verifier, Status: verification.StatusInfrastructureError, Summary: err.Error()})
			blocked[group] = true
			continue
		}
		checkCtx := ctx
		var cancel context.CancelFunc
		if c.TimeoutSeconds > 0 {
			checkCtx, cancel = context.WithTimeout(ctx, time.Duration(c.TimeoutSeconds)*time.Second)
		}
		ev, err := v.Run(checkCtx, verification.VerifyRequest{
			BaseSnapshotID: base, CandidateSnapshotID: b.ID, PatchDigest: patch,
			WorkingDir: wd, ValidationPlanID: plan.ID, Criterion: c,
			Env: verification.CheckEnvironment(),
		})
		if cancel != nil {
			cancel()
		}
		for i := range ev {
			ev[i].WorkingDir = filepath.ToSlash(c.Dir)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, ev...)
		// A named failure can be the regression we are trying to reproduce.
		// Collect the race run too, so both snapshots have comparable evidence.
		if c.Verifier == "go_test" && len(ev) == 1 && namedGoFailure(ev[0]) {
			continue
		}
		if len(ev) == 0 || ev[0].Status != verification.StatusPassed {
			blocked[group] = true
		}
	}
	return out, nil
}

func excludedCache(path string) bool {
	for part := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		switch part {
		case "node_modules", ".venv", "target":
			return true
		}
	}
	return false
}

func observations(items []verification.Evidence) map[caseKey][]string {
	values := map[caseKey][]string{}
	for _, ev := range items {
		if ev.Ledger != nil {
			for name, obs := range ev.Ledger.Observations {
				values[caseKey{ev.CriterionID, name}] = obs
			}
		}
	}
	return values
}

func compareTests(before, after []verification.Evidence, planID, baseID, currentID string) (lines, gaps []string) {
	a, b := namedCases(before, planID, baseID), namedCases(after, planID, currentID)
	prev, next := observations(before), observations(after)
	names := map[caseKey]bool{}
	for k := range a {
		names[k] = true
	}
	for k := range b {
		names[k] = true
	}
	// A suite may emit observations outside any individual test.
	observed := map[caseKey]bool{}
	for k := range prev {
		observed[k] = true
	}
	for k := range next {
		observed[k] = true
	}
	for k := range observed {
		if !names[k] && !slices.Equal(prev[k], next[k]) {
			lines = append(lines, fmt.Sprintf("%s observations: %q → %q", k.label(), prev[k], next[k]))
			gaps = append(gaps, "review changed observations for "+k.label())
		}
	}
	same := 0
	for k := range names {
		old, now := a[k], b[k]
		if (old != "fail" && old != "pass") || (now != "fail" && now != "pass") {
			gaps = append(gaps, k.label()+": missing, skipped or unavailable scenario")
			continue
		}
		if !slices.Equal(prev[k], next[k]) {
			lines = append(lines, fmt.Sprintf("%s observations: %q → %q", k.label(), prev[k], next[k]))
			if old == now {
				gaps = append(gaps, "review changed observations for "+k.label())
				continue
			}
		}
		if old == now {
			same++
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: %s → %s", k.label(), old, now))
	}
	if len(names) == 0 {
		gaps = append(gaps, "no comparable test cases")
	}
	sort.Strings(lines)
	sort.Strings(gaps)
	lines = append(lines, fmt.Sprintf("%d unchanged test results", same))
	return lines, gaps
}
