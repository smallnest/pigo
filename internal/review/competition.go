package review

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// Implementer binds a named model to one tool-free completion per turn.
// The orchestrator, not the provider, controls all access to candidate data.
type Implementer struct {
	Connection string
	Generate   Reviewer
}

type CompetitionOptions struct {
	strategy                      *Strategy
	FusionModel                   *Implementer
	fusionBudget                  int
	Agents                        []Implementer
	Turns                         int
	Fuse, Adaptive                bool
	Challenge                     *ChallengeOptions
	Selection                     Selection
	Cwd, Base                     string
	Refs                          []string
	Models                        []Implementer
	Task                          string
	Files                         []string
	Contract                      *BehaviorContract
	Approve, Deep, AllowGenerated bool
	Timeout                       time.Duration
	Parallel, MaxTokens           int
}

type CompetitionReport struct {
	selected         *workspace.Baseline
	Schedule         *Schedule               `json:"schedule,omitempty"`
	Fusion           string                  `json:"fusion,omitempty"`
	Selection        *Selection              `json:"selection,omitempty"`
	Frontier         []string                `json:"frontier,omitempty"`
	Challenge        *ChallengeReport        `json:"challenge,omitempty"`
	Version          int                     `json:"version"`
	BaseCommit       string                  `json:"base_commit"`
	BaseSnapshot     string                  `json:"base_snapshot_id"`
	PlanID           string                  `json:"plan_id"`
	ContractRevision int                     `json:"contract_revision,omitempty"`
	Deprecated       []string                `json:"deprecated,omitempty"`
	Retired          []string                `json:"retired,omitempty"`
	BaselineChecks   []verification.Evidence `json:"baseline_checks"`
	Candidates       []Competitor            `json:"candidates"`
	Verdict          string                  `json:"verdict"`
	Winner           string                  `json:"winner,omitempty"`
	Reason           string                  `json:"reason,omitempty"`
}

type Competitor struct {
	Parents      []string                `json:"parents,omitempty"`
	Steps        []DevelopmentStep       `json:"steps,omitempty"`
	Metrics      *Measurements           `json:"metrics,omitempty"`
	ID           string                  `json:"id"`
	Ref          string                  `json:"ref,omitempty"`
	Commit       string                  `json:"commit,omitempty"`
	Connection   string                  `json:"connection,omitempty"`
	Model        string                  `json:"model,omitempty"`
	Strategy     string                  `json:"strategy,omitempty"`
	OutputTokens int                     `json:"output_tokens,omitempty"`
	Snapshot     string                  `json:"snapshot_id,omitempty"`
	PatchDigest  string                  `json:"patch_digest,omitempty"`
	Paths        []string                `json:"paths,omitempty"`
	Verdict      string                  `json:"verdict"`
	Reason       string                  `json:"reason,omitempty"`
	Checks       []verification.Evidence `json:"checks,omitempty"`
	Deltas       []BehaviorDelta         `json:"deltas,omitempty"`
	Gaps         []string                `json:"gaps,omitempty"`
	Patch        []byte                  `json:"-"`
}

