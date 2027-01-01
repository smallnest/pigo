package review

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/workspace"
)

type AutoOptions struct {
	Cwd, Task, Base, Granularity, Checkpoint                       string
	Files, Refs                                                    []string
	Agents                                                         []Implementer
	Contract                                                       *BehaviorContract
	Deep, Approve, AllowGenerated, Resume, PlanOnly, Learn, Repair bool
	MaxRuns, MaxTokens                                             int
	CostLimit, OutputPrice                                         float64
	Timeout                                                        time.Duration
}

type AutoReport struct {
	Version      int                `json:"version"`
	Base         string             `json:"base"`
	Strategy     Strategy           `json:"strategy"`
	Steps        []string           `json:"steps"`
	Verification *GateOutcome       `json:"verification,omitempty"`
	Competition  *CompetitionReport `json:"competition,omitempty"`
	Cause        *CauseReport       `json:"cause,omitempty"`
	OutputTokens int                `json:"reported_output_tokens"`
	ReservedUSD  float64            `json:"reserved_output_usd"`
	Elapsed      time.Duration      `json:"elapsed_ns"`
	Verdict      string             `json:"verdict"`
	Reason       string             `json:"reason"`
	PatchDigest  string             `json:"patch_digest,omitempty"`
	Patch        []byte             `json:"-"`
}

// Progress stores a search hint, never a verdict. A completed generation is
// captured as the exact selected source bytes to avoid repurchasing calls.
type autoProgress struct {
	path      string
	Binding   string            `json:"binding"`
	Kept      []int             `json:"kept,omitempty"`
	Stage     string            `json:"stage"`
	Selected  string            `json:"selected,omitempty"`
	Generated map[string][]byte `json:"generated,omitempty"`
	Tokens    int               `json:"tokens"`
}

func (p *autoProgress) save() error {
	if p.path == "" {
		return nil
	}
	return privateJSON(p.path, p, false)
}

var checkpointName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func (p *autoProgress) start(o AutoOptions, binding string) error {
	if o.Checkpoint == "" && !o.Resume {
		return nil
	}
	if !checkpointName.MatchString(o.Checkpoint) {
		return fmt.Errorf("expected a checkpoint name of 1–64 letters, digits, - or _")
	}
	root, err := projectDir(o.Cwd)
	if err != nil {
		return err
	}
	p.path = filepath.Join(root, "runs", o.Checkpoint+".json")
	if !o.Resume {
		p.Stage = "started"
		p.Binding = binding
		return privateJSON(p.path, p, true)
	}
	if err := readPrivate(p.path, 4<<20, p); err != nil {
		return err
	}
	if p.Binding != binding {
		return fmt.Errorf("checkpoint inputs changed; start a new run")
	}
	if p.Stage == "started" && len(o.Agents) > 0 || p.Stage == "generating" || p.Stage == "unresolved" {
		return fmt.Errorf("no selected candidate saved; start a new run to authorize another generation")
	}
	if p.Stage != "started" && p.Stage != "checking" {
		return fmt.Errorf("invalid checkpoint stage")
	}
	return nil
}

func (p *autoProgress) restore(ctx context.Context, o AutoOptions, base *workspace.Baseline, scope string) (*workspace.Baseline, error) {
	for _, ref := range o.Refs {
		b, err := workspace.CommitBaseline(ctx, o.Cwd, ref)
		if err != nil {
			return nil, err
		}
		if b.ID == p.Selected {
			return b, nil
		}
	}
	if !o.AllowGenerated || len(o.Agents) == 0 || len(p.Generated) == 0 {
		return nil, fmt.Errorf("missing authorized checkpoint candidate")
	}
	var changes []workspace.FileChange
	for _, f := range o.Files {
		path := filepath.ToSlash(filepath.Join(scope, f))
		if data, ok := p.Generated[path]; ok {
			changes = append(changes, workspace.FileChange{Path: path, AfterBytes: data, AfterMode: 0644, AfterKind: workspace.KindFile})
		}
	}
	b, err := base.WithFiles(changes)
	if err != nil || b.ID != p.Selected {
		return nil, fmt.Errorf("invalid checkpoint snapshot")
	}
	return b, nil
}

