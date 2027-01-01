package review

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// CauseOptions describes a source intervention. An empty Target freezes the
// current working tree. Explicit refs always ignore local edits.
type CauseOptions struct {
	Cwd, Base, Target string
	Granularity       string
	Files             []string
	Approve, Deep     bool
	Contract          *BehaviorContract
	Timeout           time.Duration
	MaxRuns           int
	Minimize          bool
}

type CauseReport struct {
	Version      int          `json:"version"`
	Action       string       `json:"action"`
	Verdict      string       `json:"verdict"`
	Reason       string       `json:"reason,omitempty"`
	BaseCommit   string       `json:"base_commit"`
	TargetCommit string       `json:"target_commit"`
	Worktree     bool         `json:"worktree"`
	Scope        string       `json:"scope"`
	Files        []string     `json:"selected_files,omitempty"`
	PlanID       string       `json:"plan_id"`
	Granularity  string       `json:"granularity"`
	Groups       []CauseGroup `json:"groups"`
	Fixed        []string     `json:"fixed"`
	Kept         []int        `json:"kept,omitempty"`
	Removed      []int        `json:"removed,omitempty"`
	PatchDigest  string       `json:"patch_digest,omitempty"`
	Trials       []CauseTrial `json:"trials"`
	MaxRuns      int          `json:"max_runs"`
	Exhausted    bool         `json:"budget_exhausted"`
	Patch        []byte       `json:"-"`
}

type CauseGroup struct {
	ID int `json:"id"`
	workspace.ChangeHunk
	Without int    `json:"without_trial,omitempty"`
	Alone   int    `json:"alone_trial,omitempty"`
	Effect  string `json:"effect"`
}

// Trial numbers refer to actual runs. Equivalent subsets may share a trial,
// except that the control and final confirmation always use fresh trees.
type CauseTrial struct {
	ID          int                     `json:"id"`
	Stage       string                  `json:"stage"`
	Included    []int                   `json:"included"`
	Snapshot    string                  `json:"snapshot_id"`
	PatchDigest string                  `json:"patch_digest"`
	Verdict     string                  `json:"verdict"`
	Failed      []string                `json:"failed,omitempty"`
	Gaps        []string                `json:"gaps,omitempty"`
	Checks      []verification.Evidence `json:"checks"`
}

