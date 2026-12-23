package review

import (
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

func TestAnalyzeRisksDetectsWeakenedTestsDirectivesAPIAndConcurrency(t *testing.T) {
	ps := &workspace.PatchSet{
		BaselineID:  "base-1",
		CandidateID: "cand-1",
		Changes: []workspace.FileChange{
			{
				Kind:        workspace.ChangeModify,
				Path:        "foo_test.go",
				BeforeBytes: []byte("package p\nimport \"testing\"\nfunc TestA(t *testing.T) { t.Fatal(\"x\") }\nfunc TestB(t *testing.T) {}\n"),
				AfterBytes:  []byte("package p\nimport \"testing\"\nfunc TestA(t *testing.T) { t.Skip(\"later\") }\n"),
			},
			{
				Kind:        workspace.ChangeModify,
				Path:        "plat_unix.go",
				BeforeBytes: []byte("//go:build unix\npackage p\n"),
				AfterBytes:  []byte("//go:build linux\npackage p\n"),
			},
			{
				Kind:        workspace.ChangeModify,
				Path:        "api.go",
				BeforeBytes: []byte("package p\nfunc Public(a int) error { return nil }\n"),
				AfterBytes:  []byte("package p\nimport \"sync\"\nfunc Public(a string) error { var mu sync.Mutex; mu.Lock(); mu.Unlock(); return nil }\n"),
			},
		},
	}

	flags := AnalyzeRisks(ps, false)
	gotKinds := map[string]bool{}
	for _, f := range flags {
		gotKinds[f.Kind] = true
	}
	for _, want := range []string{"test_weakened", "build_or_embed_directive", "exported_api_changed", "concurrency_change"} {
		if !gotKinds[want] {
			t.Errorf("missing expected risk flag %q; got %+v", want, flags)
		}
	}
}

func TestBuildBundleBlocksStaleAndModelClaimedEvidence(t *testing.T) {
	plan := &verification.ValidationPlan{
		ID: "plan-1",
		Criteria: []verification.Criterion{
			{ID: "c1", Title: "Regression test passes", Required: true},
			{ID: "c2", Title: "Windows verified", Required: false},
		},
	}
	store := verification.NewEvidenceStore()
	store.Record(verification.Evidence{
		ID:                  "ev-1",
		CandidateSnapshotID: "cand-OLD",
		CriterionID:         "c1",
		Provenance:          verification.ProvenanceRuntimeObserved,
		Status:              verification.StatusPassed,
		Summary:             "passed on old code",
	})

	b := BuildBundle(BuildInput{
		ID:                  "rev-1",
		TaskTitle:           "Fix cancellation",
		BaseSnapshotID:      "base-1",
		CandidateSnapshotID: "cand-NEW",
		Plan:                plan,
		Evidence:            store,
	})
	if b.EvidenceConsistent {
		t.Fatal("mismatched CandidateSnapshotID must set EvidenceConsistent=false")
	}
	if b.ReadyToApply {
		t.Fatal("stale evidence must prevent ReadyToApply=true")
	}
	if b.Criteria[0].Status != verification.StatusStale {
		t.Fatalf("expected criterion c1 to be STALE, got %s", b.Criteria[0].Status)
	}
	if b.Criteria[1].Status != verification.StatusSkipped {
		t.Fatalf("expected criterion c2 to be NOT RUN/SKIPPED, got %s", b.Criteria[1].Status)
	}

	rendered := RenderText(b)
	for _, want := range []string{"STALE", "NOT RUN / SKIPPED", "存在过期或版本不一致的证据"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("RenderText missing %q:\n%s", want, rendered)
		}
	}

	// Model-claimed pass must also never satisfy ReadyToApply.
	store2 := verification.NewEvidenceStore()
	store2.Record(verification.Evidence{
		CandidateSnapshotID: "cand-NEW",
		CriterionID:         "c1",
		Provenance:          verification.ProvenanceModelClaimed,
		Status:              verification.StatusPassed,
	})
	b2 := BuildBundle(BuildInput{
		CandidateSnapshotID: "cand-NEW",
		Plan:                plan,
		Evidence:            store2,
	})
	if b2.ReadyToApply {
		t.Fatal("model_claimed evidence must never make ReadyToApply=true")
	}
}
