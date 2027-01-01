// Package verification implements version-bound, tamper-resistant evidence
// collection and independent verifiers (docs/design-semantic-sandbox-review.md
// §2, invariants I2, I3, I4).
package verification

import (
	"context"
	"time"
)

// Provenance identifies where an evidence item originated.
type Provenance string

const (
	ProvenanceRuntimeObserved    Provenance = "runtime_observed"
	ProvenanceExternallyImported Provenance = "externally_imported"
	ProvenanceModelClaimed       Provenance = "model_claimed"
)

// Status is the validation outcome of an evidence item. Only StatusPassed paired
// with ProvenanceRuntimeObserved and a matching CandidateSnapshotID counts as a
// valid pass (invariants I2, I3, I4).
type Status string

const (
	StatusPassed              Status = "passed"
	StatusFailed              Status = "failed"
	StatusSkipped             Status = "skipped"
	StatusInconclusive        Status = "inconclusive"
	StatusStale               Status = "stale"
	StatusCancelled           Status = "cancelled"
	StatusInfrastructureError Status = "infrastructure_error"
)

// IsEffectivePass enforces invariants I2, I3, and I4 on a single Evidence item.
func (e Evidence) IsEffectivePass(expectedCandidateSnap string) bool {
	if e.Provenance != ProvenanceRuntimeObserved {
		return false
	}
	if e.Status != StatusPassed {
		return false
	}
	if expectedCandidateSnap != "" && e.CandidateSnapshotID != expectedCandidateSnap {
		return false
	}
	return true
}

// Evidence records one verifiable check bound to an exact baseline, candidate
// snapshot, patch digest, validation plan, and execution environment.
type Evidence struct {
	PeakRSSBytes        int64       `json:"peak_rss_bytes,omitempty"`
	ID                  string      `json:"id"`
	BaseSnapshotID      string      `json:"base_snapshot_id"`
	CandidateSnapshotID string      `json:"candidate_snapshot_id"`
	PatchDigest         string      `json:"patch_digest"`
	ValidationPlanID    string      `json:"validation_plan_id"`
	CriterionID         string      `json:"criterion_id"`
	Provenance          Provenance  `json:"provenance"`
	Status              Status      `json:"status"`
	Executor            string      `json:"executor"`
	Argv                []string    `json:"argv"`
	WorkingDir          string      `json:"working_dir"`
	EnvironmentDigest   string      `json:"environment_digest"`
	ToolchainVersion    string      `json:"toolchain_version"`
	ExitCode            int         `json:"exit_code"`
	StartedAt           time.Time   `json:"started_at"`
	FinishedAt          time.Time   `json:"finished_at"`
	ArtifactDigest      string      `json:"artifact_digest"`
	ArtifactPath        string      `json:"artifact_path,omitempty"`
	Scope               string      `json:"scope"`
	Summary             string      `json:"summary,omitempty"`
	Ledger              *TestLedger `json:"ledger,omitempty"`
}

// TestLedger records expected versus actually executed tests so zero-match runs
// or dropped tests can never masquerade as a pass.
type TestLedger struct {
	// A build or race detector failure cannot be explained by matching test names.
	BuildFailed  bool `json:"build_failed,omitempty"`
	RaceDetected bool `json:"race_detected,omitempty"`
	// Observations are explicit PIGO_OBSERVE lines, never arbitrary log output.
	Observations  map[string][]string `json:"observations,omitempty"`
	ExpectedTests []string            `json:"expected_tests,omitempty"`
	ExecutedTests []string            `json:"executed_tests,omitempty"`
	PassedTests   []string            `json:"passed_tests,omitempty"`
	// ErroredTests are failed cases with a runner/setup error, not a
	// reproducible assertion failure.
	ErroredTests    []string `json:"errored_tests,omitempty"`
	FailedTests     []string `json:"failed_tests,omitempty"`
	SkippedTests    []string `json:"skipped_tests,omitempty"`
	MissingTests    []string `json:"missing_tests,omitempty"`
	UnexpectedTests []string `json:"unexpected_tests,omitempty"`
}

// Criterion describes a single acceptance requirement in a ValidationPlan.
type Criterion struct {
	Report         string   `json:"report,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	Dir            string   `json:"dir,omitempty"` // trusted project directory relative to the snapshot root
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Verifier       string   `json:"verifier"` // "go_test" | "build" | "race" | "cli_contract" | "custom_command"
	Args           []string `json:"args,omitempty"`
	RunPattern     string   `json:"run_pattern,omitempty"`
	Expected       []string `json:"expected_tests,omitempty"`
	ExpectExit     int      `json:"expect_exit,omitempty"`
	MustContain    string   `json:"must_contain,omitempty"`
	Required       bool     `json:"required"`
}

// ValidationPlan is the frozen set of acceptance criteria defined independently
// of the implementing Worker.
type ValidationPlan struct {
	ID          string      `json:"id"`
	Title       string      `json:"title"`
	CreatedAt   time.Time   `json:"created_at"`
	Criteria    []Criterion `json:"criteria"`
	Constraints []string    `json:"constraints,omitempty"`
	DoNotTouch  []string    `json:"do_not_touch,omitempty"`
}

// VerifyRequest carries the exact candidate identity and execution parameters
// handed to a Verifier.
type VerifyRequest struct {
	BaseSnapshotID      string
	CandidateSnapshotID string
	PatchDigest         string
	ValidationPlanID    string
	WorkingDir          string
	Criterion           Criterion
	Env                 []string // complete child environment, nil inherits the parent
	ArtifactDir         string
}

// Verifier executes one kind of check and emits runtime-observed Evidence.
type Verifier interface {
	Kind() string
	Run(ctx context.Context, req VerifyRequest) ([]Evidence, error)
}
