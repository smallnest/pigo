package verification

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTempGoMod(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/tmp\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestGoTestVerifierClassifiesAllOutcomes(t *testing.T) {
	v := GoTestVerifier{}

	// 1. Passing test.
	passDir := writeTempGoMod(t, map[string]string{
		"a.go":      "package tmp\nfunc Add(a, b int) int { return a + b }\n",
		"a_test.go": "package tmp\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(1, 2) != 3 { t.Fatal(\"bad\") } }\n",
	})
	evs, err := v.Run(context.Background(), VerifyRequest{
		BaseSnapshotID:      "base-1",
		CandidateSnapshotID: "cand-1",
		PatchDigest:         "patch-1",
		ValidationPlanID:    "plan-1",
		WorkingDir:          passDir,
		ArtifactDir:         t.TempDir(),
		Criterion:           Criterion{ID: "c1", Title: "Add works", Verifier: "go_test", Expected: []string{"TestAdd"}},
	})
	if err != nil {
		t.Fatalf("Run pass: %v", err)
	}
	if !evs[0].IsEffectivePass("cand-1") {
		t.Fatalf("expected effective pass, got %+v", evs[0])
	}
	if evs[0].ArtifactPath == "" || evs[0].ArtifactDigest == "" {
		t.Fatalf("expected artifact digest/path, got %+v", evs[0])
	}

	// 2. Zero matching tests -> StatusInconclusive (never pass!).
	evs, err = v.Run(context.Background(), VerifyRequest{
		CandidateSnapshotID: "cand-1",
		WorkingDir:          passDir,
		Criterion:           Criterion{ID: "c2", Title: "Missing", Verifier: "go_test", RunPattern: "^TestDoesNotExist$"},
	})
	if err != nil {
		t.Fatalf("Run zero match: %v", err)
	}
	if evs[0].Status != StatusInconclusive || evs[0].IsEffectivePass("cand-1") {
		t.Fatalf("zero-match must be inconclusive, got %+v", evs[0])
	}

	// 3. Expected test missing -> StatusInconclusive.
	evs, err = v.Run(context.Background(), VerifyRequest{
		CandidateSnapshotID: "cand-1",
		WorkingDir:          passDir,
		Criterion:           Criterion{ID: "c3", Title: "Expected missing", Verifier: "go_test", Expected: []string{"TestAdd", "TestMissing"}},
	})
	if err != nil {
		t.Fatalf("Run missing expected: %v", err)
	}
	if evs[0].Status != StatusInconclusive || len(evs[0].Ledger.MissingTests) != 1 {
		t.Fatalf("expected missing TestMissing inconclusive, got %+v", evs[0])
	}

	// 4. Skipped test only -> StatusSkipped.
	skipDir := writeTempGoMod(t, map[string]string{
		"a_test.go": "package tmp\nimport \"testing\"\nfunc TestSkip(t *testing.T) { t.Skip(\"not here\") }\n",
	})
	evs, err = v.Run(context.Background(), VerifyRequest{
		CandidateSnapshotID: "cand-2",
		WorkingDir:          skipDir,
		Criterion:           Criterion{ID: "c4", Verifier: "go_test"},
	})
	if err != nil {
		t.Fatalf("Run skip: %v", err)
	}
	if evs[0].Status != StatusSkipped || evs[0].IsEffectivePass("cand-2") {
		t.Fatalf("all-skipped must be StatusSkipped, got %+v", evs[0])
	}

	// 5. Failing test -> StatusFailed.
	failDir := writeTempGoMod(t, map[string]string{
		"a_test.go": "package tmp\nimport \"testing\"\nfunc TestFail(t *testing.T) { t.Fatal(\"boom\") }\n",
	})
	evs, err = v.Run(context.Background(), VerifyRequest{
		CandidateSnapshotID: "cand-3",
		WorkingDir:          failDir,
		Criterion:           Criterion{ID: "c5", Verifier: "go_test"},
	})
	if err != nil {
		t.Fatalf("Run fail: %v", err)
	}
	if evs[0].Status != StatusFailed {
		t.Fatalf("expected StatusFailed, got %+v", evs[0])
	}

	// 6. Build failure -> StatusFailed.
	buildFailDir := writeTempGoMod(t, map[string]string{
		"a.go":      "package tmp\nfunc Broken() int { return \"nope\" }\n",
		"a_test.go": "package tmp\nimport \"testing\"\nfunc TestX(t *testing.T) { _ = Broken() }\n",
	})
	evs, err = v.Run(context.Background(), VerifyRequest{
		CandidateSnapshotID: "cand-4",
		WorkingDir:          buildFailDir,
		Criterion:           Criterion{ID: "c6", Verifier: "go_test"},
	})
	if err != nil {
		t.Fatalf("Run build fail: %v", err)
	}
	if evs[0].Status != StatusFailed {
		t.Fatalf("expected StatusFailed on build failure, got %+v", evs[0])
	}

	// 7. Cancelled context -> StatusCancelled.
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Nanosecond)
	defer cancel()
	time.Sleep(2 * time.Millisecond)
	evs, err = v.Run(ctx, VerifyRequest{
		CandidateSnapshotID: "cand-5",
		WorkingDir:          passDir,
		Criterion:           Criterion{ID: "c7", Verifier: "go_test"},
	})
	if err != nil {
		t.Fatalf("Run cancelled: %v", err)
	}
	if evs[0].Status != StatusCancelled || evs[0].IsEffectivePass("cand-5") {
		t.Fatalf("expected StatusCancelled, got %+v", evs[0])
	}
}

