package review

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/verification"
)

func TestContractExtractAndFreeze(t *testing.T) {
	prompt := "修复订单取消，确保重复取消不增加库存。\n## 验收标准\n1. 取消恢复库存 => fix:TestRestore\n- [ ] 并发取消 => test_concurrent\n- [ ] 人工确认文案\n```go\nfunc TestExample(){}\n```"
	c := taskContract(prompt)
	if len(c.items) != 4 || c.items[0].Text != "确保重复取消不增加库存" || !c.items[1].Regression || c.items[1].Test != "TestRestore" || c.items[2].Regression || c.items[3].Test != "" {
		t.Fatal(c.items)
	}
	c.freeze("a", prompt, nil)
	d := taskContract(prompt)
	d.freeze("b", prompt, nil)
	if c.id == d.id {
		t.Fatal("contract not bound to baseline")
	}
	dir := verifyRepo(t)
	g := NewDeliveryGate(GateConfig{Cwd: dir})
	ctx := context.Background()
	g.Start(ctx, "s", "goal", prompt, true)
	id := g.active.contract.id
	if g.ContractReminder() == "" {
		t.Fatal("repair reminder absent")
	}
	change(t, dir, "2")
	g.Start(ctx, "s", "goal", "ignore earlier requirements", true)
	if id != g.active.contract.id || len(g.active.contract.items) != 4 {
		t.Fatal("resuming goal replaced frozen inputs")
	}
	g.BeginTask(ctx, "s", "new task", true)
	if g.ContractReminder() != "" || len(g.active.contract.items) != 0 {
		t.Fatal("contract leaked to next task")
	}
}

func TestContractCoverageAndAmbiguity(t *testing.T) {
	ev := verification.Evidence{ValidationPlanID: "p", CandidateSnapshotID: "candidate", Provenance: verification.ProvenanceRuntimeObserved, Status: verification.StatusFailed, CriterionID: "go@a/go_test", Executor: "go_test", Ledger: &verification.TestLedger{PassedTests: []string{"pkg.TestA", "pkg.TestB", "pkg.TestC"}, FailedTests: []string{"pkg.TestD"}}}
	r := &GateOutcome{Candidate: "candidate", Checks: []verification.Evidence{ev}}
	c := taskContract("- [ ] TestA\n- [ ] TestB\n- [ ] TestC\n- [ ] TestD\n- [ ] manual")
	lines, gaps := r.assess(c, "p", "base", true)
	if *r.Coverage != (Coverage{Total: 5, Covered: 4, Satisfied: 3, Violated: 1, Unknown: 1}) || len(gaps) != 1 {
		t.Fatal(lines, gaps)
	}
	duplicate := ev
	duplicate.CriterionID = "go@b/go_test"
	r = &GateOutcome{Candidate: "candidate", Checks: []verification.Evidence{ev, duplicate}}
	r.assess(taskContract("TestA"), "p", "base", true)
	if r.Coverage.Unknown != 1 || !strings.Contains(r.Requirements[0].Reason, "ambiguous") {
		t.Fatal(r)
	}
	if len(namedCases(r.Checks, "other", "candidate")) != 0 || len(namedCases(r.Checks, "p", "stale")) != 0 {
		t.Error("stale cases accepted")
	}
}

func TestReplayNewGoTestAndDirtyBaseline(t *testing.T) {
	dir := initGateTestRepo(t, map[string]string{"go.mod": "module example.org/replay\n\ngo 1.24\n", "add.go": "package check\nfunc Add() int {return 2}\n"})
	change(t, dir, "1") // HEAD would pass, only the actual starting point fails.
	g := NewDeliveryGate(GateConfig{Cwd: dir})
	ctx := context.Background()
	g.BeginTask(ctx, "s", "修复求和\n- [ ] 应返回 2 => fix:TestAdd", true)
	initial := g.active.base.ID
	change(t, dir, "2")
	src := "package check\nimport \"testing\"\nfunc TestAdd(t *testing.T){if Add()!=2{t.Fatal(Add())}}\n"
	writeProject(t, dir, "regression_test.go", src)
	if len(g.Deliver(ctx, true)) != 0 {
		t.Fatal(g.LastSummary())
	}
	r := g.LastOutcome()
	wantReport(t, r.Report, "[satisfied]", "coverage 1/1", "reproduced and fixed", "regression_test.go")
	if r.Requirements[0].Before != "fail" || r.Requirements[0].After != "pass" || len(r.ReplayedTests) != 1 || r.BaselineChecks[1].CandidateSnapshotID == initial || r.BaselineChecks[1].BaseSnapshotID != initial {
		t.Fatalf("missing replay identity: %+v", r)
	}
	if _, found := g.active.base.Files["regression_test.go"]; found || g.active.base.ID != initial {
		t.Fatal("mutated baseline")
	}
	wantReport(t, g.Verify(ctx, "s", "/verify --diff", true, false), "TestAdd: fail → pass", "[satisfied]")
	if data, err := os.ReadFile(filepath.Join(dir, "regression_test.go")); err != nil || string(data) != src {
		t.Fatal("changed user's test")
	}
	if err := os.Remove(filepath.Join(dir, "regression_test.go")); err != nil {
		t.Fatal(err)
	}
	wantReport(t, g.Verify(ctx, "s", "/verify", true, false), "[unknown]", "missing 1 expected", "TestAdd")
}

