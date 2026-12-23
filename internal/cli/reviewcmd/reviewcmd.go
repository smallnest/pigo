// Package reviewcmd provides the shared /review and /speculate command
// handlers consumed by both the line REPL and the full-screen TUI.
package reviewcmd

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/review"
	"github.com/smallnest/pigo/internal/runtime"
	"github.com/smallnest/pigo/internal/speculate"
	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// SpeculateRunner allows callers or tests to inject a live model-backed
// hypothesis-first speculative run without coupling reviewcmd to provider setup.
type SpeculateRunner func(ctx context.Context, state *SessionState, goal string) (*speculate.RunResult, error)

// SessionState holds the per-session verification/review/speculation state.
type SessionState struct {
	mu            sync.Mutex
	Cwd           string
	Features      config.ResolvedFeatures
	Evidence      *verification.EvidenceStore
	Workspace     *workspace.Manager
	LastBundle    *review.Bundle
	LastCandidate *workspace.Candidate
	LastPatch     *workspace.PatchSet
	LastRace      *review.RaceReport
	RunSpeculate  SpeculateRunner
}

// NewSessionState initializes a SessionState bound to cwd and resolved features.
func NewSessionState(cwd string, features config.ResolvedFeatures, ev *verification.EvidenceStore, ws *workspace.Manager) *SessionState {
	if ev == nil && features.ReviewEnabled {
		ev = verification.NewEvidenceStore()
	}
	return &SessionState{
		Cwd:       cwd,
		Features:  features,
		Evidence:  ev,
		Workspace: ws,
	}
}

// RegisterCommands registers /review and /speculate in /help only when their
// respective feature switches are enabled, preserving user prompt templates
// (such as review.md) when disabled.
func RegisterCommands(reg *runtime.SlashRegistry, state *SessionState) {
	if reg == nil || state == nil {
		return
	}
	if state.Features.ReviewEnabled {
		reg.AddBuiltin(runtime.SlashCommand{
			Name:         "review",
			ArgumentHint: "[run [pkg...] | json | apply | comment <note>]",
			Description:  "inspect version-bound verification evidence and risks",
			Action:       func(string) string { return "" },
		})
	}
	if state.Features.SpeculateEnabled {
		reg.AddBuiltin(runtime.SlashCommand{
			Name:         "speculate",
			ArgumentHint: "[status | <goal>]",
			Description:  "run hypothesis-first dual-branch search in isolated worktrees",
			Action:       func(string) string { return "" },
		})
	}
}

