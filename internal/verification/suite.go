package verification

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// SuiteVerifier runs a fixed argv chosen by project discovery. It never
// interprets a prompt or a manifest value as a command line.
type SuiteVerifier struct{}

func (SuiteVerifier) Kind() string { return "suite" }
func (v SuiteVerifier) Run(ctx context.Context, req VerifyRequest) ([]Evidence, error) {
	args := req.Criterion.Args
	if len(args) == 0 {
		return nil, fmt.Errorf("missing suite command")
	}
	return runSimpleCommand(ctx, v.Kind(), req, args[0], args[1:], 0, "")
}

var (
	emptySuite        = regexp.MustCompile(`(?im)^(?:Ran 0 tests?\b|# tests 0\s*$|1\.\.0\s*$|.*\b0 tests collected\b|.*\bno tests (?:found|ran|to run|were executed)\b|.*:test NO-SOURCE\s*$|.*Tests run: 0,)`)
	missingDependency = regexp.MustCompile(`(?im)(?:ModuleNotFoundError:|no module named |cannot find (?:module|package) |ERR_MODULE_NOT_FOUND|command not found|: not found\s*$|could not resolve (?:all |dependencies)|no cached version|offline mode|no matching package named|no rule to make target|task .+ not found in (?:project|root project)|could not find or load main class|could not (?:download|resolve)|unable to access jarfile|unable to locate a java runtime|cannot access .*offline|missing script:)`)
	pythonCase        = regexp.MustCompile(`^(test\S* \(.+\)) \.\.\. (ok|FAIL|ERROR|skipped.*|expected failure|unexpected success)$`)
	pytestCase        = regexp.MustCompile(`^(\S+::.+?) +(PASSED|FAILED|ERROR|SKIPPED|XFAIL|XPASS)\b`)
	tapCase           = regexp.MustCompile(`^(not ok|ok) [0-9]+ - (.+)$`)
	// Default Jest and Vitest reporters often print only totals. Accept an
	// all-passed total, but never synthesize case names for a comparison.
	jsTotals = regexp.MustCompile(`(?m)^\s*Tests(?::)?\s+([1-9][0-9]*) passed(?:, ([0-9]+) total| \(([0-9]+)\))\s*$`)
	nodeCase = regexp.MustCompile(`^([✔✖﹣]) (.+?)(?: \([0-9.]+m?s\))?(?: # SKIP.*)?$`)
	rustCase = regexp.MustCompile(`^test (.+) \.\.\. (ok|FAILED|ignored)$`)
)

func classifySuite(ev *Evidence, c Criterion, output string) {
	ev.Executor = c.Verifier
	ev.ToolchainVersion = ""
	if ev.Status == StatusCancelled || ev.Status == StatusInfrastructureError {
		return
	}
	if ev.Status == StatusFailed && (ev.ExitCode == 127 || ev.ExitCode == 126 || missingDependency.MatchString(output)) {
		ev.Status = StatusInfrastructureError
		ev.Summary = "tool or dependency unavailable: " + ev.Scope
		return
	}
	if c.Verifier == "python_compile" || c.Verifier == "node_lint" || c.Verifier == "node_typecheck" || c.Verifier == "node_build" {
		return
	}
	l := &TestLedger{}
	ev.Ledger = l
	prefix := c.ID + "/"
	record := func(name, status string) {
		key := prefix + name
		l.ExecutedTests = append(l.ExecutedTests, key)
		switch status {
		case "ok", "PASSED":
			l.PassedTests = append(l.PassedTests, key)
		case "ERROR":
			l.ErroredTests = append(l.ErroredTests, key)
			fallthrough
		case "FAIL", "FAILED", "not ok", "unexpected success":
			l.FailedTests = append(l.FailedTests, key)
		default:
			l.SkippedTests = append(l.SkippedTests, key)
		}
	}
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if _, value, ok := strings.Cut(line, "PIGO_OBSERVE "); ok {
			if l.Observations == nil {
				l.Observations = map[string][]string{}
			}
			l.Observations[c.ID] = append(l.Observations[c.ID], strings.TrimSpace(value))
		}
		if m := pythonCase.FindStringSubmatch(line); m != nil {
			record(m[1], m[2])
			continue
		}
		if m := pytestCase.FindStringSubmatch(line); m != nil {
			record(m[1], m[2])
			continue
		}
		if m := tapCase.FindStringSubmatch(line); m != nil {
			if strings.Contains(strings.ToUpper(m[2]), "# SKIP") || strings.Contains(strings.ToUpper(m[2]), "# TODO") {
				m[1] = "skip"
			}
			record(m[2], m[1])
			continue
		}
		if m := nodeCase.FindStringSubmatch(line); m != nil {
			record(m[2], map[string]string{"✔": "ok", "✖": "FAIL"}[m[1]])
			continue
		}
		if m := rustCase.FindStringSubmatch(line); m != nil {
			record(m[1], m[2])
		}
	}
	if c.Verifier == "maven_test" || c.Verifier == "gradle_test" {
		readJUnit(ev, record)
	}
	noTests := ev.Status == StatusPassed && (emptySuite.MatchString(output) || c.Verifier == "cargo_test" && strings.Contains(output, "running 0 tests"))
	noTests = noTests || ev.ExitCode == 5 && (c.Verifier == "pytest" || c.Verifier == "unittest") || strings.Contains(output, "No tests found")
	if len(l.ExecutedTests) == 0 && noTests {
		ev.Status = StatusInconclusive
		ev.Summary = "zero tests executed"
		return
	}
	if c.Verifier == "node_test" && ev.Status == StatusPassed && len(l.ExecutedTests) == 0 {
		if totals := jsTotals.FindAllStringSubmatch(output, -1); len(totals) == 1 && (totals[0][1] == totals[0][2] || totals[0][1] == totals[0][3]) {
			ev.Ledger = nil
			ev.Summary = totals[0][1] + " passed (summary only, no named test cases)"
			return
		}
	}
	if len(l.ExecutedTests) > 0 {
		if len(l.SkippedTests) == len(l.ExecutedTests) && ev.Status == StatusPassed {
			ev.Status = StatusSkipped
		}
		if len(l.FailedTests) > 0 {
			ev.Status = StatusFailed
		}
		ev.Summary = fmt.Sprintf("%d passed, %d failed, %d skipped (exit %d)", len(l.PassedTests), len(l.FailedTests), len(l.SkippedTests), ev.ExitCode)
	} else if ev.Status == StatusPassed {
		ev.Status = StatusInconclusive
		ev.Summary = "exit 0 without recognizable test cases (use TAP or a supported runner)"
	}
}

// Only consume reports produced by this command, never stale checked-in XML.
func readJUnit(ev *Evidence, record func(string, string)) {
	for _, pattern := range []string{"target/surefire-reports/TEST-*.xml", "target/failsafe-reports/TEST-*.xml", "build/test-results/*/TEST-*.xml"} {
		reports, _ := filepath.Glob(filepath.Join(ev.WorkingDir, pattern))
		for _, report := range reports {
			st, err := os.Lstat(report)
			if err != nil || !st.Mode().IsRegular() || st.ModTime().Before(ev.StartedAt) || st.Size() > 16<<20 {
				continue
			}
			data, err := os.ReadFile(report)
			if err != nil {
				continue
			}
			_ = parseJUnit(data, record)
		}
	}
}
