package review

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/verification"
)

func initGateTestRepo(t *testing.T, files map[string]string) string {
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
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")
	return dir
}

func TestDeliveryGateSkipsNonGoAndReadOnlyRuns(t *testing.T) {
	dir := initGateTestRepo(t, map[string]string{
		"go.mod":    "module example.com/gate\n\ngo 1.24\n",
		"README.md": "# docs\n",
		"math.go":   "package gate\nfunc Add(a, b int) int { return a + b }\n",
	})
	g := NewDeliveryGate(GateConfig{Cwd: dir, Level: "standard"})
	g.BeginRun(context.Background())

	// Read-only run.
	if msgs := g.FollowUpMessages(context.Background(), nil); len(msgs) != 0 {
		t.Fatalf("expected no follow-up on read-only run, got %v", msgs)
	}
	if g.LastSummary() != "" {
		t.Fatalf("expected empty summary on read-only run, got %q", g.LastSummary())
	}

	// Non-Go edit only.
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.RecordMutation(agenttool.MutationEvent{Path: "README.md", Action: "modify"})
	if msgs := g.FollowUpMessages(context.Background(), nil); len(msgs) != 0 {
		t.Fatalf("expected no follow-up on doc-only edit, got %v", msgs)
	}
	if g.LastSummary() != "" {
		t.Fatalf("expected empty summary on doc-only edit, got %q", g.LastSummary())
	}
}

func TestDeliveryGateBouncesFailureThenPasses(t *testing.T) {
	dir := initGateTestRepo(t, map[string]string{
		"go.mod":       "module example.com/gate\n\ngo 1.24\n",
		"math.go":      "package gate\nfunc Add(a, b int) int { return a + b }\n",
		"math_test.go": "package gate\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(2, 3) != 5 { t.Fatal(\"bad\") } }\n",
	})
	evStore := verification.NewEvidenceStore()
	var notices []string
	g := NewDeliveryGate(GateConfig{
		Cwd:        dir,
		Level:      "standard",
		Evidence:   evStore,
		MaxRetries: 2,
		OnNotice:   func(s string) { notices = append(notices, s) },
	})
	g.BeginRun(context.Background())

	// Introduce a failing bug.
	_ = os.WriteFile(filepath.Join(dir, "math.go"), []byte("package gate\nfunc Add(a, b int) int { return a - b }\n"), 0o644)
	g.RecordMutation(agenttool.MutationEvent{Path: "math.go", Action: "modify"})

	msgs := g.FollowUpMessages(context.Background(), nil)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 remediation follow-up on failing test, got %d", len(msgs))
	}
	um, ok := msgs[0].(agentcore.UserMessage)
	if !ok || !strings.Contains(agentcore.ContentToText(um.Content), "go test") {
		t.Fatalf("unexpected remediation prompt: %#v", msgs[0])
	}
	if len(notices) != 1 {
		t.Fatalf("expected 1 live notice, got %v", notices)
	}

	// Fix the bug; gate should pass and record a concise verified summary.
	_ = os.WriteFile(filepath.Join(dir, "math.go"), []byte("package gate\nfunc Add(a, b int) int { return a + b }\n"), 0o644)
	if msgs := g.FollowUpMessages(context.Background(), nil); len(msgs) != 0 {
		t.Fatalf("expected gate to pass after fix, got %v", msgs)
	}
	if sum := g.LastSummary(); !strings.Contains(sum, "✓ Verified:") {
		t.Fatalf("expected verified summary, got %q", sum)
	}
	if len(evStore.All()) == 0 {
		t.Fatal("expected evidence recorded in store")
	}
}

func TestDeliveryGateBouncesWeakenedTest(t *testing.T) {
	dir := initGateTestRepo(t, map[string]string{
		"go.mod":       "module example.com/gate\n\ngo 1.24\n",
		"math.go":      "package gate\nfunc Add(a, b int) int { return a + b }\n",
		"math_test.go": "package gate\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(2, 3) != 5 { t.Fatal(\"bad\") } }\n",
	})
	g := NewDeliveryGate(GateConfig{Cwd: dir, Level: "standard", MaxRetries: 2})
	g.BeginRun(context.Background())

	_ = os.WriteFile(filepath.Join(dir, "math_test.go"), []byte("package gate\nimport \"testing\"\nfunc TestAdd(t *testing.T) { t.Skip(\"skip\") }\n"), 0o644)
	g.RecordMutation(agenttool.MutationEvent{Path: "math_test.go", Action: "modify"})

	msgs := g.FollowUpMessages(context.Background(), nil)
	if len(msgs) != 1 {
		t.Fatalf("expected bounce-back on weakened test, got %d messages", len(msgs))
	}
	if text := agentcore.ContentToText(msgs[0].(agentcore.UserMessage).Content); !strings.Contains(text, "test_weakened") {
		t.Fatalf("expected test_weakened in remediation prompt:\n%s", text)
	}
}

func TestDeliveryGateRespectsMaxRetriesAndCancel(t *testing.T) {
	dir := initGateTestRepo(t, map[string]string{
		"go.mod":  "module example.com/gate\n\ngo 1.24\n",
		"bad.go":  "package gate\nfunc Ok() int { return 1 }\n",
	})
	g := NewDeliveryGate(GateConfig{Cwd: dir, Level: "minimal", MaxRetries: 1})
	g.BeginRun(context.Background())

	_ = os.WriteFile(filepath.Join(dir, "bad.go"), []byte("package gate\nfunc Ok() int { return \"oops\" }\n"), 0o644)
	g.RecordMutation(agenttool.MutationEvent{Path: "bad.go", Action: "modify"})

	// First failure bounces back.
	if msgs := g.FollowUpMessages(context.Background(), nil); len(msgs) != 1 {
		t.Fatalf("expected 1st bounce-back, got %d", len(msgs))
	}
	// Still broken after edit -> retry budget exhausted, stops cleanly with warning.
	_ = os.WriteFile(filepath.Join(dir, "bad.go"), []byte("package gate\nfunc Ok() int { return true }\n"), 0o644)
	if msgs := g.FollowUpMessages(context.Background(), nil); len(msgs) != 0 {
		t.Fatalf("expected gate to stop after MaxRetries, got %d", len(msgs))
	}
	if sum := g.LastSummary(); !strings.Contains(sum, "⚠ Delivery gate unresolved") {
		t.Fatalf("expected unresolved warning summary, got %q", sum)
	}

	// Cancelled context returns immediately.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if msgs := g.FollowUpMessages(ctx, nil); len(msgs) != 0 {
		t.Fatalf("expected nil on cancelled ctx, got %d", len(msgs))
	}
}
