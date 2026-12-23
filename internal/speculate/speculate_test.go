package speculate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

func initGoGitRepo(t *testing.T) string {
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
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/spec\n\ngo 1.24\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "calc.go"), []byte("package spec\nfunc Add(a, b int) int { return a - b }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "calc_test.go"), []byte("package spec\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(2, 3) != 5 { t.Fatal(\"wrong\") } }\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "init")
	return dir
}

func TestBudgetReservesVerificationSlice(t *testing.T) {
	bt := NewBudgetTracker(Budget{
		MaxInputTokens:              1000,
		VerificationReserveFraction: 0.20,
	})
	if err := bt.ConsumeWorker(Usage{InputTokens: 700}); err != nil {
		t.Fatalf("expected 700 <= 800 worker cap: %v", err)
	}
	if err := bt.ConsumeWorker(Usage{InputTokens: 150}); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("expected ErrBudgetExhausted protecting 20%% reserve, got %v", err)
	}
	// Reserved 200 tokens are still available to verification!
	if err := bt.ConsumeVerification(Usage{InputTokens: 200}); err != nil {
		t.Fatalf("verification should spend from reserve: %v", err)
	}
}

func TestSpeculateFalsifiesBadHypothesisSelectsWinnerAndCleansLoser(t *testing.T) {
	repo := initGoGitRepo(t)
	base, err := workspace.CaptureBaseline(context.Background(), repo, workspace.BaselineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mgr := workspace.NewManager(base, filepath.Join(t.TempDir(), "ws"))
	t.Cleanup(func() { mgr.DestroyAll(context.Background()) })

	plan := &verification.ValidationPlan{
		ID: "plan-add",
		Criteria: []verification.Criterion{
			{ID: "c1", Title: "TestAdd passes", Verifier: "go_test", Expected: []string{"TestAdd"}, Required: true},
		},
	}

	var loserDir string
	res, err := Run(context.Background(), RunRequest{
		Manager:     mgr,
		Plan:        plan,
		MaxBranches: 2,
		Budget:      DefaultBudget(),
		Hypotheses: []Hypothesis{
			{ID: "H0-falsified", Description: "wrong module file"},
			{ID: "H1-bad-patch", Description: "returns constant 0"},
			{ID: "H2-real-fix", Description: "uses a + b"},
		},
		Probe: func(ctx context.Context, baseline *workspace.Baseline, h Hypothesis, facts *FactBoard) (ProbeOutcome, error) {
			if h.ID == "H0-falsified" {
				return ProbeOutcome{Falsified: true, Note: "go.mod is valid"}, nil
			}
			return ProbeOutcome{NewFacts: []string{"Add subtracts instead of adding"}}, nil
		},
		Worker: func(ctx context.Context, cand *workspace.Candidate, h Hypothesis, facts *FactBoard, budget *BudgetTracker) (Usage, error) {
			if len(facts.List()) == 0 {
				t.Error("expected shared fact from probe on FactBoard")
			}
			if h.ID == "H1-bad-patch" {
				loserDir = cand.Dir
				// Launch a background job on the losing candidate to verify I6 cleanup.
				bt := &agenttool.BashTool{Dir: cand.Dir, Jobs: cand.Jobs}
				args, _ := json.Marshal(map[string]any{"command": "sleep 30", "run_in_background": true})
				_, _ = bt.Execute(context.Background(), "bg", args, nil)
				_ = os.WriteFile(filepath.Join(cand.Dir, "calc.go"), []byte("package spec\nfunc Add(a, b int) int { return 0 }\n"), 0o644)
			} else {
				_ = os.WriteFile(filepath.Join(cand.Dir, "calc.go"), []byte("package spec\nfunc Add(a, b int) int { return a + b }\n"), 0o644)
			}
			return Usage{InputTokens: 100, OutputTokens: 50, ToolCalls: 1}, nil
		},
		Verify: func(ctx context.Context, cand *workspace.Candidate, p *verification.ValidationPlan) ([]verification.Evidence, error) {
			v := verification.GoTestVerifier{}
			return v.Run(ctx, verification.VerifyRequest{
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
		t.Fatalf("Run: %v", err)
	}
	if res.Winner == nil || res.Winner.Hypothesis.ID != "H2-real-fix" {
		t.Fatalf("expected H2-real-fix winner, got %+v (report=%+v)", res.Winner, res.Report)
	}
	// Main repo must remain untouched (no auto-apply).
	mainCalc, _ := os.ReadFile(filepath.Join(repo, "calc.go"))
	if string(mainCalc) != "package spec\nfunc Add(a, b int) int { return a - b }\n" {
		t.Fatalf("main workspace must not be auto-modified: %s", mainCalc)
	}
	// Losing candidate directory must be cleaned up (I6).
	if loserDir != "" {
		if _, err := os.Stat(loserDir); !os.IsNotExist(err) {
			t.Fatalf("losing candidate dir should be removed, stat err = %v", err)
		}
	}
}
