package verification

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/agenttool"
)

// BuildVerifier runs `go build` on target packages (default "./...").
type BuildVerifier struct{}

func (BuildVerifier) Kind() string { return "build" }

func (v BuildVerifier) Run(ctx context.Context, req VerifyRequest) ([]Evidence, error) {
	args := []string{"build"}
	if len(req.Criterion.Args) > 0 {
		args = append(args, req.Criterion.Args...)
	} else {
		args = append(args, "./...")
	}
	return runSimpleCommand(ctx, v.Kind(), req, "go", args, 0, "")
}

// CLIContractVerifier executes a command and checks both exit code and optional
// required output substring.
type CLIContractVerifier struct{}

func (CLIContractVerifier) Kind() string { return "cli_contract" }

func (v CLIContractVerifier) Run(ctx context.Context, req VerifyRequest) ([]Evidence, error) {
	if len(req.Criterion.Args) == 0 {
		return []Evidence{{
			BaseSnapshotID:      req.BaseSnapshotID,
			CandidateSnapshotID: req.CandidateSnapshotID,
			PatchDigest:         req.PatchDigest,
			ValidationPlanID:    req.ValidationPlanID,
			CriterionID:         req.Criterion.ID,
			Provenance:          ProvenanceRuntimeObserved,
			Status:              StatusInfrastructureError,
			Executor:            v.Kind(),
			Summary:             "cli_contract criterion requires non-empty args",
		}}, nil
	}
	return runSimpleCommand(ctx, v.Kind(), req, req.Criterion.Args[0], req.Criterion.Args[1:], req.Criterion.ExpectExit, req.Criterion.MustContain)
}

// CustomCommandVerifier runs an arbitrary verifier command via `sh -c`.
type CustomCommandVerifier struct{}

func (CustomCommandVerifier) Kind() string { return "custom_command" }

func (v CustomCommandVerifier) Run(ctx context.Context, req VerifyRequest) ([]Evidence, error) {
	if len(req.Criterion.Args) == 0 {
		return []Evidence{{
			BaseSnapshotID:      req.BaseSnapshotID,
			CandidateSnapshotID: req.CandidateSnapshotID,
			PatchDigest:         req.PatchDigest,
			ValidationPlanID:    req.ValidationPlanID,
			CriterionID:         req.Criterion.ID,
			Provenance:          ProvenanceRuntimeObserved,
			Status:              StatusInfrastructureError,
			Executor:            v.Kind(),
			Summary:             "custom_command criterion requires command string in args[0]",
		}}, nil
	}
	return runSimpleCommand(ctx, v.Kind(), req, "sh", []string{"-c", strings.Join(req.Criterion.Args, " ")}, req.Criterion.ExpectExit, req.Criterion.MustContain)
}

func runSimpleCommand(ctx context.Context, kind string, req VerifyRequest, bin string, args []string, expectExit int, mustContain string) ([]Evidence, error) {
	started := time.Now().UTC()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = req.WorkingDir
	agenttool.ConfigureProcessGroup(cmd)
	cmd.Env = req.Env
	var out bytes.Buffer
	cmd.Stdout = &out
	var diagnostics bytes.Buffer
	cmd.Stderr = &out
	if req.Criterion.Report != "" {
		cmd.Stderr = &diagnostics
	}
	err := cmd.Run()
	finished := time.Now().UTC()

	exitCode := 0
	if err != nil {
		exitCode = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exitCode = ee.ExitCode()
		}
	}
	raw := out.Bytes()
	if diagnostics.Len() > 0 {
		raw = append(raw, diagnostics.Bytes()...)
	}
	artDig, artPath := WriteArtifact(req.ArtifactDir, kind+"-"+req.Criterion.ID, raw)

	status := StatusPassed
	summary := fmt.Sprintf("exited %d", exitCode)
	switch {
	case ctx.Err() != nil:
		status = StatusCancelled
		summary = fmt.Sprintf("cancelled/timeout: %v", ctx.Err())
	case exitCode == -1 && err != nil:
		status = StatusInfrastructureError
		summary = fmt.Sprintf("could not execute %q: %v", bin, err)
	case exitCode != expectExit:
		status = StatusFailed
		summary = fmt.Sprintf("exited %d (want %d)", exitCode, expectExit)
	case mustContain != "" && !strings.Contains(out.String(), mustContain):
		status = StatusFailed
		summary = fmt.Sprintf("output missing required text %q", mustContain)
	}

	ev := Evidence{
		PeakRSSBytes:        peakRSS(cmd.ProcessState),
		BaseSnapshotID:      req.BaseSnapshotID,
		CandidateSnapshotID: req.CandidateSnapshotID,
		PatchDigest:         req.PatchDigest,
		ValidationPlanID:    req.ValidationPlanID,
		CriterionID:         req.Criterion.ID,
		Provenance:          ProvenanceRuntimeObserved,
		Status:              status,
		Executor:            kind,
		Argv:                append([]string{bin}, args...),
		WorkingDir:          req.WorkingDir,
		EnvironmentDigest:   EnvironmentDigest(cmd.Env),
		ToolchainVersion:    runtime.Version(),
		ExitCode:            exitCode,
		StartedAt:           started,
		FinishedAt:          finished,
		ArtifactDigest:      artDig,
		ArtifactPath:        artPath,
		Scope:               strings.Join(append([]string{bin}, args...), " "),
		Summary:             summary,
	}
	if kind == "suite" && req.Criterion.Report != "" {
		classifyReport(&ev, req.Criterion, out.Bytes())
	} else if kind == "suite" {
		classifySuite(&ev, req.Criterion, out.String())
	}
	return []Evidence{ev}, nil
}

// BeforeAfterResult captures paired regression evidence run against both the
// original baseline and the candidate workspace.
type BeforeAfterResult struct {
	Before         Evidence `json:"before"`
	After          Evidence `json:"after"`
	Reproduced     bool     `json:"reproduced"`
	Fixed          bool     `json:"fixed"`
	Inconclusive   bool     `json:"inconclusive"`
	Interpretation string   `json:"interpretation"`
}

// RunBeforeAfter executes the same Verifier against baselineDir and
// candidateDir. If the baseline did not fail, the regression claim is marked
// Inconclusive rather than passed.
func RunBeforeAfter(ctx context.Context, v Verifier, baseReq, candReq VerifyRequest) (BeforeAfterResult, error) {
	beforeEvs, err := v.Run(ctx, baseReq)
	if err != nil {
		return BeforeAfterResult{}, err
	}
	afterEvs, err := v.Run(ctx, candReq)
	if err != nil {
		return BeforeAfterResult{}, err
	}
	res := BeforeAfterResult{
		Before: beforeEvs[0],
		After:  afterEvs[0],
	}
	res.Reproduced = res.Before.Status == StatusFailed
	res.Fixed = res.Reproduced && res.After.Status == StatusPassed
	if !res.Reproduced {
		res.Inconclusive = true
		res.Interpretation = "baseline did not reproduce failure; regression claim is inconclusive"
	} else if res.Fixed {
		res.Interpretation = "failure reproduced on baseline and passed on candidate"
	} else {
		res.Interpretation = "failure reproduced on baseline but candidate did not pass"
	}
	return res, nil
}
