package review

import (
	"bytes"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// Only transplant conventional test source. In particular, a manifest, a
// fixture under tests/, or the runner itself must never replace old code.
func testSource(rel string) bool {
	name := strings.ToLower(filepath.Base(rel))
	switch filepath.Ext(name) {
	case ".go":
		return strings.HasSuffix(name, "_test.go")
	case ".py":
		return strings.HasPrefix(name, "test_") || strings.HasSuffix(name, "_test.py")
	case ".java", ".kt":
		return strings.HasSuffix(strings.TrimSuffix(name, filepath.Ext(name)), "test")
	case ".js", ".jsx", ".cjs", ".mjs", ".ts", ".tsx", ".mts", ".cts":
		return strings.Contains(name, ".test.") || strings.Contains(name, ".spec.")
	case ".rs":
		return strings.Contains("/"+rel, "/tests/")
	}
	return false
}

func runnerChanged(rel string, checks []verification.Criterion) bool {
	if isTestPath(rel) {
		return true
	}
	for _, c := range checks {
		if c.Report == "" {
			continue
		}
		for _, arg := range c.Args {
			if filepath.IsLocal(arg) && filepath.ToSlash(filepath.Join(c.Dir, arg)) == rel {
				return true
			}
		}
	}
	return false
}

// Use the exact bytes already captured by DiffAgainstBaseline. Never write to
// the checkout or mutate the frozen baseline shared with later goal retries.
func prepareReplay(base *workspace.Baseline, scope string, ps *workspace.PatchSet, checks []verification.Criterion) (*workspace.Baseline, []string, []string, error) {
	var overlay []workspace.FileChange
	var replayed, gaps []string
	for _, ch := range ps.Changes {
		rel, err := filepath.Rel(scope, filepath.FromSlash(ch.Path))
		if err != nil {
			return nil, nil, nil, err
		}
		rel = filepath.ToSlash(rel)
		added := ch.Kind == workspace.ChangeAdd
		appended := ch.Kind == workspace.ChangeModify && bytes.HasPrefix(ch.AfterBytes, ch.BeforeBytes)
		if filepath.IsLocal(rel) && testSource(rel) && (added || appended) && ch.AfterKind == workspace.KindFile && !ch.Binary {
			overlay = append(overlay, ch)
			replayed = append(replayed, rel)
			continue
		}
		if runnerChanged(rel, checks) || ch.OldPath != "" && isTestPath(ch.OldPath) {
			gaps = append(gaps, "test definition changed: "+rel)
		}
	}
	b, err := base.WithFiles(overlay)
	return b, replayed, gaps, err
}

type caseKey struct{ check, name string }

// Use the criterion as part of case identity: two modules can have the
// same package path or test name. Never use an aggregate exit as a failure.
func namedCases(items []verification.Evidence, planID, snapshot string) map[caseKey]string {
	cases := map[caseKey]string{}
	for _, ev := range items {
		if ev.Ledger == nil || ev.Executor == "race" || ev.Provenance != verification.ProvenanceRuntimeObserved || ev.ValidationPlanID != planID || ev.CandidateSnapshotID != snapshot {
			continue
		}
		if ev.Status != verification.StatusPassed && ev.Status != verification.StatusFailed && ev.Status != verification.StatusSkipped && ev.Status != verification.StatusInconclusive {
			continue
		}
		add := func(names []string, status string) {
			for _, name := range names {
				key := caseKey{ev.CriterionID, name}
				if _, ok := cases[key]; ok {
					cases[key] = "ambiguous"
				} else {
					cases[key] = status
				}
			}
		}
		if ev.Status == verification.StatusPassed || ev.Status == verification.StatusFailed {
			add(ev.Ledger.PassedTests, "pass")
		}
		if ev.Status == verification.StatusFailed {
			add(ev.Ledger.FailedTests, "fail")
			for _, name := range ev.Ledger.ErroredTests {
				cases[caseKey{ev.CriterionID, name}] = "error"
			}
		}
		add(ev.Ledger.SkippedTests, "skip")
	}
	return cases
}

func (k caseKey) label() string {
	if strings.HasPrefix(k.name, k.check+"/") || k.name == k.check {
		return k.name
	}
	return k.check + "/" + k.name
}

func matchesCase(key caseKey, test string) bool {
	name := strings.TrimPrefix(key.name, key.check+"/")
	if test == key.name || test == name || test == key.check+"/"+name {
		return true
	}
	// unittest prints method (module.Class.method), pytest uses file::method.
	if method, _, ok := strings.Cut(name, " ("); ok && method == test {
		return true
	}
	return strings.HasSuffix(name, "."+test) || strings.HasSuffix(name, "::"+test)
}

func evaluateItem(r Requirement, old, now map[caseKey]string, comparable bool) RequirementResult {
	result := RequirementResult{Requirement: r, Status: "unknown"}
	if r.Test == "" && !r.Regression {
		result.Reason = "no executable check for: " + r.Text
		return result
	}
	var matches []caseKey
	for k, status := range now {
		if r.Check != "" && k.check != r.Check {
			continue
		}
		if r.Test == "" {
			if old[k] != "fail" || status != "pass" {
				continue
			}
		} else if !matchesCase(k, r.Test) {
			continue
		}
		matches = append(matches, k)
	}
	if len(matches) == 0 {
		if r.Test == "" {
			result.Reason = "no failing-before/passing-after case found"
		} else {
			result.Reason = "missing 1 expected test(s): " + r.Test
		}
		return result
	}
	if len(matches) > 1 && r.Test != "" {
		result.Reason = "ambiguous test name: " + r.Test
		return result
	}
	slices.SortFunc(matches, func(a, b caseKey) int { return strings.Compare(a.check+"/"+a.name, b.check+"/"+b.name) })
	k := matches[0]
	result.Case = k.name
	result.Criterion = k.check
	result.After = now[k]
	if r.Regression && comparable {
		result.Before = old[k]
	}
	switch {
	case result.After == "fail":
		result.Status = "violated"
		result.Reason = "candidate failed"
	case result.After != "pass":
		result.Reason = "skipped, errored or ambiguous case"
	case !r.Regression:
		result.Status = "satisfied"
		result.Reason = "passed"
	case !comparable:
		result.Reason = "no comparable baseline"
	case result.Before == "fail":
		result.Status = "satisfied"
		result.Reason = "reproduced and fixed"
	case result.Before == "error":
		result.Reason = "baseline test errored, no assertion failure"
	case result.Before == "pass":
		result.Reason = "already passed on baseline, bug not reproduced"
	default:
		result.Reason = "baseline case missing, skipped or unavailable"
	}
	return result
}

func (report *GateOutcome) assess(c contract, planID, baselineID string, comparable bool) (lines, gaps []string) {
	if len(c.items) == 0 {
		return nil, nil
	}
	old := namedCases(report.BaselineChecks, planID, baselineID)
	now := namedCases(report.Checks, planID, report.Candidate)
	coverage := &Coverage{Total: len(c.items)}
	report.Coverage = coverage
	for _, r := range c.items {
		item := evaluateItem(r, old, now, comparable)
		if r.Source == "example" {
			item = report.exampleResult(r)
		} else if r.Source == "inferred" && r.Regression && comparable && item.Status == "unknown" {
			for _, candidate := range c.items {
				pair, ok := report.Examples[candidate.Text]
				if ok && pair.Before == "fail" && pair.After == "pass" && pair.Verdict == "satisfied" {
					item.Case, item.Before, item.After = candidate.Text, pair.Before, pair.After
					item.Status, item.Reason = "satisfied", "reproduced and fixed"
					break
				}
			}
		}
		report.Requirements = append(report.Requirements, item)
		switch item.Status {
		case "satisfied":
			coverage.Satisfied++
		case "violated":
			coverage.Violated++
		default:
			coverage.Unknown++
			gaps = append(gaps, item.Reason)
		}
		detail := item.Reason
		if item.Case != "" {
			detail = item.Case + " · " + detail
		}
		lines = append(lines, fmt.Sprintf("  [%s] %s (%s) — %s", item.Status, item.Text, item.Source, detail))
	}
	coverage.Covered = coverage.Satisfied + coverage.Violated
	header := fmt.Sprintf("Contract %s · coverage %d/%d · satisfied %d · violated %d · unknown %d", c.id, coverage.Covered, coverage.Total, coverage.Satisfied, coverage.Violated, coverage.Unknown)
	return append([]string{header}, lines...), gaps
}