// RunReview handles `/review [run [pkg...] | json | apply | comment <note>]`.
// When reworkPrompt is non-empty, the caller should submit it as the next turn
// so human review feedback drives targeted rework.
func RunReview(ctx context.Context, state *SessionState, line string) (output string, reworkPrompt string) {
	if state == nil {
		return "review is unavailable (no active session state)\n", ""
	}
	if !state.Features.ReviewEnabled {
		return "review is disabled. Enable it with [review] enabled = true in config.toml, /config review.enabled on, or --review.\n", ""
	}

	fields := strings.Fields(line)
	sub := ""
	if len(fields) >= 2 {
		sub = strings.ToLower(fields[1])
	}

	switch sub {
	case "", "status":
		state.mu.Lock()
		b := state.LastBundle
		ev := state.Evidence
		state.mu.Unlock()
		if b == nil {
			if ev != nil && len(ev.All()) > 0 {
				b = review.BuildBundle(review.BuildInput{
					ID:        "rev-current",
					TaskTitle: filepath.Base(state.Cwd),
					Evidence:  ev,
				})
				state.mu.Lock()
				state.LastBundle = b
				state.mu.Unlock()
				return review.RenderText(b), ""
			}
			return "no review bundle yet. Run `/review run [pkg...]` to collect version-bound verification evidence.\n", ""
		}
		// Rebuild against the live EvidenceStore so stale invalidations (I3)
		// are always reflected immediately on display.
		rebuilt := review.BuildBundle(review.BuildInput{
			ID:                  b.ID,
			TaskTitle:           b.TaskTitle,
			BaseSnapshotID:      b.BaseSnapshotID,
			CandidateSnapshotID: b.CandidateSnapshotID,
			Patch:               state.LastPatch,
			Plan: &verification.ValidationPlan{
				ID:       "review-plan",
				Criteria: criteriaFromBundle(b),
			},
			Evidence:    state.Evidence,
			Speculation: state.LastRace,
		})
		state.mu.Lock()
		state.LastBundle = rebuilt
		state.mu.Unlock()
		return review.RenderText(rebuilt), ""

	case "run":
		pkgs := fields[2:]
		if len(pkgs) == 0 {
			pkgs = []string{"./..."}
		}
		b, err := runVerificationBundle(ctx, state, pkgs)
		if err != nil {
			return fmt.Sprintf("review run failed: %v\n", err), ""
		}
		return review.RenderText(b), ""

	case "json":
		state.mu.Lock()
		b := state.LastBundle
		state.mu.Unlock()
		if b == nil {
			return "no review bundle yet. Run `/review run` first.\n", ""
		}
		raw, err := review.RenderJSON(b)
		if err != nil {
			return fmt.Sprintf("review json error: %v\n", err), ""
		}
		return raw + "\n", ""

	case "apply":
		state.mu.Lock()
		b := state.LastBundle
		ps := state.LastPatch
		cwd := state.Cwd
		state.mu.Unlock()
		if ps == nil || ps.IsEmpty() {
			return "no pending candidate patch to apply (direct workspace edits are already on disk).\n", ""
		}
		if b == nil || !b.ReadyToApply || !b.EvidenceConsistent {
			return "refusing to apply patch: required criteria are not passing or evidence is stale. Run `/review run` first.\n", ""
		}
		journalDir := filepath.Join(cwd, ".pigo", "journal")
		rec, err := workspace.ApplyWithJournal(cwd, ps, journalDir)
		if err != nil {
			return fmt.Sprintf("review apply aborted: %v\n", err), ""
		}
		return fmt.Sprintf("applied %d change(s) with recovery journal (%s).\n", len(rec.Applied), rec.PatchDigest), ""

	case "comment":
		note := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), fields[0]))
		note = strings.TrimSpace(strings.TrimPrefix(note, fields[1]))
		if note == "" {
			return "usage: /review comment <feedback>\n", ""
		}
		state.mu.Lock()
		b := state.LastBundle
		state.mu.Unlock()
		prompt := review.FormatRevisionPrompt(b, note)
		return fmt.Sprintf("queued review feedback for rework (%d chars).\n", len(prompt)), prompt

	default:
		return "usage: /review [status | run [pkg...] | json | apply | comment <feedback>]\n", ""
	}
}

func runVerificationBundle(ctx context.Context, state *SessionState, pkgs []string) (*review.Bundle, error) {
	baseSnapID := "base-direct"
	candSnapID := fmt.Sprintf("cand-%d", time.Now().UnixNano())
	targetDir := state.Cwd
	var ps *workspace.PatchSet

	if state.Workspace != nil && state.Workspace.Baseline != nil {
		baseSnapID = state.Workspace.Baseline.ID
		cand, err := state.Workspace.CreateCandidate(ctx, "review")
		if err == nil {
			defer func() { _ = state.Workspace.Destroy(context.Background(), cand) }()
			ps, candSnapID, err = state.Workspace.FreezeCandidate(ctx, cand)
			if err != nil {
				return nil, err
			}
			targetDir = cand.Dir
		}
	} else {
		if base, err := workspace.CaptureBaseline(ctx, state.Cwd, workspace.BaselineOptions{}); err == nil {
			baseSnapID = base.BaseCommit
			candSnapID = base.ID
			ps, _ = workspace.DiffAgainstBaseline(ctx, base, state.Cwd, candSnapID)
		}
	}

	patchDig := ""
	if ps != nil {
		patchDig = ps.Digest()
	}

	plan := &verification.ValidationPlan{
		ID:        fmt.Sprintf("plan-%d", time.Now().Unix()),
		Title:     "Review verification for " + strings.Join(pkgs, " "),
		CreatedAt: time.Now().UTC(),
		Criteria: []verification.Criterion{
			{ID: "build", Title: "go build " + strings.Join(pkgs, " "), Verifier: "build", Args: pkgs, Required: true},
			{ID: "go_test", Title: "go test -json -count=1 " + strings.Join(pkgs, " "), Verifier: "go_test", Args: pkgs, Required: true},
		},
	}
	if state.Features.ReviewLevel == config.ReviewLevelThorough {
		plan.Criteria = append(plan.Criteria, verification.Criterion{
			ID:       "race",
			Title:    "go test -race -json -count=1 " + strings.Join(pkgs, " "),
			Verifier: "race",
			Args:     pkgs,
			Required: true,
		})
	}

	if state.Evidence == nil {
		state.Evidence = verification.NewEvidenceStore()
	}
	for _, crit := range plan.Criteria {
		var v verification.Verifier
		switch crit.Verifier {
		case "build":
			v = verification.BuildVerifier{}
		case "race":
			v = verification.GoTestVerifier{Race: true}
		default:
			v = verification.GoTestVerifier{}
		}
		evs, err := v.Run(ctx, verification.VerifyRequest{
			BaseSnapshotID:      baseSnapID,
			CandidateSnapshotID: candSnapID,
			PatchDigest:         patchDig,
			ValidationPlanID:    plan.ID,
			WorkingDir:          targetDir,
			Criterion:           crit,
		})
		if err != nil {
			return nil, err
		}
		state.Evidence.RecordAll(evs...)
	}

	state.mu.Lock()
	lastRace := state.LastRace
	state.mu.Unlock()

	b := review.BuildBundle(review.BuildInput{
		ID:                  fmt.Sprintf("rev-%d", time.Now().Unix()),
		TaskTitle:           filepath.Base(state.Cwd),
		BaseSnapshotID:      baseSnapID,
		CandidateSnapshotID: candSnapID,
		Patch:               ps,
		Plan:                plan,
		Evidence:            state.Evidence,
		Speculation:         lastRace,
	})

	state.mu.Lock()
	state.LastBundle = b
	state.LastPatch = ps
	state.mu.Unlock()
	return b, nil
}

