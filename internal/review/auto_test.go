package review

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func autoFixture(t *testing.T, condition string) AutoOptions {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	return AutoOptions{Cwd: causeRepo(t, condition), Task: "fix calculation", MaxRuns: 48, MaxTokens: 8192, Timeout: 2 * time.Minute, Learn: true}
}

func runAuto(t *testing.T, o AutoOptions, want string) *AutoReport {
	t.Helper()
	r, e := Auto(t.Context(), o)
	if e != nil {
		t.Fatal(e)
	}
	if r.Verdict != want || (want == "satisfied") != (len(r.Patch) > 0) {
		t.Fatal(r.Text())
	}
	return r
}

func TestAutoLocalCheckpoint(t *testing.T) {
	o := autoFixture(t, "value.a == 1")
	writeProject(t, o.Cwd, "value.py", "a=1\n\nb=1\n\nc=1\n")
	o.Checkpoint = "local"
	o.MaxRuns = 7
	r := runAuto(t, o, "unknown")
	if !r.Cause.Exhausted {
		t.Fatal(r.Text())
	}
	if _, err := Auto(t.Context(), o); err == nil {
		t.Fatal("overwrote checkpoint")
	}
	o.MaxRuns = 48
	o.Resume = true
	r = runAuto(t, o, "satisfied")
	if !strings.Contains(r.Text(), "resume_subset") || len(r.Cause.Removed) != 2 || bytes.Contains(r.Patch, []byte("+b=1")) {
		t.Fatal(r.Text())
	}
	rows, err := Experiences(o.Cwd, false)
	if err != nil || len(rows) != 1 || rows[0].Removed != 2 {
		t.Fatal(rows, err)
	}
	writeProject(t, o.Cwd, "value.py", "a=2\n")
	if _, err := Auto(t.Context(), o); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatal(err)
	}
}

func TestAutoCompetition(t *testing.T) {
	o := autoFixture(t, "value.a == 1")
	o.Base = historyGit(t, o.Cwd, "rev-parse", "HEAD")
	bad := competitionCommit(t, o.Cwd, "value.py", "a=2\n\nb=0\n\nc=0\n")
	good := competitionCommit(t, o.Cwd, "value.py", "a=1\n\nb=2\n\nc=0\n")
	other := competitionCommit(t, o.Cwd, "value.py", "a=1\n\nb=0\n\nc=0\n")
	o.Refs = []string{bad, good}
	r := runAuto(t, o, "satisfied")
	if r.Competition.Winner != "c2" || len(r.Cause.Removed) != 1 {
		t.Fatal(r.Text())
	}
	o.Refs = []string{other, good}
	runAuto(t, o, "unknown")
	o.Refs = []string{bad}
	runAuto(t, o, "violated")
}

func TestAutoAgentAndResume(t *testing.T) {
	o := autoFixture(t, "value.a == 1")
	o.Checkpoint = "agent"
	o.Files = []string{"value.py"}
	var requested int
	o.Agents = []Implementer{{"fixture", func(ctx context.Context, req string, limit int) (ReviewAnswer, error) {
		requested += limit
		if strings.Contains(req, "a=1") {
			return ReviewAnswer{Text: `{"action":"finish"}`, OutputTokens: 5}, nil
		}
		return ReviewAnswer{Text: `{"edits":[{"file":0,"old":"a=0","new":"a=1"}]}`, OutputTokens: 10}, nil
	}}}
	if _, err := Auto(t.Context(), o); err == nil || requested != 0 {
		t.Fatal("generation without consent")
	}
	o.AllowGenerated = true
	o.OutputPrice = 1
	o.CostLimit = 0.512
	r := runAuto(t, o, "satisfied")
	if requested > 512 || r.OutputTokens != 15 || r.ReservedUSD > o.CostLimit {
		t.Fatal(requested, r.Text())
	}
	calls := requested
	o.Resume = true
	again := runAuto(t, o, "satisfied")
	if requested != calls || again.PatchDigest != r.PatchDigest || again.Competition != nil {
		t.Fatal(again.Text())
	}
	o.CostLimit = .001
	if _, e := Auto(t.Context(), o); e == nil {
		t.Fatal("unfunded")
	}
}

func TestAutoPassingBaseAndRegression(t *testing.T) {
	o := autoFixture(t, "value.a == 0")
	writeProject(t, o.Cwd, "value.py", "a=0\n\nb=1\n\nc=0\n")
	runAuto(t, o, "unknown")
	o.Task = "clean up"
	runAuto(t, o, "satisfied")
	writeProject(t, o.Cwd, "value.py", "a=1\n")
	runAuto(t, o, "violated")
}

func TestExperienceEscalatesOnlyOwnProject(t *testing.T) {
	o := autoFixture(t, "value.a == 1")
	o.PlanOnly = true
	s := classify(o.Task, nil, false, false)
	for i := range 3 {
		if err := remember(o.Cwd, fmt.Sprint(i), "verify", "violated", s, true, 0); err != nil {
			t.Fatal(err)
		}
	}
	p := runAuto(t, o, "planned").Strategy
	if !p.Deep || p.Workers != 2 || p.History != 3 || p.Trials != 32 {
		t.Fatal(p)
	}
	dir, _ := projectDir(o.Cwd)
	entries, _ := os.ReadDir(filepath.Join(dir, "outcomes"))
	for _, f := range entries {
		data, _ := os.ReadFile(filepath.Join(dir, "outcomes", f.Name()))
		if bytes.Contains(data, []byte(o.Task)) {
			t.Fatal("stored task text")
		}
	}
	o.Learn = false
	if runAuto(t, o, "planned").Strategy.Deep {
		t.Fatal("ignored opt out")
	}
	rows, e := Experiences(t.TempDir(), false)
	if e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
	if _, e := Experiences(o.Cwd, true); e != nil {
		t.Fatal(e)
	}
	o.Learn = true
	if runAuto(t, o, "planned").Strategy.Deep {
		t.Fatal("forgotten history")
	}
	o.Task = "修复重复退款"
	if runAuto(t, o, "planned").Strategy.Risk != "high" {
		t.Fatal("risk")
	}
}