func TestEvidenceStoreInvalidationAndProvenanceInvariants(t *testing.T) {
	store := NewEvidenceStore()
	store.Record(Evidence{
		CandidateSnapshotID: "cand-A",
		CriterionID:         "c1",
		Provenance:          ProvenanceRuntimeObserved,
		Status:              StatusPassed,
	})
	store.Record(Evidence{
		CandidateSnapshotID: "cand-A",
		CriterionID:         "c2",
		Provenance:          ProvenanceModelClaimed,
		Status:              StatusPassed,
	})

	if !store.HasEffectivePass("cand-A", "c1") {
		t.Fatal("expected effective pass for runtime_observed c1 on cand-A")
	}
	// I2: wrong snapshot never counts.
	if store.HasEffectivePass("cand-B", "c1") {
		t.Fatal("evidence bound to cand-A must not pass cand-B")
	}
	// I4: model_claimed never counts.
	if store.HasEffectivePass("cand-A", "c2") {
		t.Fatal("model_claimed evidence must never count as effective pass")
	}
	// I3: mutation invalidation turns prior evidence stale.
	if n := store.InvalidateAll(); n != 2 {
		t.Fatalf("InvalidateAll marked %d, want 2", n)
	}
	if store.HasEffectivePass("cand-A", "c1") {
		t.Fatal("stale evidence must never count as effective pass")
	}
}

func TestRunBeforeAfterRegression(t *testing.T) {
	baseDir := writeTempGoMod(t, map[string]string{
		"a.go":      "package tmp\nfunc Add(a, b int) int { return a - b }\n",
		"a_test.go": "package tmp\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(2, 3) != 5 { t.Fatal(\"wrong\") } }\n",
	})
	candDir := writeTempGoMod(t, map[string]string{
		"a.go":      "package tmp\nfunc Add(a, b int) int { return a + b }\n",
		"a_test.go": "package tmp\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(2, 3) != 5 { t.Fatal(\"wrong\") } }\n",
	})
	crit := Criterion{ID: "reg", Verifier: "go_test", Expected: []string{"TestAdd"}}
	res, err := RunBeforeAfter(context.Background(), GoTestVerifier{},
		VerifyRequest{CandidateSnapshotID: "base-0", WorkingDir: baseDir, Criterion: crit},
		VerifyRequest{CandidateSnapshotID: "cand-1", WorkingDir: candDir, Criterion: crit},
	)
	if err != nil {
		t.Fatalf("RunBeforeAfter: %v", err)
	}
	if !res.Reproduced || !res.Fixed || res.Inconclusive {
		t.Fatalf("unexpected before/after result: %+v", res)
	}
}

func TestGoTestRecordsDetectorAndBuildErrors(t *testing.T) {
	data := []byte("{\"Action\":\"output\",\"Output\":\"WARNING: DATA RACE\"}\n{\"Action\":\"fail\",\"Test\":\"TestPrice\",\"Package\":\"shop\"}\n")
	ledger, status, _ := parseGoTestJSON(data, "[build failed]", nil, nil, nil)
	if !ledger.RaceDetected || !ledger.BuildFailed || status != StatusFailed {
		t.Fatalf("ledger=%+v status=%s", ledger, status)
	}
}
