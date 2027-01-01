package verification

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/agenttool"
)

// goTestEvent mirrors the JSON object emitted by `go test -json`.
type goTestEvent struct {
	Time    time.Time `json:"Time"`
	Action  string    `json:"Action"`
	Package string    `json:"Package"`
	Test    string    `json:"Test"`
	Elapsed float64   `json:"Elapsed"`
	Output  string    `json:"Output"`
}

// GoTestVerifier runs `go test -json -count=1` and parses structured test
// events so cache hits, zero-match patterns, skips, build failures, and
// timeouts are accurately classified (never conflating exit code 0 with pass).
type GoTestVerifier struct {
	Race bool
}

// Kind implements Verifier.
func (v GoTestVerifier) Kind() string {
	if v.Race {
		return "race"
	}
	return "go_test"
}

// Run implements Verifier.
func (v GoTestVerifier) Run(ctx context.Context, req VerifyRequest) ([]Evidence, error) {
	args := []string{"test", "-json", "-count=1"}
	if v.Race {
		args = append(args, "-race")
	}
	if req.Criterion.RunPattern != "" {
		args = append(args, "-run", req.Criterion.RunPattern)
	}
	if len(req.Criterion.Args) > 0 {
		args = append(args, req.Criterion.Args...)
	} else {
		args = append(args, "./...")
	}

	started := time.Now().UTC()
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = req.WorkingDir
	agenttool.ConfigureProcessGroup(cmd)
	cmd.Env = req.Env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	finished := time.Now().UTC()

	exitCode := 0
	if runErr != nil {
		exitCode = -1
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exitCode = ee.ExitCode()
		}
	}

	raw := append([]byte(nil), stdout.Bytes()...)
	if stderr.Len() > 0 {
		raw = append(raw, '\n')
		raw = append(raw, stderr.Bytes()...)
	}
	artDig, artPath := WriteArtifact(req.ArtifactDir, v.Kind()+"-"+req.Criterion.ID, raw)

	ledger, status, summary := parseGoTestJSON(stdout.Bytes(), stderr.String(), req.Criterion.Expected, runErr, ctx.Err())

	ev := Evidence{
		PeakRSSBytes:        peakRSS(cmd.ProcessState),
		BaseSnapshotID:      req.BaseSnapshotID,
		CandidateSnapshotID: req.CandidateSnapshotID,
		PatchDigest:         req.PatchDigest,
		ValidationPlanID:    req.ValidationPlanID,
		CriterionID:         req.Criterion.ID,
		Provenance:          ProvenanceRuntimeObserved,
		Status:              status,
		Executor:            v.Kind(),
		Argv:                append([]string{"go"}, args...),
		WorkingDir:          req.WorkingDir,
		EnvironmentDigest:   EnvironmentDigest(cmd.Env),
		ToolchainVersion:    runtime.Version(),
		ExitCode:            exitCode,
		StartedAt:           started,
		FinishedAt:          finished,
		ArtifactDigest:      artDig,
		ArtifactPath:        artPath,
		Scope:               strings.Join(args[1:], " "),
		Summary:             summary,
		Ledger:              ledger,
	}
	return []Evidence{ev}, nil
}

func parseGoTestJSON(stdout []byte, stderr string, expected []string, runErr, ctxErr error) (*TestLedger, Status, string) {
	ledger := &TestLedger{ExpectedTests: append([]string(nil), expected...)}
	passed := map[string]bool{}
	failed := map[string]bool{}
	skipped := map[string]bool{}
	executed := map[string]bool{}
	buildFailed := false
	noTests := false
	noTestsToRun := false
	parsedEvents := 0

	scanner := bufio.NewScanner(bytes.NewReader(stdout))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev goTestEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		parsedEvents++
		if strings.Contains(ev.Output, "WARNING: DATA RACE") || strings.Contains(ev.Output, "race detected during execution of test") {
			ledger.RaceDetected = true
		}
		if ev.Test == "" {
			if ev.Action == "fail" || strings.Contains(ev.Output, "[build failed]") {
				if strings.Contains(ev.Output, "[build failed]") {
					buildFailed = true
				}
			}
			if strings.Contains(ev.Output, "[no test files]") {
				noTests = true
			}
			if strings.Contains(ev.Output, "no tests to run") {
				noTestsToRun = true
			}
			continue
		}
		key := ev.Package + "." + ev.Test
		switch ev.Action {
		case "output":
			// Tests can opt into stable observations without comparing timing, paths
			// or unrelated diagnostic logs. Preserve order for repeated side effects.
			if _, value, ok := strings.Cut(ev.Output, "PIGO_OBSERVE "); ok {
				if ledger.Observations == nil {
					ledger.Observations = make(map[string][]string)
				}
				ledger.Observations[key] = append(ledger.Observations[key], strings.TrimSpace(value))
			}
		case "run":
			executed[key] = true
		case "pass":
			executed[key] = true
			passed[key] = true
		case "fail":
			executed[key] = true
			failed[key] = true
		case "skip":
			executed[key] = true
			skipped[key] = true
		}
	}

	if strings.Contains(stderr, "[build failed]") || strings.Contains(stderr, "cannot find") {
		buildFailed = true
	}

	ledger.BuildFailed = buildFailed
	ledger.RaceDetected = ledger.RaceDetected || strings.Contains(stderr, "WARNING: DATA RACE")
	ledger.ExecutedTests = sortedKeys(executed)
	ledger.PassedTests = sortedKeys(passed)
	ledger.FailedTests = sortedKeys(failed)
	ledger.SkippedTests = sortedKeys(skipped)

	for _, want := range expected {
		found := false
		for execName := range executed {
			if execName == want || strings.HasSuffix(execName, "."+want) {
				found = true
				break
			}
		}
		if !found {
			ledger.MissingTests = append(ledger.MissingTests, want)
		}
	}
	sort.Strings(ledger.MissingTests)

	switch {
	case ctxErr != nil:
		return ledger, StatusCancelled, fmt.Sprintf("cancelled/timeout: %v", ctxErr)
	case scanner.Err() != nil:
		return ledger, StatusInfrastructureError, "incomplete test event stream: " + scanner.Err().Error()
	case buildFailed:
		return ledger, StatusFailed, "package build failed"
	case len(failed) > 0:
		return ledger, StatusFailed, fmt.Sprintf("%d passed, %d failed, %d skipped", len(passed), len(failed), len(skipped))
	case runErr != nil && parsedEvents == 0:
		return ledger, StatusInfrastructureError, fmt.Sprintf("go test failed before emitting events: %v", runErr)
	case runErr != nil:
		return ledger, StatusFailed, fmt.Sprintf("go test exited non-zero: %v", runErr)
	case len(ledger.MissingTests) > 0:
		return ledger, StatusInconclusive, fmt.Sprintf("missing %d expected test(s): %s", len(ledger.MissingTests), strings.Join(ledger.MissingTests, ", "))
	case len(executed) == 0 && (noTests || noTestsToRun || len(passed) == 0):
		return ledger, StatusInconclusive, "zero tests executed (no test files or zero matches)"
	case len(passed) == 0 && len(skipped) > 0:
		return ledger, StatusSkipped, fmt.Sprintf("all %d executed test(s) were skipped", len(skipped))
	default:
		return ledger, StatusPassed, fmt.Sprintf("%d passed, %d skipped (uncached -count=1)", len(passed), len(skipped))
	}
}

func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