// Compete freezes the baseline and runs each wave to completion. The judge
// receives implementation snapshots, never model-authored verdicts.
func Compete(ctx context.Context, o CompetitionOptions) (*CompetitionReport, error) {
	if o.MaxTokens < 0 || o.MaxTokens > 65536 {
		return nil, fmt.Errorf("invalid output budget")
	}
	if o.Parallel < 1 || o.Parallel > 4 || o.Timeout <= 0 {
		return nil, fmt.Errorf("parallelism 1–4 and a positive timeout required")
	}
	if o.Turns == 0 {
		o.Turns = 4
	}
	if o.Turns < 1 || o.Turns > 12 {
		return nil, fmt.Errorf("--turns must be 1–12")
	}
	if o.Challenge != nil {
		ch := *o.Challenge
		if err := ch.validate(); err != nil {
			return nil, err
		}
		o.Challenge = &ch
	}
	if err := o.Selection.validate(); err != nil {
		return nil, err
	}
	if o.FusionModel != nil {
		if o.FusionModel.Generate == nil || strings.TrimSpace(o.FusionModel.Connection) == "" || o.MaxTokens < 256 || o.MaxTokens > 65536 {
			return nil, fmt.Errorf("invalid fusion connection or output budget")
		}
		o.Fuse = true
		o.fusionBudget = o.MaxTokens / (1 + len(o.Agents) + len(o.Models))
		o.MaxTokens -= o.fusionBudget
	}
	workers, schedule, err := planWorkers(o, false)
	if err != nil {
		return nil, err
	}
	n := len(workers) + len(o.Refs)
	if len(workers) > 0 || o.FusionModel != nil {
		if !o.AllowGenerated || len(o.Files) == 0 || strings.TrimSpace(o.Task) == "" || len(o.Task) > 8192 || sensitiveReviewText.MatchString(o.Task) {
			return nil, fmt.Errorf("model generation requires --allow-generated, a nonsensitive --task up to 8 KiB and --file")
		}
		if o.MaxTokens < 256*len(workers) || o.MaxTokens > 65536 {
			return nil, fmt.Errorf("allocate at least 256 tokens per model and at most 65536 total")
		}
		for _, m := range workers {
			if m.Generate == nil || strings.TrimSpace(m.Connection) == "" {
				return nil, fmt.Errorf("expected a named model connection")
			}
		}
	} else if o.Task != "" || o.AllowGenerated {
		return nil, fmt.Errorf("--task and --allow-generated require --model or --agent")
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	base, err := workspace.CommitBaseline(ctx, o.Cwd, o.Base)
	if err != nil {
		return nil, err
	}
	scope, err := moduleScope(base.RepoRoot, o.Cwd)
	if err != nil {
		return nil, err
	}
	r := &CompetitionReport{Schedule: schedule, Version: 1, BaseCommit: base.BaseCommit, BaseSnapshot: base.ID, Candidates: make([]Competitor, n)}
	snapshots := make([]*workspace.Baseline, n)
	seen := map[string]bool{base.ID: true}
	for i := range r.Candidates {
		c := &r.Candidates[i]
		c.ID = fmt.Sprintf("c%d", i+1)
		c.Verdict = "unknown"
		if i < len(o.Refs) {
			c.Ref = o.Refs[i]
			snap, err := workspace.CommitBaseline(ctx, o.Cwd, c.Ref)
			if err != nil {
				return nil, err
			}
			if seen[snap.ID] {
				return nil, fmt.Errorf("duplicate or base revision %q", c.Ref)
			}
			seen[snap.ID] = true
			snapshots[i], c.Commit = snap, snap.BaseCommit
		}
	}
	judge := competitionJudge{base: base, scope: scope, property: o.Challenge != nil && o.Challenge.Property != ""}
	if err := judge.freeze(ctx, o.Cwd, o.Approve, o.Deep, o.Contract, func(checks []verification.Criterion) string {
		return behaviorPlanID(scope, []any{"competition.v1", base.ID, checks, o.Contract, o.Challenge, o.Selection})
	}); err != nil {
		return nil, err
	}
	if o.Contract != nil {
		r.ContractRevision = max(1, o.Contract.Revision)
		r.Deprecated, r.Retired = judge.deprecated, judge.retired
	}
	r.PlanID = judge.plan.ID
	sources, err := judge.sources(ctx, o.Files, len(workers) > 0 || o.FusionModel != nil)
	if err != nil {
		return nil, err
	}
	judge.before, err = judge.observe(ctx, base, "commit/"+base.BaseCommit)
	if err != nil {
		return nil, err
	}
	r.BaselineChecks = judge.before.checks
	snaps := judge.compete(ctx, o, r, snapshots, workers, sources)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if o.Challenge != nil {
		if err := judge.challenge(ctx, r, snaps, *o.Challenge); err != nil {
			return nil, err
		}
	}
	if o.Selection != (Selection{}) {
		r.Selection = &o.Selection
		for i := range r.Candidates {
			c := &r.Candidates[i]
			if c.Verdict != "satisfied" {
				continue
			}
			changes, err := workspace.SourceChanges(ctx, base, snaps[i], c.Paths)
			if err != nil {
				c.Verdict = "unknown"
				c.Reason = err.Error()
				continue
			}
			c.Metrics = measureChanges(c, changes)
			judge.profile(ctx, c, snaps[i], o.Selection)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.decide()
	if r.Challenge != nil && (r.Challenge.Verdict == "unknown" || r.Challenge.Verdict == "different" && r.Winner != "") {
		r.Winner = ""
		r.Verdict = "unknown"
		r.Reason = "challenge unresolved"
	}
	if r.Selection != nil {
		r.rank(*r.Selection)
	}
	if o.strategy != nil && r.Winner != "" {
		for i, c := range r.Candidates {
			if c.ID == r.Winner {
				r.selected = snaps[i]
			}
		}
	}
	return r, nil
}

func competitionBatch(n, parallel int, work func(int)) {
	slots := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			work(i)
		})
	}
	wg.Wait()
}

func (r *CompetitionReport) decide() {
	// If identical patches give conflicting results, replay is unreliable.
	byPatch := map[string]string{}
	for _, c := range r.Candidates {
		if c.PatchDigest == "" {
			continue
		}
		if v, ok := byPatch[c.PatchDigest]; ok && v != c.Verdict {
			r.Verdict = "unknown"
			r.Winner = ""
			r.Reason = "identical patches produced inconsistent results"
			return
		}
		byPatch[c.PatchDigest] = c.Verdict
	}
	var passing []string
	unresolved := false
	for _, c := range r.Candidates {
		switch c.Verdict {
		case "satisfied":
			passing = append(passing, c.ID)
		case "violated", "rejected":
		default:
			unresolved = true
		}
	}
	r.Winner = ""
	switch {
	case len(passing) > 1:
		r.Verdict = "tie"
	case unresolved:
		r.Verdict = "unknown"
	case len(passing) == 1:
		r.Verdict = "winner"
		r.Winner = passing[0]
	default:
		r.Verdict = "no_winner"
	}
}

