package run

import (
	"context"
	"encoding/json"
	"os"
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