func (r *AutoReport) step(msg string) { r.Steps = append(r.Steps, msg) }

// automaticPlan incorporates the union of all candidate paths before pricing a run.
func automaticPlan(ctx context.Context, o AutoOptions, base *workspace.Baseline, sources []*workspace.Baseline) (Strategy, bool, error) {
	var err error
	var rows []Experience
	if o.Learn {
		rows, err = Experiences(o.Cwd, false)
		if err != nil {
			return Strategy{}, false, err
		}
	}
	input := o
	if len(o.Files) == 0 {
		var paths []string
		for _, src := range sources {
			changed, e := workspace.ChangedPaths(ctx, base, src)
			if e != nil {
				return Strategy{}, false, e
			}
			paths = append(paths, changed...)
			for path := range src.Files {
				paths = append(paths, path)
			}
		}
		slices.Sort(paths)
		input.Files = slices.Compact(paths)
	}

	strategy, err := planTask(input, rows)
	replay := len(o.Agents) == 0 && len(o.Refs) == 0 && len(o.Files) == 0 && o.Contract == nil && slices.ContainsFunc(input.Files, testSource)
	return strategy, replay, err
}

func (r *AutoReport) record(o AutoOptions, binding, mode string) {
	if !o.Learn {
		return
	}
	removed := 0
	exhausted := false
	identity := binding
	if r.Verification != nil && r.Verification.Candidate != "" {
		identity = o.Base + r.Verification.Candidate
	}
	if r.Cause != nil {
		removed = len(r.Cause.Removed)
		exhausted = r.Cause.Exhausted
		if len(r.Cause.Trials) > 1 {
			identity = r.Cause.PlanID + r.Cause.Trials[1].Snapshot
		}
	}
	if e := remember(o.Cwd, identity, mode, r.Verdict, r.Strategy, exhausted, removed); e != nil {
		r.step("project experience unavailable: " + e.Error())
	}
}

func (r *AutoReport) selectCandidate(ctx context.Context, o AutoOptions) (*CompetitionReport, error) {
	strategy := r.Strategy
	deadline, _ := ctx.Deadline()
	options := CompetitionOptions{
		Cwd: o.Cwd, Base: o.Base, Refs: o.Refs, Agents: o.Agents, Files: o.Files,
		Deep: strategy.Deep, Contract: o.Contract, Approve: o.Approve, AllowGenerated: o.AllowGenerated,
		Adaptive: len(o.Agents) > 0, Parallel: 2, MaxTokens: strategy.Tokens, Timeout: time.Until(deadline) * 2 / 3, strategy: &strategy,
	}
	if len(o.Agents) > 0 {
		options.Task = o.Task
	}
	if o.Contract != nil && len(o.Contract.Cases) > 0 {
		options.Challenge = &ChallengeOptions{MaxInputs: min(32, strategy.Trials)}
	}
	c, err := Compete(ctx, options)
	if err != nil {
		return nil, err
	}
	r.Competition = c
	for _, item := range c.Candidates {
		r.OutputTokens += item.OutputTokens
	}
	if c.Challenge != nil {
		r.step("passing alternatives: test for differences before reporting a tie")
	}
	if c.Schedule != nil && c.Schedule.Escalated {
		r.step("initial wave failed; evaluated another strategy")
	}

	return c, nil
}

