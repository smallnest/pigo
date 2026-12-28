package run

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/verification"
)

func toolNames(env Env) map[string]bool {
	m := make(map[string]bool, len(env.Tools))
	for _, t := range env.Tools {
		m[t.Name()] = true
	}
	return m
}

func TestSetupEnvDefaultFeaturesZeroOverhead(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-test")
	dir := t.TempDir()
	env, err := SetupEnvWithFeatures("gpt-4o-mini", "", "", "openai", "sk-test", false, true, "", nil, false, ToolPolicy{}, dir, config.DefaultResolvedFeatures())
	if err != nil {
		t.Fatalf("SetupEnvWithFeatures: %v", err)
	}
	defer env.CloseFeatures()
	if env.Mutation != nil || env.Evidence != nil || env.Semantic != nil || env.Workspace != nil {
		t.Fatalf("expected all optional subsystem handles nil when disabled")
	}
	names := toolNames(env)
	for _, sem := range []string{"repo_map", "symbol_inspect", "blast_radius", "semantic_edit"} {
		if names[sem] {
			t.Errorf("semantic tool %q should not be registered when semantic.enabled=false", sem)
		}
	}
}

func TestSetupEnvSemanticAndReviewWiringAndPolicyAndInvalidation(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-test")
	dir := t.TempDir()
	f := filepath.Join(dir, "a.go")
	if err := os.WriteFile(f, []byte("package p\nvar X = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	features := config.DefaultResolvedFeatures()
	features.SemanticEnabled = true
	features.ReviewEnabled = true

	// Disallowing semantic_edit removes it structurally via ToolPolicy.
	policy := NewToolPolicy(nil, []string{"semantic_edit"})
	env, err := SetupEnvWithFeatures("gpt-4o-mini", "", "", "openai", "sk-test", false, true, "", nil, false, policy, dir, features)
	if err != nil {
		t.Fatalf("SetupEnvWithFeatures: %v", err)
	}
	defer env.CloseFeatures()

	names := toolNames(env)
	for _, want := range []string{"repo_map", "symbol_inspect", "blast_radius"} {
		if !names[want] {
			t.Errorf("expected semantic tool %q registered", want)
		}
	}
	if names["semantic_edit"] {
		t.Error("disallowed semantic_edit should have been removed by ToolPolicy")
	}
	if env.Evidence == nil || env.Mutation == nil {
		t.Fatal("expected EvidenceStore and MutationService initialized")
	}

	// Record passing evidence, then mutate a.go via EditTool -> evidence becomes stale (I3).
	env.Evidence.Record(verification.Evidence{
		CandidateSnapshotID: "cand-1",
		CriterionID:         "c1",
		Provenance:          verification.ProvenanceRuntimeObserved,
		Status:              verification.StatusPassed,
	})
	if !env.Evidence.HasEffectivePass("cand-1", "c1") {
		t.Fatal("expected effective pass before mutation")
	}

	reg := ToolRegistry(env.Tools)
	editTool, ok := reg.Get("edit")
	if !ok {
		t.Fatal("edit tool missing")
	}
	args, _ := json.Marshal(map[string]any{
		"path":       "a.go",
		"old_string": "var X = 1",
		"new_string": "var X = 2",
	})
	res, err := editTool.Execute(context.Background(), "1", args, nil)
	if err != nil || res.IsError {
		t.Fatalf("edit failed: res=%+v err=%v", res, err)
	}
	if env.Evidence.HasEffectivePass("cand-1", "c1") {
		t.Fatal("invariant I3 violated: editing a.go must invalidate prior evidence")
	}
}

func TestSetupEnvBashOnlyReviewInvalidatesEvidenceAndRecordsMutation(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-test")
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/b\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package b\nvar X = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")

	features := config.DefaultResolvedFeatures()
	features.ReviewEnabled = true
	policy := NewToolPolicy([]string{"bash"}, nil)
	policy.FromProfile = true

	env, err := SetupEnvWithFeatures("gpt-4o-mini", "", "", "openai", "sk-test", false, true, "", nil, false, policy, dir, features)
	if err != nil {
		t.Fatalf("SetupEnvWithFeatures: %v", err)
	}
	defer env.CloseFeatures()
	if env.Swarm != nil {
		defer env.Swarm.Close()
	}

	env.Evidence.Record(verification.Evidence{
		CandidateSnapshotID: "cand-bash",
		CriterionID:         "c1",
		Provenance:          verification.ProvenanceRuntimeObserved,
		Status:              verification.StatusPassed,
	})
	bashTool, ok := ToolRegistry(env.Tools).Get("bash")
	if !ok {
		t.Fatal("bash tool missing")
	}
	args, _ := json.Marshal(map[string]any{"command": "printf 'package b\\nvar X = 2\\n' > a.go"})
	res, err := bashTool.Execute(context.Background(), "1", args, nil)
	if err != nil || res.IsError {
		t.Fatalf("bash failed: res=%+v err=%v", res, err)
	}
	if env.Evidence.HasEffectivePass("cand-bash", "c1") {
		t.Fatal("mutating a.go via bash must invalidate prior evidence under bash-only")
	}
}