func (r *CompetitionReport) Text() string {
	var s strings.Builder
	fmt.Fprintf(&s, "Competition [%s] %s\nBase %s · plan %s\n", r.Verdict, r.Winner, r.BaseCommit, r.PlanID)
	if r.Reason != "" {
		fmt.Fprintln(&s, r.Reason)
	}
	if a := r.Schedule; a != nil {
		fmt.Fprintf(&s, "Adaptive %s · %d of %d workers initially · %s\n", a.Risk, a.Initial, a.Limit, strings.Join(a.Reasons, ", "))
	}
	if r.Fusion != "" {
		fmt.Fprintln(&s, "Fusion:", r.Fusion)
	}
	if r.Challenge != nil {
		s.WriteString(r.Challenge.Text())
	}
	if len(r.Frontier) > 0 {
		fmt.Fprintln(&s, "Pareto frontier:", r.Frontier)
	}
	if r.ContractRevision > 0 {
		fmt.Fprintf(&s, "Contract r%d · %d deprecated, %d retired\n", r.ContractRevision, len(r.Deprecated), len(r.Retired))
	}
	for _, c := range r.Candidates {
		source := c.Ref
		if len(c.Parents) > 0 {
			source = "fusion of " + strings.Join(c.Parents, ", ")
		}
		if c.Connection != "" {
			source = c.Connection + " / " + c.Strategy
		}
		fmt.Fprintf(&s, "%s %q [%s] %s\n", c.ID, source, c.Verdict, c.Reason)
		for _, step := range c.Steps {
			fmt.Fprintf(&s, "  tool %s %v %s\n", step.Action, step.Status, step.Issue)
		}
		if m := c.Metrics; m != nil {
			fmt.Fprintf(&s, "  %d files · %d changed lines · new imports %q · security signals %q · API changes %q\n", m.ChangedFiles, m.ChangedLines, m.Imports, m.Security, m.APIChanges)
			if len(m.Durations) > 0 {
				fmt.Fprintf(&s, "  %d suite runs · P99 %d μs · peak RSS %d bytes\n", len(m.Durations), m.P99, m.PeakRSS)
			}
		}
		if len(c.Paths) > 0 {
			fmt.Fprintf(&s, "  %s · %q\n", c.PatchDigest, c.Paths)
		}
		for _, d := range c.Deltas {
			if d.Kind != "unchanged" {
				fmt.Fprintf(&s, "  [%s] %s/%s %s → %s", d.Kind, d.Check, d.Case, d.Before, d.After)
				if len(d.Expected) > 0 || !slices.Equal(d.ObservationsBefore, d.ObservationsAfter) {
					fmt.Fprintf(&s, " %q → %q expected %q", d.ObservationsBefore, d.ObservationsAfter, d.Expected)
				}
				s.WriteByte('\n')
			}
		}
		for _, gap := range c.Gaps {
			fmt.Fprintln(&s, "  Unknown:", gap)
		}
	}
	return s.String()
}

func (j *competitionJudge) evaluate(ctx context.Context, c *Competitor, target *workspace.Baseline, files []string) error {
	var patch []byte
	var paths []string
	load := func(tree string) error {
		var err error
		paths, patch, err = workspace.ImplementationPatch(ctx, j.base, target, tree)
		return err
	}
	var err error
	if len(target.Files) > 0 {
		err = withVerificationTree(ctx, target, load)
	} else {
		err = load("")
	}
	if err != nil {
		return err
	}
	for _, path := range paths {
		rel, e := filepath.Rel(j.scope, filepath.FromSlash(path))
		rel = filepath.ToSlash(rel)
		if e != nil || !j.allowed(rel) || len(files) > 0 && !slices.Contains(files, rel) {
			c.Verdict = "rejected"
			c.Reason = fmt.Sprintf("outside implementation scope or protected file %q", path)
			return nil
		}
	}
	c.Paths, c.Patch, c.PatchDigest = paths, patch, fmt.Sprintf("sha256:%x", sha256.Sum256(patch))
	after, err := j.observe(ctx, target, c.PatchDigest)
	if err != nil {
		return err
	}
	c.Checks = after.checks
	// With no suite or function cases the requested property is the sole
	// oracle. Defer this decision until the independent challenge runs.
	if j.property && len(j.plan.Criteria)+len(j.cases)+len(j.rules)+len(j.gaps) == 0 {
		c.Verdict = "pending"
		return nil
	}
	j.assess(c, after)
	return nil
}