func criteriaFromBundle(b *review.Bundle) []verification.Criterion {
	if b == nil {
		return nil
	}
	out := make([]verification.Criterion, 0, len(b.Criteria))
	for _, cr := range b.Criteria {
		out = append(out, verification.Criterion{
			ID:       cr.CriterionID,
			Title:    cr.Title,
			Required: cr.Required,
		})
	}
	return out
}

// RunSpeculate handles `/speculate [status | <goal>]`.
func RunSpeculate(ctx context.Context, state *SessionState, line string) string {
	if state == nil {
		return "speculate is unavailable (no active session state)\n"
	}
	if !state.Features.SpeculateEnabled || state.Features.WorkspaceMode != config.WorkspaceModeWorktree {
		return "speculate is disabled. Enable it with:\n" +
			"  [workspace]\n  mode = \"worktree\"\n" +
			"  [speculate]\n  enabled = true\n" +
			"or launch with: --workspace=worktree --speculate\n"
	}
	arg := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "/speculate"))
	if arg == "" || arg == "status" {
		state.mu.Lock()
		r := state.LastRace
		state.mu.Unlock()
		if r == nil {
			return "no speculative run yet. Run `/speculate <goal>` to evaluate competing hypotheses.\n"
		}
		var b strings.Builder
		fmt.Fprintf(&b, "last speculate winner: %s\n", r.WinnerID)
		for _, br := range r.Branches {
			fmt.Fprintf(&b, "- %s: %s (%s) %s\n", br.ID, br.Hypothesis, br.Status, br.Eliminated)
		}
		if r.BudgetSummary != "" {
			fmt.Fprintf(&b, "budget: %s\n", r.BudgetSummary)
		}
		return b.String()
	}
	if state.Workspace == nil {
		return "speculate requires a git repository baseline (workspace manager not initialized).\n"
	}
	if state.RunSpeculate == nil {
		return fmt.Sprintf("speculate ready on baseline %s (max_branches=%d), goal=%q.\nConnect a SpeculateRunner to dispatch model workers for each surviving hypothesis.\n",
			state.Workspace.Baseline.ID, state.Features.MaxBranches, arg)
	}
	res, err := state.RunSpeculate(ctx, state, arg)
	if err != nil {
		return fmt.Sprintf("speculate failed: %v\n", err)
	}
	state.mu.Lock()
	state.LastRace = res.Report
	if res.Winner != nil {
		state.LastPatch = res.Winner.Patch
		state.LastCandidate = res.Winner.Candidate
	}
	state.mu.Unlock()

	var out strings.Builder
	fmt.Fprintf(&out, "speculate completed: winner=%s\n", res.Report.WinnerID)
	for _, br := range res.Report.Branches {
		fmt.Fprintf(&out, "- %s: %s (%s) %s\n", br.ID, br.Hypothesis, br.Status, br.Eliminated)
	}
	fmt.Fprintf(&out, "budget: %s\n", res.Report.BudgetSummary)
	return out.String()
}
