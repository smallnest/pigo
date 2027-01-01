package review

import (
	"context"
	"fmt"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// Both policies use identical observations. Only public tests may trigger
// fallback. Held-out tests run afterwards in independent worktrees.
type HistoricalPair struct {
	Commit   string      `json:"commit"`
	Parent   string      `json:"parent"`
	Omission string      `json:"omitted_file"`
	Public   []string    `json:"public"`
	Hidden   []string    `json:"held_out"`
	First    ReplayScore `json:"single"`
	Adaptive ReplayScore `json:"adaptive"`
	Fallback bool        `json:"fallback"`
}

type ReplayScore struct {
	Check       string        `json:"check"`
	Independent string        `json:"independent"`
	Duration    time.Duration `json:"policy_ns"`
}

type ReplayStats struct {
	Tasks         int           `json:"tasks"`
	Passed        int           `json:"passed"`
	FalseDelivery int           `json:"false_delivery"`
	Unknown       int           `json:"unknown"`
	Rejected      int           `json:"rejected"`
	Elapsed       time.Duration `json:"policy_ns"`
}

func (s *ReplayStats) add(o ReplayScore) {
	s.Tasks++
	s.Elapsed += o.Duration
	switch {
	case o.Check == "violated":
		s.Rejected++
	case o.Check != "satisfied" || o.Independent == "unknown":
		s.Unknown++
	case o.Independent == "satisfied":
		s.Passed++
	default:
		s.FalseDelivery++
	}
}

type HistoryEvaluation struct {
	Version   int              `json:"version"`
	Revision  string           `json:"revision"`
	Requested int              `json:"requested"`
	Budget    time.Duration    `json:"policy_budget_ns"`
	Single    ReplayStats      `json:"single"`
	Adaptive  ReplayStats      `json:"adaptive"`
	Pairs     []HistoricalPair `json:"pairs"`
}

var newTest = regexp.MustCompile(`(?m)^\+func (Test[A-Z0-9_]\w*)\(`)

func historyGitOutput(ctx context.Context, cwd string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = cwd
	data, err := cmd.Output()
	return string(data), err
}

func historySample(ctx context.Context, head *workspace.Baseline, count int) ([]HistoricalPair, error) {
	log, err := historyGitOutput(ctx, head.RepoRoot, "rev-list", "--first-parent", "--no-merges", "--parents", "--max-count=1000", head.BaseCommit, "--")
	if err != nil {
		return nil, err
	}
	var pairs []HistoricalPair
	for line := range strings.SplitSeq(log, "\n") {
		ids := strings.Fields(line)
		if len(ids) != 2 {
			continue
		}
		listing, err := historyGitOutput(ctx, head.RepoRoot, "diff", "--no-renames", "--diff-filter=M", "--name-only", "-z", ids[1], ids[0], "--", "*.go")
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for file := range strings.SplitSeq(listing, "\x00") {
			dir := path.Dir(file)
			if file == "" || strings.HasSuffix(file, "_test.go") || seen[dir] || strings.ContainsAny(dir, "[]?*:") {
				continue
			}
			seen[dir] = true
			diff, err := historyGitOutput(ctx, head.RepoRoot, "diff", "--no-renames", "--no-ext-diff", "--no-textconv", "--no-color", "-U0", ids[1], ids[0], "--", ":(glob)"+path.Join(dir, "*_test.go"))
			if err != nil {
				return nil, err
			}
			var names []string
			for _, match := range newTest.FindAllStringSubmatch(diff, -1) {
				names = append(names, match[1])
			}
			slices.Sort(names)
			names = slices.Compact(names)
			if len(names) < 2 {
				continue
			}
			p := HistoricalPair{Commit: ids[0], Parent: ids[1], Omission: file}
			for i, name := range names {
				if i%2 == 0 {
					p.Public = append(p.Public, name)
				} else {
					p.Hidden = append(p.Hidden, name)
				}
			}
			pairs = append(pairs, p)
			break
		}
		if len(pairs) == count {
			break
		}
	}
	return pairs, nil
}

func replayTests(ctx context.Context, b *workspace.Baseline, dir string, names []string) string {
	c := verification.Criterion{ID: "history", Verifier: "go_test", Args: []string{"."}, Dir: dir, RunPattern: "^(" + strings.Join(names, "|") + ")$", Expected: names}
	plan := verification.ValidationPlan{ID: behaviorPlanID(dir, c), Criteria: []verification.Criterion{c}}
	items, err := runChecks(ctx, b, ".", b.ID, plan, b.ID, nil)
	if err != nil || len(items) != 1 || ctx.Err() != nil {
		return "unknown"
	}
	e := items[0]
	if e.Ledger == nil {
		return "unknown"
	}
	if e.Status == verification.StatusFailed && len(e.Ledger.FailedTests) > 0 {
		return "violated"
	}
	if e.IsEffectivePass(b.ID) && len(e.Ledger.SkippedTests) == 0 && len(e.Ledger.MissingTests) == 0 {
		return "satisfied"
	}
	return "unknown"
}

func (p *HistoricalPair) replay(ctx context.Context, cwd string, budget time.Duration) error {
	target, err := workspace.CommitBaseline(ctx, cwd, p.Commit)
	if err != nil {
		return err
	}
	parent, err := workspace.CommitBaseline(ctx, cwd, p.Parent)
	if err != nil {
		return err
	}
	old, err := workspace.CommittedSource(ctx, parent, p.Omission, 512<<10)
	if err != nil {
		return err
	}
	first, err := target.WithFiles([]workspace.FileChange{{Path: p.Omission, AfterBytes: old, AfterMode: 0644, AfterKind: workspace.KindFile}})
	if err != nil {
		return err
	}
	dir := path.Dir(p.Omission)
	start := time.Now()
	run, stop := context.WithTimeout(ctx, budget)
	defer stop()
	p.First.Check = replayTests(run, first, dir, p.Public)
	p.First.Duration = time.Since(start)
	p.Adaptive = p.First
	if p.First.Check != "satisfied" && run.Err() == nil {
		p.Fallback = true
		p.Adaptive.Check = replayTests(run, target, dir, p.Public)
		p.Adaptive.Duration = time.Since(start)
	}
	stop()
	score := func(b *workspace.Baseline) string {
		check, cancel := context.WithTimeout(ctx, budget)
		defer cancel()
		return replayTests(check, b, dir, p.Hidden)
	}
	p.First.Independent = score(first)
	p.Adaptive.Independent = p.First.Independent
	if p.Fallback {
		p.Adaptive.Independent = score(target)
	}
	return ctx.Err()
}

func EvaluateHistory(ctx context.Context, cwd, ref string, count int, budget time.Duration) (*HistoryEvaluation, error) {
	if count < 1 || count > 100 || budget <= 0 {
		return nil, fmt.Errorf("expected 1–100 pairs and positive time budget")
	}
	head, err := workspace.CommitBaseline(ctx, cwd, ref)
	if err != nil {
		return nil, err
	}
	pairs, err := historySample(ctx, head, count)
	if err != nil {
		return nil, err
	}
	if len(pairs) == 0 {
		return nil, fmt.Errorf("no Go changes with two new test declarations in the same package")
	}
	r := &HistoryEvaluation{Version: 1, Revision: head.BaseCommit, Requested: count, Budget: budget, Pairs: pairs}
	for i := range r.Pairs {
		p := &r.Pairs[i]
		if err := p.replay(ctx, cwd, budget); err != nil {
			return nil, fmt.Errorf("%s: %w", p.Commit, err)
		}
		r.Single.add(p.First)
		r.Adaptive.add(p.Adaptive)
	}
	return r, nil
}
