package reviewcmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/verification"
)

func initReviewTestRepo(t *testing.T) string {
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
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/rv\n\ngo 1.24\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "lib.go"), []byte("package rv\nfunc Mul(a, b int) int { return a * b }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "lib_test.go"), []byte("package rv\nimport \"testing\"\nfunc TestMul(t *testing.T) { if Mul(2, 3) != 6 { t.Fatal(\"bad\") } }\n"), 0o644)
	runGit("add", ".")
	runGit("commit", "-m", "init")
	return dir
}

func TestRunReviewLifecycleAndStaleInvalidation(t *testing.T) {
	dir := initReviewTestRepo(t)
	features := config.DefaultResolvedFeatures()
	features.ReviewEnabled = true

	state := NewSessionState(dir, features, verification.NewEvidenceStore(), nil)

	// 1. Run verification -> green bundle.
	out, rework := RunReview(context.Background(), state, "/review run ./...")
	if rework != "" {
		t.Fatalf("unexpected rework prompt: %q", rework)
	}
	if !strings.Contains(out, "PASS") || !state.LastBundle.ReadyToApply {
		t.Fatalf("expected passing ReadyToApply bundle:\n%s", out)
	}

	// 2. Simulate a subsequent file edit invalidating prior evidence (I3).
	state.Evidence.InvalidateAll()
	staleOut, _ := RunReview(context.Background(), state, "/review")
	if !strings.Contains(staleOut, "STALE") || state.LastBundle.ReadyToApply {
		t.Fatalf("expected STALE and ReadyToApply=false after invalidation:\n%s", staleOut)
	}

	// 3. JSON export contains bundle fields.
	jsonOut, _ := RunReview(context.Background(), state, "/review json")
	if !strings.Contains(jsonOut, `"candidate_snapshot_id"`) {
		t.Fatalf("unexpected json output:\n%s", jsonOut)
	}

	// 4. Review comment returns a rework prompt.
	_, rework = RunReview(context.Background(), state, "/review comment check negative inputs")
	if !strings.Contains(rework, "check negative inputs") {
		t.Fatalf("expected rework prompt to carry comment, got %q", rework)
	}
}

func TestRunSpeculateDisabledMessage(t *testing.T) {
	state := NewSessionState(t.TempDir(), config.DefaultResolvedFeatures(), nil, nil)
	out := RunSpeculate(context.Background(), state, "/speculate fix bug")
	if !strings.Contains(out, "disabled") || !strings.Contains(out, "worktree") {
		t.Fatalf("expected clear disabled hint, got:\n%s", out)
	}
}