func (j *competitionJudge) interventions(ctx context.Context, o CauseOptions, target *workspace.Baseline) (*workspace.InterventionSet, error) {
	paths, err := workspace.ChangedPaths(ctx, j.base, target)
	if err != nil {
		return nil, err
	}
	paths = append(paths, slices.Collect(maps.Keys(target.Files))...)
	if len(o.Files) > 0 {
		paths = nil
		for _, f := range o.Files {
			if !j.allowed(f) {
				return nil, fmt.Errorf("protected or invalid implementation path %q", f)
			}
			paths = append(paths, filepath.ToSlash(filepath.Join(j.scope, f)))
		}
	} else if len(target.Skipped) > 0 {
		return nil, fmt.Errorf("incomplete working tree snapshot, specify --file to select sources")
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	if len(paths) > 64 {
		return nil, fmt.Errorf("at most 64 source files, narrow the experiment with --file")
	}
	for _, path := range paths {
		rel, e := filepath.Rel(j.scope, filepath.FromSlash(path))
		if e != nil || !j.allowed(filepath.ToSlash(rel)) {
			return nil, fmt.Errorf("protected, unsupported or out-of-scope change %q, select implementation paths with --file", path)
		}
		if f, ok := target.Files[path]; ok && (f.Deleted || f.Binary || f.Kind != workspace.KindFile || f.Mode.Perm()&0111 != 0) {
			return nil, fmt.Errorf("expected regular source addition or edit: %q", path)
		}
	}
	changes, err := workspace.SourceChanges(ctx, j.base, target, paths)
	if err != nil {
		return nil, err
	}
	return workspace.NewInterventionSet(ctx, changes, o.Granularity)
}

func AnalyzeCause(ctx context.Context, o CauseOptions) (*CauseReport, error) {
	if o.Base == "" {
		o.Base = "HEAD"
	}
	if o.Granularity == "" {
		o.Granularity = "hunk"
	}
	if o.MaxRuns == 0 {
		o.MaxRuns = 48
	}
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Minute
	}
	if o.MaxRuns < 5 || o.MaxRuns > 512 || o.Timeout < 0 {
		return nil, fmt.Errorf("expected 5–512 runs and a positive timeout")
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	base, err := workspace.CommitBaseline(ctx, o.Cwd, o.Base)
	if err != nil {
		return nil, err
	}
	var target *workspace.Baseline
	if o.Target == "" {
		target, err = workspace.CaptureBaseline(ctx, o.Cwd, workspace.BaselineOptions{})
	} else {
		target, err = workspace.CommitBaseline(ctx, o.Cwd, o.Target)
	}
	if err != nil {
		return nil, err
	}
	return analyzeFrozen(ctx, o, base, target, nil)
}
func analyzeFrozen(ctx context.Context, o CauseOptions, base, target *workspace.Baseline, progress *autoProgress) (*CauseReport, error) {
	scope, err := moduleScope(base.RepoRoot, o.Cwd)
	if err != nil {
		return nil, err
	}
	judge := competitionJudge{base: base, scope: scope}
	err = judge.freeze(ctx, o.Cwd, o.Approve, o.Deep, o.Contract, func(checks []verification.Criterion) string {
		return behaviorPlanID(scope, []any{"cause.v1", base.ID, checks, o.Contract})
	})
	if err != nil {
		return nil, err
	}
	set, err := judge.interventions(ctx, o, target)
	if err != nil {
		return nil, err
	}
	r := &CauseReport{Version: 1, Action: "analyze", Verdict: "unknown", BaseCommit: base.BaseCommit, TargetCommit: target.BaseCommit, Worktree: o.Target == "", Scope: filepath.ToSlash(scope), Files: o.Files, Granularity: o.Granularity, PlanID: judge.plan.ID, MaxRuns: o.MaxRuns}
	if o.Minimize {
		r.Action = "minimize"
	}
	var all []int
	for i, h := range set.Groups() {
		all = append(all, i+1)
		r.Groups = append(r.Groups, CauseGroup{ID: i + 1, ChangeHunk: h, Effect: "unknown"})
	}
	if len(judge.gaps) > 0 {
		r.Reason = strings.Join(judge.gaps, ", ")
		return r, nil
	}
	search := causeSearch{progress: progress, judge: &judge, report: r, set: set, cache: map[string]int{}}
	if err := search.execute(ctx, all, o.Minimize); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return r, nil
}

func trialResult(id int, stage string, ids []int, c Competitor) CauseTrial {
	t := CauseTrial{ID: id, Stage: stage, Included: slices.Clone(ids), Snapshot: c.Snapshot, PatchDigest: c.PatchDigest, Verdict: c.Verdict, Gaps: c.Gaps, Checks: c.Checks}
	if c.Reason != "" {
		t.Gaps = append(t.Gaps, c.Reason)
	}
	for _, d := range c.Deltas {
		switch d.Kind {
		case "persistent_failure", "regression", "contract_violation":
			t.Failed = append(t.Failed, d.Check+"/"+d.Case)
		case "unchanged", "fixed", "accepted":
		default:
			t.Gaps = append(t.Gaps, d.Check+"/"+d.Case+": "+d.Kind)
		}
	}
	// A build failure, skipped case or missing observation cannot establish
	// necessity even if the same trial contains another failing assertion.
	if len(t.Gaps) > 0 || t.Verdict == "violated" && len(t.Failed) == 0 {
		t.Verdict = "unknown"
	}
	return t
}