// Auto freezes inputs, plans a strategy and reruns independent checks before export.
func Auto(ctx context.Context, o AutoOptions) (*AutoReport, error) {
	start := time.Now()
	if strings.TrimSpace(o.Task) == "" || len(o.Task) > 8192 || len(o.Refs)+len(o.Agents) > 4 || len(o.Agents) > 0 && (!o.AllowGenerated || len(o.Files) == 0) || o.AllowGenerated && len(o.Agents) == 0 || math.IsNaN(o.OutputPrice) || math.IsNaN(o.CostLimit) {
		return nil, fmt.Errorf("expected a task, at most 4 inputs and explicit file and generation permission for agents")
	}
	if o.Base == "" {
		o.Base = "HEAD"
	}
	if o.Granularity == "" {
		o.Granularity = "hunk"
	}
	if !slices.Contains([]string{"hunk", "line", "file"}, o.Granularity) {
		return nil, fmt.Errorf("invalid granularity")
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	base, err := workspace.CommitBaseline(ctx, o.Cwd, o.Base)
	if err != nil {
		return nil, err
	}
	o.Base = base.BaseCommit
	scope, err := moduleScope(base.RepoRoot, o.Cwd)
	if err != nil {
		return nil, err
	}
	o.Refs = slices.Clone(o.Refs)
	var target *workspace.Baseline
	var sources []*workspace.Baseline
	for i, ref := range o.Refs {
		target, err = workspace.CommitBaseline(ctx, o.Cwd, ref)
		if err != nil {
			return nil, err
		}
		o.Refs[i] = target.BaseCommit
		sources = append(sources, target)
	}
	compete := len(o.Refs) > 1 || len(o.Agents) > 0
	var snapshot string
	if !compete {
		if target == nil {
			target, err = workspace.CaptureBaseline(ctx, o.Cwd, workspace.BaselineOptions{})
			if err != nil {
				return nil, err
			}
		}
		snapshot = target.ID
		sources = []*workspace.Baseline{target}
	}
	if !compete && len(o.Files) > 0 && len(o.Refs) == 0 {
		// Output reports and unrelated edits must not invalidate a scoped resume.
		selected := map[string]workspace.FileState{}
		for _, file := range o.Files {
			path := filepath.ToSlash(filepath.Join(scope, file))
			selected[path] = target.Files[path]
		}
		snapshot = behaviorPlanID(scope, []any{target.BaseCommit, selected})
	}
	strategy, workspaceCheck, err := automaticPlan(ctx, o, base, sources)
	if err != nil {
		return nil, err
	}
	r := &AutoReport{Version: 1, Base: o.Base, Strategy: strategy, Verdict: "unknown", ReservedUSD: o.OutputPrice * float64(strategy.Tokens) / 1000}
	defer func() { r.Elapsed = time.Since(start) }()
	mode := "verify"
	if compete {
		mode = "compete"
		r.step("judge independent candidates against base checks and reviewed contract")
	}
	if workspaceCheck {
		mode = "workspace"
		r.step("project verification with test replay for repairs; no source-only patch")
	} else {
		r.step("compare frozen base and selected implementation; reduce only a reproduced repair")
	}
	if o.PlanOnly {
		r.Verdict = "planned"
		r.Reason = "no project code executed"
		return r, nil
	}
	var names []string
	for _, a := range o.Agents {
		names = append(names, a.Connection)
	}
	binding := behaviorPlanID(scope, []any{"auto.v1", o.Base, snapshot, o.Refs, o.Files, o.Task, o.Contract, o.Granularity, o.Deep, o.Repair, names})
	p := &autoProgress{}
	if err := p.start(o, binding); err != nil {
		return nil, err
	}
	if o.Resume {
		r.step("resume with fresh evidence and a new execution budget")
	}
	finish := func(verdict, reason string) (*AutoReport, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r.Verdict, r.Reason = verdict, reason
		r.record(o, binding, mode)
		return r, nil
	}
	repair := o.Repair || taskContract(o.Task).needsReplay() || strings.Contains(o.Task, "修复")
	if !compete && len(o.Refs) == 0 && len(o.Files) == 0 && base.ID == target.ID {
		return finish("unknown", "no implementation changes; provide a candidate or an authorized development connection")
	}
	if workspaceCheck {
		gate := VerifyWorkspace(ctx, VerifyOptions{Cwd: o.Cwd, Base: o.Base, Deep: strategy.Deep, Regression: repair, Timeout: o.Timeout, ApproveConfig: o.Approve})
		r.Verification = gate
		if gate.Candidate != target.ID {
			return finish("unknown", "could not verify the same working snapshot: "+gate.Summary)
		}
		return finish(gate.Verdict, gate.Summary)
	}
	if compete && p.Stage == "checking" {
		target, err = p.restore(ctx, o, base, scope)
		if err != nil {
			return nil, err
		}
		r.OutputTokens = p.Tokens
		r.ReservedUSD = 0
		r.step("restored selected snapshot; no generation calls")
	} else if compete {
		if len(o.Agents) > 0 {
			p.Stage = "generating"
			if err := p.save(); err != nil {
				return nil, err
			}
		}
		c, err := r.selectCandidate(ctx, o)
		if err != nil {
			return nil, err
		}
		if c.selected == nil {
			if len(o.Agents) > 0 {
				p.Stage = "unresolved"
				if err := p.save(); err != nil {
					return nil, err
				}
			}
			if c.Verdict == "no_winner" && slices.ContainsFunc(c.Candidates, func(c Competitor) bool { return c.Verdict == "violated" }) {
				return finish("violated", "no passing candidate")
			}
			return finish("unknown", "no unique verified candidate: "+c.Verdict)
		}
		target = c.selected
		p.Tokens = r.OutputTokens
		p.Generated = map[string][]byte{}
		for path, f := range target.Files {
			p.Generated[path] = f.Content
		}
		r.step("independently replay winner " + c.Winner)
	}
	p.Selected = target.ID
	p.Stage = "checking"
	if err := p.save(); err != nil {
		return nil, err
	}
	opts := CauseOptions{Cwd: o.Cwd, Base: o.Base, Files: o.Files, Granularity: o.Granularity, Contract: o.Contract, Approve: o.Approve, Deep: strategy.Deep, MaxRuns: strategy.Trials, Minimize: true}
	if len(o.Refs) > 0 || compete {
		opts.Target = target.BaseCommit
	}
	if compete {
		opts.Files = nil
	}
	cause, err := analyzeFrozen(ctx, opts, base, target, p)
	if err != nil {
		return nil, err
	}
	r.Cause = cause
	switch cause.Verdict {
	case "minimal":
		r.Patch, r.PatchDigest = cause.Patch, cause.PatchDigest
		r.step(fmt.Sprintf("%d groups retained, %d removed", len(cause.Kept), len(cause.Removed)))
		return finish("satisfied", "confirmed repair under frozen checks")
	case "no_failure":
		if repair {
			return finish("unknown", "base already passes; add a reproducer or reviewed contract")
		}
		r.Patch, r.PatchDigest = cause.Patch, cause.PatchDigest
		return finish("satisfied", "base and implementation pass; no repair claim")
	case "not_fixed":
		return finish("violated", cause.Reason)
	default:
		return finish("unknown", cause.Reason)
	}
}

func (r *AutoReport) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Auto [%s] %s · %s/%s · deep=%t · %d comparable outcomes\n", r.Verdict, r.Reason, r.Strategy.Risk, r.Strategy.Category, r.Strategy.Deep, r.Strategy.History)
	fmt.Fprintf(&b, "Base %s · %d trials max · %d/%d reported/allocated output tokens · $%.4f output reserve · %s\n", r.Base, r.Strategy.Trials, r.OutputTokens, r.Strategy.Tokens, r.ReservedUSD, r.Elapsed)
	for _, step := range append(slices.Clone(r.Strategy.Reasons), r.Steps...) {
		fmt.Fprintln(&b, " -", step)
	}
	if r.Verification != nil {
		fmt.Fprintln(&b, r.Verification.Report)
	}
	if r.Competition != nil {
		b.WriteString(r.Competition.Text())
	}
	if r.Cause != nil {
		b.WriteString(r.Cause.Text())
	}
	return b.String()
}
