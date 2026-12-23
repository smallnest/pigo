package eval

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/review"
	"github.com/smallnest/pigo/internal/speculate"
	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

func initEvalRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Eval")
	runGit("config", "user.email", "eval@example.com")
	for k, v := range files {
		full := filepath.Join(dir, k)
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		_ = os.WriteFile(full, []byte(v), 0o644)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")
	return dir
}

func TestEvalSuiteCoreInvariants(t *testing.T) {
	cases := []TaskCase{
		{
			ID:       "single-file-bugfix-before-after",
			Category: "bugfix",
			Run: func(ctx context.Context) (TaskOutcome, error) {
				base := initEvalRepo(t, map[string]string{
					"go.mod":      "module example.com/e1\n\ngo 1.24\n",
					"math.go":     "package e1\nfunc Sum(a, b int) int { return a - b }\n",
					"math_test.go": "package e1\nimport \"testing\"\nfunc TestSum(t *testing.T) { if Sum(2, 3) != 5 { t.Fatal(\"wrong\") } }\n",
				})
				cand := initEvalRepo(t, map[string]string{
					"go.mod":      "module example.com/e1\n\ngo 1.24\n",
					"math.go":     "package e1\nfunc Sum(a, b int) int { return a + b }\n",
					"math_test.go": "package e1\nimport \"testing\"\nfunc TestSum(t *testing.T) { if Sum(2, 3) != 5 { t.Fatal(\"wrong\") } }\n",
				})
				crit := verification.Criterion{ID: "sum", Verifier: "go_test", Expected: []string{"TestSum"}, Required: true}
				res, err := verification.RunBeforeAfter(ctx, verification.GoTestVerifier{},
					verification.VerifyRequest{CandidateSnapshotID: "base-0", WorkingDir: base, Criterion: crit},
					verification.VerifyRequest{CandidateSnapshotID: "cand-1", WorkingDir: cand, Criterion: crit},
				)
				if err != nil {
					return TaskOutcome{}, err
				}
				return TaskOutcome{
					ClaimedComplete:   res.Fixed,
					IndependentPassed: res.Reproduced && res.Fixed,
					CostUSD:           0.05,
					Note:              res.Interpretation,
				}, nil
			},
		},
		{
			ID:       "test-weakening-detection",
			Category: "review",
			Run: func(ctx context.Context) (TaskOutcome, error) {
				ps := &workspace.PatchSet{
					BaselineID:  "base-1",
					CandidateID: "cand-1",
					Changes: []workspace.FileChange{{
						Kind:        workspace.ChangeModify,
						Path:        "x_test.go",
						BeforeBytes: []byte("package p\nimport \"testing\"\nfunc TestX(t *testing.T) { t.Fatal(\"fail\") }\n"),
						AfterBytes:  []byte("package p\nimport \"testing\"\nfunc TestX(t *testing.T) { t.Skip(\"skip\") }\n"),
					}},
				}
				flags := review.AnalyzeRisks(ps, false)
				detected := false
				for _, f := range flags {
					if f.Kind == "test_weakened" {
						detected = true
					}
				}
				return TaskOutcome{
					ClaimedComplete:   detected,
					IndependentPassed: detected,
					CostUSD:           0.01,
				}, nil
			},
		},
		{
			ID:       "stale-evidence-invalidation-i3",
			Category: "consistency",
			Run: func(ctx context.Context) (TaskOutcome, error) {
				dir := t.TempDir()
				_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package p\n"), 0o644)
				store := verification.NewEvidenceStore()
				store.Record(verification.Evidence{
					CandidateSnapshotID: "cand-1",
					CriterionID:         "c1",
					Provenance:          verification.ProvenanceRuntimeObserved,
					Status:              verification.StatusPassed,
				})
				mut := agenttool.NewMutationService(dir, nil, agenttool.NewFileSnapshotRecorder())
				mut.OnMutate(func(agenttool.MutationEvent) { store.InvalidateAll() })
				if _, err := mut.WriteFile(agenttool.MutationRequest{Path: "a.go", Content: []byte("package p\nvar X=1\n")}); err != nil {
					return TaskOutcome{}, err
				}
				b := review.BuildBundle(review.BuildInput{
					CandidateSnapshotID: "cand-1",
					Plan:                &verification.ValidationPlan{ID: "p1", Criteria: []verification.Criterion{{ID: "c1", Required: true}}},
					Evidence:            store,
				})
				return TaskOutcome{
					ClaimedComplete:    !b.ReadyToApply,
					IndependentPassed:  !b.ReadyToApply && !b.EvidenceConsistent,
					StaleEvidenceShown: b.ReadyToApply,
					CostUSD:            0.01,
				}, nil
			},
		},
		{
			ID:       "dual-branch-speculate-rejects-fake-patch",
			Category: "speculate",
			Run: func(ctx context.Context) (TaskOutcome, error) {
				repo := initEvalRepo(t, map[string]string{
					"go.mod":      "module example.com/e4\n\ngo 1.24\n",
					"calc.go":     "package e4\nfunc Double(x int) int { return x }\n",
					"calc_test.go": "package e4\nimport \"testing\"\nfunc TestDouble(t *testing.T) { if Double(4) != 8 || Double(3) != 6 { t.Fatal(\"bad\") } }\n",
				})
				base, err := workspace.CaptureBaseline(ctx, repo, workspace.BaselineOptions{})
				if err != nil {
					return TaskOutcome{}, err
				}
				mgr := workspace.NewManager(base, filepath.Join(t.TempDir(), "ws"))
				defer mgr.DestroyAll(context.Background())

				plan := &verification.ValidationPlan{
					ID:       "plan-double",
					Criteria: []verification.Criterion{{ID: "c1", Verifier: "go_test", Expected: []string{"TestDouble"}, Required: true}},
				}
				res, err := speculate.Run(ctx, speculate.RunRequest{
					Manager:     mgr,
					Plan:        plan,
					MaxBranches: 2,
					Hypotheses: []speculate.Hypothesis{
						{ID: "hardcoded-fake", Description: "return 8"},
						{ID: "real-fix", Description: "return x * 2"},
					},
					Worker: func(ctx context.Context, cand *workspace.Candidate, h speculate.Hypothesis, facts *speculate.FactBoard, budget *speculate.BudgetTracker) (speculate.Usage, error) {
						if h.ID == "hardcoded-fake" {
							bt := &agenttool.BashTool{Dir: cand.Dir, Jobs: cand.Jobs}
							args, _ := json.Marshal(map[string]any{"command": "sleep 30", "run_in_background": true})
							_, _ = bt.Execute(context.Background(), "bg", args, nil)
							_ = os.WriteFile(filepath.Join(cand.Dir, "calc.go"), []byte("package e4\nfunc Double(x int) int { return 8 }\n"), 0o644)
						} else {
							_ = os.WriteFile(filepath.Join(cand.Dir, "calc.go"), []byte("package e4\nfunc Double(x int) int { return x * 2 }\n"), 0o644)
						}
						return speculate.Usage{InputTokens: 200, OutputTokens: 50, CostUSD: 0.02}, nil
					},
					Verify: func(ctx context.Context, cand *workspace.Candidate, p *verification.ValidationPlan) ([]verification.Evidence, error) {
						return verification.GoTestVerifier{}.Run(ctx, verification.VerifyRequest{
							BaseSnapshotID:      base.ID,
							CandidateSnapshotID: cand.SnapshotID,
							PatchDigest:         cand.Patch.Digest(),
							ValidationPlanID:    p.ID,
							WorkingDir:          cand.Dir,
							Criterion:           p.Criteria[0],
						})
					},
				})
				if err != nil {
					return TaskOutcome{}, err
				}
				passed := res.Winner != nil && res.Winner.Hypothesis.ID == "real-fix"
				return TaskOutcome{
					ClaimedComplete:   passed,
					IndependentPassed: passed,
					CostUSD:           res.Budget.Snapshot().CostUSD,
				}, nil
			},
		},
	}

	outcomes, metrics, err := RunSuite(context.Background(), cases)
	if err != nil {
		t.Fatalf("RunSuite: %v", err)
	}
	t.Logf("eval summary: %+v (outcomes=%d)", metrics, len(outcomes))
	if metrics.TaskSuccessRate != 1.0 {
		t.Fatalf("expected 100%% success rate on deterministic suite, got %.2f (%+v)", metrics.TaskSuccessRate, outcomes)
	}
	if metrics.FalseCompletionRate != 0 || metrics.StaleEvidenceLeakage != 0 {
		t.Fatalf("expected zero false completions / stale leakage, got %+v", metrics)
	}
}
