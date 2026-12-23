package speculate

import (
	"context"
	"fmt"
	"sync"

	"github.com/smallnest/pigo/internal/review"
	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// Hypothesis describes one competing root-cause explanation to test before
// paying for a full patch implementation.
type Hypothesis struct {
	ID          string `json:"id"`
	Description string `json:"description"`
}

// ProbeOutcome reports the result of a low-cost falsification probe.
type ProbeOutcome struct {
	Falsified bool
	Note      string
	NewFacts  []string
	Usage     Usage
}

// FactBoard shares verified facts across surviving branches so workers never
// waste tokens rediscovering the same constraint.
type FactBoard struct {
	mu    sync.RWMutex
	facts []string
	seen  map[string]bool
}

// NewFactBoard returns an empty thread-safe FactBoard.
func NewFactBoard() *FactBoard {
	return &FactBoard{seen: map[string]bool{}}
}

// Add records a verified fact if not already present.
func (fb *FactBoard) Add(fact string) {
	if fb == nil || fact == "" {
		return
	}
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if fb.seen[fact] {
		return
	}
	fb.seen[fact] = true
	fb.facts = append(fb.facts, fact)
}

// List returns a copy of all shared verified facts.
func (fb *FactBoard) List() []string {
	if fb == nil {
		return nil
	}
	fb.mu.RLock()
	defer fb.mu.RUnlock()
	out := make([]string, len(fb.facts))
	copy(out, fb.facts)
	return out
}

// ProbeFunc tests whether a hypothesis is already falsified on the baseline.
type ProbeFunc func(ctx context.Context, baseline *workspace.Baseline, h Hypothesis, facts *FactBoard) (ProbeOutcome, error)

// WorkerFunc implements a candidate patch inside an isolated worktree derived
// from the frozen baseline.
type WorkerFunc func(ctx context.Context, cand *workspace.Candidate, h Hypothesis, facts *FactBoard, budget *BudgetTracker) (Usage, error)

// VerifyFunc runs the frozen ValidationPlan against a frozen candidate.
type VerifyFunc func(ctx context.Context, cand *workspace.Candidate, plan *verification.ValidationPlan) ([]verification.Evidence, error)

// RunRequest configures one hypothesis-first speculative run.
type RunRequest struct {
	Manager     *workspace.Manager
	Plan        *verification.ValidationPlan
	Hypotheses  []Hypothesis
	MaxBranches int
	Budget      Budget
	Probe       ProbeFunc
	Worker      WorkerFunc
	Verify      VerifyFunc
}

// CandidateOutcome holds the frozen winning or losing candidate result.
type CandidateOutcome struct {
	Hypothesis Hypothesis
	Candidate  *workspace.Candidate
	Patch      *workspace.PatchSet
	SnapshotID string
	Evidence   []verification.Evidence
	PassedAll  bool
	Eliminated string
}

// RunResult summarizes a speculative search without ever auto-applying changes
// to the user's main workspace.
type RunResult struct {
	Winner   *CandidateOutcome
	Outcomes []*CandidateOutcome
	Facts    []string
	Report   *review.RaceReport
	Budget   *BudgetTracker
}

// Run executes the v2 §4.6 workflow:
//  1. Run low-cost falsification probes against competing hypotheses.
//  2. Share verified facts on a common FactBoard.
//  3. Create up to MaxBranches isolated worktrees only for surviving hypotheses.
//  4. Run the independent Verifier on every frozen candidate using the frozen plan.
//  5. Destroy every non-winning candidate (terminating its background jobs, I6)
//     and return the winning PatchSet for explicit human approval (never auto-apply).
func Run(ctx context.Context, req RunRequest) (*RunResult, error) {
	if req.Manager == nil || req.Manager.Baseline == nil {
		return nil, fmt.Errorf("speculate: workspace manager with frozen baseline is required")
	}
	if req.Worker == nil || req.Verify == nil {
		return nil, fmt.Errorf("speculate: worker and verify callbacks are required")
	}
	maxBranches := req.MaxBranches
	if maxBranches < 1 {
		maxBranches = 2
	}
	budget := req.Budget
	if budget.MaxInputTokens == 0 && budget.MaxCostUSD == 0 && budget.MaxToolCalls == 0 {
		budget = DefaultBudget()
	}
	tracker := NewBudgetTracker(budget)
	facts := NewFactBoard()

	report := &review.RaceReport{}
	var survivors []Hypothesis

	// Phase 1: Falsify weak hypotheses before spinning up candidate worktrees.
	for _, h := range req.Hypotheses {
		if req.Probe != nil {
			out, err := req.Probe(ctx, req.Manager.Baseline, h, facts)
			if err != nil {
				report.Branches = append(report.Branches, review.BranchSummary{
					ID:         h.ID,
					Hypothesis: h.Description,
					Status:     verification.StatusInfrastructureError,
					Eliminated: "probe error: " + err.Error(),
				})
				continue
			}
			for _, f := range out.NewFacts {
				facts.Add(f)
			}
			_ = tracker.ConsumeWorker(out.Usage)
			if out.Falsified {
				report.Branches = append(report.Branches, review.BranchSummary{
					ID:         h.ID,
					Hypothesis: h.Description,
					Status:     verification.StatusSkipped,
					Eliminated: "falsified by probe",
					ProbeNote:  out.Note,
				})
				continue
			}
		}
		if len(survivors) < maxBranches {
			survivors = append(survivors, h)
		} else {
			report.Branches = append(report.Branches, review.BranchSummary{
				ID:         h.ID,
				Hypothesis: h.Description,
				Status:     verification.StatusSkipped,
				Eliminated: fmt.Sprintf("exceeded max_branches (%d)", maxBranches),
			})
		}
	}

	// Phase 2: Spawn surviving candidate worktrees in parallel (bounded by MaxParallelism).
	sem := make(chan struct{}, max(1, budget.MaxParallelism))
	outcomes := make([]*CandidateOutcome, len(survivors))
	var wg sync.WaitGroup
	for i, h := range survivors {
		wg.Add(1)
		go func(idx int, hyp Hypothesis) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			oc := &CandidateOutcome{Hypothesis: hyp}
			outcomes[idx] = oc

			cand, err := req.Manager.CreateCandidate(ctx, hyp.ID)
			if err != nil {
				oc.Eliminated = "create candidate: " + err.Error()
				return
			}
			oc.Candidate = cand

			usage, werr := req.Worker(cand.Ctx, cand, hyp, facts, tracker)
			if berr := tracker.ConsumeWorker(usage); berr != nil && werr == nil {
				werr = berr
			}
			if werr != nil {
				oc.Eliminated = "worker failed: " + werr.Error()
				return
			}

			ps, snapID, ferr := req.Manager.FreezeCandidate(ctx, cand)
			if ferr != nil {
				oc.Eliminated = "freeze candidate: " + ferr.Error()
				return
			}
			oc.Patch = ps
			oc.SnapshotID = snapID

			evs, verr := req.Verify(ctx, cand, req.Plan)
			if verr != nil {
				oc.Eliminated = "verifier error: " + verr.Error()
				return
			}
			oc.Evidence = evs
			oc.PassedAll = allRequiredPassed(req.Plan, evs, snapID)
			if !oc.PassedAll {
				oc.Eliminated = "did not satisfy all required frozen criteria"
			}
		}(i, h)
	}
	wg.Wait()

	// Phase 3: Select winner deterministically by frozen required criteria ONLY
	// (never by test count or AST size). Clean up every losing candidate (I6).
	var winner *CandidateOutcome
	for _, oc := range outcomes {
		if oc == nil {
			continue
		}
		st := verification.StatusFailed
		if oc.PassedAll {
			st = verification.StatusPassed
			if winner == nil {
				winner = oc
			} else {
				oc.Eliminated = "another surviving branch already passed all required criteria"
			}
		}
		report.Branches = append(report.Branches, review.BranchSummary{
			ID:         oc.Hypothesis.ID,
			Hypothesis: oc.Hypothesis.Description,
			Candidate:  oc.SnapshotID,
			Status:     st,
			Eliminated: oc.Eliminated,
		})
	}

	// Destroy every losing candidate right away (kills background jobs, I6).
	for _, oc := range outcomes {
		if oc != nil && oc.Candidate != nil && oc != winner {
			_ = req.Manager.Destroy(context.Background(), oc.Candidate)
		}
	}

	if winner != nil {
		report.WinnerID = winner.Hypothesis.ID
	}
	report.SharedFacts = facts.List()
	report.BudgetSummary = tracker.Summary()

	return &RunResult{
		Winner:   winner,
		Outcomes: outcomes,
		Facts:    facts.List(),
		Report:   report,
		Budget:   tracker,
	}, nil
}

func allRequiredPassed(plan *verification.ValidationPlan, evs []verification.Evidence, snapID string) bool {
	if plan == nil || len(plan.Criteria) == 0 {
		if len(evs) == 0 {
			return false
		}
		for _, ev := range evs {
			if !ev.IsEffectivePass(snapID) {
				return false
			}
		}
		return true
	}
	for _, c := range plan.Criteria {
		if !c.Required {
			continue
		}
		ok := false
		for _, ev := range evs {
			if ev.CriterionID == c.ID && ev.IsEffectivePass(snapID) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}
