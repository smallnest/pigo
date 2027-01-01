package review

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/verification"
)

func TestBehaviorCaptureAndReplay(t *testing.T) {
	needTools(t, "python3")
	cwd := initGateTestRepo(t, map[string]string{"value.py": "x=2\ndef value(n): return n\n", "test_value.py": pythonTest})
	writeProject(t, cwd, "value.py", "x=2\ndef value(n): return n or 1\n")
	report := VerifyWorkspace(t.Context(), VerifyOptions{Cwd: cwd, Deep: true, Reviewer: func(context.Context, string, int) (ReviewAnswer, error) { return ReviewAnswer{Text: proposeZero}, nil }})
	if report.Verdict != "violated" {
		t.Fatal(report.Report)
	}
	b, _ := json.Marshal(report)
	contract, err := CaptureBehavior(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(contract)
	if string(data) != `{"version":1,"cases":[{"path":"value.py","function":"value","args":[0],"expected":0}]}` {
		t.Fatal(string(data))
	}
	report.Independent.Cases[0].Evidence[0].Provenance = verification.ProvenanceModelClaimed
	b, _ = json.Marshal(report)
	if _, err := CaptureBehavior(bytes.NewReader(b)); err == nil {
		t.Error("model claim accepted")
	}
	contract, err = ReadBehaviorContract(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command("git", "-C", cwd, "commit", "-am", "change").CombinedOutput(); err != nil {
		t.Fatal(string(b), err)
	}
	writeProject(t, cwd, "value.py", "raise Exception()")
	opts := BehaviorOptions{Cwd: cwd, Base: "HEAD^", Target: "HEAD"}
	check := func(verdict, kind string) {
		t.Helper()
		r, err := DiffBehavior(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		if r.Verdict != verdict || len(r.Deltas) != 1 || r.Deltas[0].Kind != kind || len(r.Checks) != 1 || len(r.BaselineChecks) != 1 || r.PlanID != r.Checks[0].ValidationPlanID {
			t.Fatal(r.Text())
		}
	}
	check("satisfied", "unchanged")
	opts.Contract = contract
	check("violated", "regression")
	opts.Base, opts.Target = opts.Target, opts.Base
	check("satisfied", "fixed")
	opts.Target = "HEAD"
	check("violated", "contract_violation")
	contract.Cases[0].Function = "missing"
	r, err := DiffBehavior(t.Context(), opts)
	if err != nil || r.Verdict != "unknown" || len(r.Checks) != 0 {
		t.Fatal(r, err)
	}
}

func TestBehaviorRejectContract(t *testing.T) {
	valid := `{"version":1,"cases":[{"path":"v.py","function":"func1","args":[],"expected":true}]}`
	for _, bad := range []string{"{}", valid + valid, strings.Replace(valid, "v.py", "../v.py", 1), strings.Replace(valid, "v.py", "/tmp/v.py", 1), strings.Replace(valid, "v.py", ".git/v.py", 1), strings.Replace(valid, "func1", "f()", 1), strings.Replace(valid, "true", "null", 1), strings.Replace(valid, "true", `true,"command":["sh"]`, 1)} {
		if _, err := ReadBehaviorContract(strings.NewReader(bad)); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestBehaviorGoAndNoTests(t *testing.T) {
	needTools(t, "go")
	dir := initGateTestRepo(t, map[string]string{"go.mod": "module example.org/sample\n\ngo 1.24\n", "add.go": "package check\nfunc Add() int{return 1}\n", "add_test.go": `package check
import "testing"
func TestAdd(t *testing.T){t.Logf("PIGO_OBSERVE result=%d",Add()); if Add()==2 { t.Fatal("broken") }}`})
	change(t, dir, "2")
	if out, err := exec.Command("git", "-C", dir, "commit", "-am", "changed").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	opts := BehaviorOptions{Cwd: dir, Base: "HEAD^", Target: "HEAD"}
	r, err := DiffBehavior(t.Context(), opts)
	if err != nil || r.Verdict != "violated" || !strings.Contains(r.Text(), "result=2") {
		t.Fatal(r, err)
	}
	opts.Base = "HEAD"
	r, err = DiffBehavior(t.Context(), opts)
	if err != nil || r.Verdict != "unknown" || r.Deltas[0].Kind != "persistent_failure" {
		t.Fatal(r, err)
	}
	opts.Cwd = initGateTestRepo(t, map[string]string{"README.md": "nothing"})
	r, err = DiffBehavior(t.Context(), opts)
	if err != nil || r.Verdict != "unknown" || len(r.Gaps) == 0 {
		t.Fatal(r, err)
	}
}

func TestBehaviorScopeInGoModule(t *testing.T) {
	dir := initGateTestRepo(t, map[string]string{"go.mod": "module example.org/v3\n\ngo 1.24\n", "sub/part/part.go": "package part\n", "sibling/broken.go": "not go"})
	scope := filepath.Join("sub", "part")
	groups, err := workspaceProjects(t.Context(), filepath.Join(dir, scope), scope)
	if err != nil || len(groups) != 1 || len(groups[project{"go", "."}]) != 1 {
		t.Fatal(groups, err)
	}
}

func TestRaceRepeatsOnlyKnownAssertion(t *testing.T) {
	failure := func(kind, name string) verification.Evidence {
		return verification.Evidence{Executor: kind, CriterionID: "go@./" + kind, Status: verification.StatusFailed, ExitCode: 1, Ledger: &verification.TestLedger{ExecutedTests: []string{name}, FailedTests: []string{name}}}
	}
	regular := failure("go_test", "TestNegative")
	checks := map[string]verification.Evidence{regular.CriterionID: regular}
	race := failure("race", "TestNegative")
	if !raceRepeatsFailure(race, checks) || raceRepeatsFailure(failure("race", "TestOther"), checks) || raceRepeatsFailure(race, nil) {
		t.Fatal("matched unrelated failures")
	}
	race.Ledger.RaceDetected = true
	if raceRepeatsFailure(race, checks) {
		t.Fatal("ignored a data race")
	}
	race.Ledger.RaceDetected = false
	race.Ledger.BuildFailed = true
	if raceRepeatsFailure(race, checks) {
		t.Fatal("ignored a build error")
	}
}