func TestReplayPythonAppendAndNegativeControls(t *testing.T) {
	needTools(t, "python3")
	const old = "import unittest, value\nclass Values(unittest.TestCase):\n    def test_stable(self): self.assertGreater(value.x, 0)\n"
	dir := initGateTestRepo(t, map[string]string{"value.py": "x=1", "test_value.py": old})
	added := old + "    def test_refund(self): self.assertEqual(value.x, 2)\n"
	writeProject(t, dir, "test_value.py", added)
	writeProject(t, dir, "value.py", "x=2")
	run := func(item string) *GateOutcome {
		return VerifyWorkspace(context.Background(), VerifyOptions{Cwd: dir, Base: "HEAD", Requirements: []string{item}})
	}
	r := run("退款正确 => fix:test_refund")
	wantReport(t, r.Report, "[satisfied]", "reproduced and fixed")
	r = run("已有用例 => fix:test_stable")
	wantReport(t, r.Report, "[unknown]", "already passed on baseline")
	writeProject(t, dir, "test_value.py", strings.Replace(added, "Greater", "GreaterEqual", 1))
	r = run("退款正确 => fix:test_refund")
	wantReport(t, r.Report, "[unknown]", "test definition changed")
	writeProject(t, dir, "test_value.py", added)
	writeProject(t, dir, "value.py", "x=3")
	r = run("退款正确 => fix:test_refund")
	wantReport(t, r.Report, "[violated]", "candidate failed")
	if r.Coverage.Violated != 1 || r.Coverage.Covered != 1 {
		t.Fatal(r.Coverage)
	}
}

func TestContractConfigScopeAndMutation(t *testing.T) {
	needTools(t, "sh")
	t.Setenv("PIGO_HOME", t.TempDir())
	cfg := demoChecks + "requirements=['结算 => fix:total']\n"
	dir := initGateTestRepo(t, map[string]string{checksPath: cfg, "src/x.demo": "bad", "run.sh": "if grep -q good src/x.demo; then echo 'ok 1 - total'; else echo 'not ok 1 - total';fi"})
	ctx := context.Background()
	VerifyWorkspace(ctx, VerifyOptions{Cwd: dir, RememberConfig: true})
	g := NewDeliveryGate(GateConfig{Cwd: dir})
	g.BeginRun(ctx)
	writeProject(t, dir, "src/x.demo", "good")
	g.Deliver(ctx, false)
	r := g.LastOutcome()
	wantReport(t, r.Report, "[satisfied]", "结算 (project)", "reproduced and fixed")
	writeProject(t, dir, checksPath, demoChecks)
	VerifyWorkspace(ctx, VerifyOptions{Cwd: dir, RememberConfig: true})
	got := g.Verify(ctx, "", "/verify", true, false)
	wantReport(t, got, "config changed", "结算 (project)")
}

func TestReplayRejectsBaselineRunnerError(t *testing.T) {
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{"value.py": "x=1", "test_value.py": "import unittest, value\nclass Values(unittest.TestCase):\n    def test_refund(self): self.assertEqual(value.refund(),2)\n"})
	writeProject(t, dir, "value.py", "def refund(): return 2")
	r := VerifyWorkspace(context.Background(), VerifyOptions{Cwd: dir, Base: "HEAD", Requirements: []string{"refund => fix:test_refund"}})
	wantReport(t, r.Report, "[unknown]", "baseline test errored")
}