func TestAdaptiveGate(t *testing.T) {
	o := autoFixture(t, "value.a == 1")
	g := NewDeliveryGate(GateConfig{Cwd: o.Cwd, Adaptive: true, Learn: true, Reviewer: func(context.Context, string, int) (ReviewAnswer, error) {
		t.Fatal("unexpected model call")
		return ReviewAnswer{}, nil
	}})
	g.BeginTask(t.Context(), "demo", "退款", true)
	wantReport(t, g.Verify(t.Context(), "demo", "/verify --status", false, true), "enabled=true", "adaptive=true learn=true", "Read-only", "Checks blocked")
	writeProject(t, o.Cwd, "value.py", "a=1\n")
	g.Deliver(t.Context(), false)
	r := g.LastOutcome()
	if r == nil || r.Strategy == nil || !r.Strategy.Deep || !strings.Contains(r.Report, "Adaptive review") {
		t.Fatal(r)
	}
	rows, err := Experiences(o.Cwd, false)
	if err != nil || len(rows) != 1 || rows[0].Category != "money" {
		t.Fatal(rows, err)
	}
}

func TestHistoricalPair(t *testing.T) {
	needTools(t, "go")
	dir := initGateTestRepo(t, map[string]string{"go.mod": "module example.org/demo\n\ngo 1.24\n", "value.go": "package demo\nconst V=0\n"})
	writeProject(t, dir, "value_test.go", `package demo
import "testing"
func TestFirst(t *testing.T){if V!=1{t.Fail()}}

func TestHidden(t *testing.T){if V!=1{t.Fail()}}
`)
	historyGit(t, dir, "add", "value_test.go")
	competitionCommit(t, dir, "value.go", "package demo\nconst V=1\n")
	r, e := EvaluateHistory(t.Context(), dir, "HEAD", 1, time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	if len(r.Pairs) != 1 || r.Single.Rejected != 1 || r.Adaptive.Passed != 1 || r.Pairs[0].Hidden[0] != "TestHidden" {
		t.Fatal(r)
	}
	var s ReplayStats
	s.add(ReplayScore{Check: "satisfied", Independent: "violated"})
	s.add(ReplayScore{Check: "satisfied", Independent: "unknown"})
	if s.Unknown != 1 || s.FalseDelivery != 1 {
		t.Fatal(s)
	}
}

func TestAutoWorkspaceReplay(t *testing.T) {
	o := autoFixture(t, "value.a>=0")
	writeProject(t, o.Cwd, "value.py", `a=1
`)
	writeProject(t, o.Cwd, "test_more.py", `import unittest,value
class Test(unittest.TestCase):
    def test_value(self): self.assertEqual(value.a,1)
`)
	r, e := Auto(t.Context(), o)
	if e != nil {
		t.Fatal(e)
	}
	if r.Verification == nil || r.Verdict != "satisfied" || len(r.Patch) != 0 || len(r.Verification.ReplayedTests) == 0 {
		t.Fatal(r.Text())
	}
}

func TestInterruptedAgentNeverRepurchased(t *testing.T) {
	o := autoFixture(t, "value.a == 1")
	o.Checkpoint = "stopped"
	o.Files = []string{"value.py"}
	o.AllowGenerated = true
	o.MaxTokens = 512
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	o.Agents = []Implementer{{"fixture", func(context.Context, string, int) (ReviewAnswer, error) {
		calls++
		cancel()
		return ReviewAnswer{}, context.Canceled
	}}}
	if _, err := Auto(ctx, o); err == nil || calls != 1 {
		t.Fatal(err, calls)
	}
	o.Resume = true
	if _, err := Auto(t.Context(), o); err == nil || !strings.Contains(err.Error(), "no selected candidate") || calls != 1 {
		t.Fatal(err, calls)
	}
}

func TestAutoDeepGoRepair(t *testing.T) {
	needTools(t, "go")
	if data, err := exec.Command("go", "env", "CGO_ENABLED").Output(); err != nil || strings.TrimSpace(string(data)) != "1" {
		t.Skip("go test -race requires cgo")
	}
	dir := initGateTestRepo(t, map[string]string{
		"go.mod":        "module example.org/shop\n\ngo 1.24\n",
		"price.go":      "package shop\nfunc Price(n int) int { return n }\n",
		"price_test.go": "package shop\nimport \"testing\"\nfunc TestNegative(t *testing.T){if Price(-2)!=0 {t.Fail()}}\n",
	})
	writeProject(t, dir, "price.go", "package shop\nfunc Price(n int) int { return max(n,0) }\n")
	r := runAuto(t, AutoOptions{Cwd: dir, Task: "修复负数价格", Deep: true, MaxRuns: 16, Timeout: 2 * time.Minute}, "satisfied")
	for _, trial := range r.Cause.Trials {
		if len(trial.Checks) != 3 || trial.Checks[2].Executor != "race" || trial.Checks[2].Status != trial.Checks[1].Status {
			t.Fatalf("incomplete %s: %+v", trial.Stage, trial.Checks)
		}
	}
}
