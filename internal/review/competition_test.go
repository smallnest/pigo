package review

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

func competitionCommit(t *testing.T, dir, path, content string) string {
	t.Helper()
	writeProject(t, dir, path, content)
	historyGit(t, dir, "add", path)
	historyGit(t, dir, "commit", "-qm", path)
	return historyGit(t, dir, "rev-parse", "HEAD")
}

func TestCompetitionContractAndFrozenSuites(t *testing.T) {
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{"api/price.py": "def price(n): return -1\n", "api/test_price.py": `import unittest, price
class Prices(unittest.TestCase):
    def test_positive(self): self.assertEqual(price.price(2), 2)
`, "other.py": "x=1"})
	base := historyGit(t, dir, "rev-parse", "HEAD")
	fix := func(expr string) string {
		return competitionCommit(t, dir, "api/price.py", "def price(n): return "+expr+"\n")
	}
	a, b, bad, alt := fix("n"), fix("max(0,n)"), fix("0"), fix("n if n>0 else 0")
	cheat := competitionCommit(t, dir, "api/test_price.py", "raise RuntimeError()")
	outside := competitionCommit(t, dir, "other.py", "x=2")
	writeProject(t, dir, "api/price.py", "local dirty edits")
	historyGit(t, dir, "add", "api/price.py")
	writeProject(t, dir, "api/price.py", "unstaged")
	writeProject(t, dir, "api/local.py", "untracked")
	status := historyGit(t, dir, "status", "--porcelain")
	contract, err := ReadBehaviorContract(strings.NewReader(`{"version":1,"cases":[{"path":"price.py","function":"price","args":[-1],"expected":0}]}`))
	if err != nil {
		t.Fatal(err)
	}
	o := CompetitionOptions{Cwd: filepath.Join(dir, "api"), Base: base, Parallel: 2, Timeout: time.Minute, Contract: contract}
	run := func(verdict, winner string, refs ...string) *CompetitionReport {
		t.Helper()
		o.Refs = refs
		r, err := Compete(t.Context(), o)
		if err != nil {
			t.Fatal(err)
		}
		if r.Verdict != verdict || r.Winner != winner {
			t.Fatal(r.Text())
		}
		return r
	}
	r := run("winner", "c2", a, b, bad, cheat)
	if len(r.BaselineChecks) != 2 || r.Candidates[3].Verdict != "rejected" || len(r.Candidates[3].Checks) != 0 || !strings.Contains(r.Text(), "contract_violation") {
		t.Fatal(r.Text())
	}
	for _, c := range r.Candidates[:3] {
		if c.PatchDigest != fmt.Sprintf("sha256:%x", sha256.Sum256(c.Patch)) || len(c.Checks) != 2 {
			t.Fatal(c)
		}
		for _, ev := range c.Checks {
			if ev.BaseSnapshotID != r.BaseSnapshot || ev.ValidationPlanID != r.PlanID || ev.CandidateSnapshotID != c.Snapshot || ev.PatchDigest != c.PatchDigest {
				t.Fatal(ev)
			}
		}
	}
	run("tie", "", alt, b)
	run("no_winner", "", bad, a)
	o.Contract = nil
	if run("winner", "c1", a, outside).Candidates[1].Verdict != "rejected" {
		t.Fatal("scope escape")
	}
	o.Refs = []string{a, a}
	if _, err := Compete(t.Context(), o); err == nil {
		t.Fatal("duplicate commit")
	}
	if status != historyGit(t, dir, "status", "--porcelain") || strings.Count(historyGit(t, dir, "worktree", "list", "--porcelain"), "worktree ") != 1 {
		t.Fatal("checkout changed or temporary tree leaked")
	}
}

func TestCompetitionGoAndUnknown(t *testing.T) {
	needTools(t, "go")
	dir := initGateTestRepo(t, map[string]string{"go.mod": "module example.org/demo\n\ngo 1.24\n", "value.go": "package demo\nconst N=0\n", "value_test.go": `package demo
import "testing"
func TestN(t *testing.T){if N==3 {t.Skip()};if N!=1 {t.Fatal(N)}}`})
	o := CompetitionOptions{Cwd: dir, Base: historyGit(t, dir, "rev-parse", "HEAD"), Parallel: 2, Timeout: time.Minute}
	for _, v := range []string{"1", "2", "3"} {
		o.Refs = append(o.Refs, competitionCommit(t, dir, "value.go", "package demo\nconst N="+v+"\n"))
	}
	r, err := Compete(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != "unknown" || r.Winner != "" || r.Candidates[0].Verdict != "satisfied" || r.Candidates[1].Verdict != "violated" || r.Candidates[2].Verdict != "unknown" {
		t.Fatal(r.Text())
	}
}

func TestCompetitionObservationsAndRunner(t *testing.T) {
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{".pigo/verify.toml": `version=1
[[checks]]
name="price"
command=["python3","run.py"]
report="json"`, "run.py": `import json, value
print(json.dumps({"tests":[{"name":"charge","status":"passed","observations":[str(value.x)]}]}))`, "value.py": "x=0"})
	o := CompetitionOptions{Cwd: dir, Base: historyGit(t, dir, "rev-parse", "HEAD"), Approve: true, Parallel: 1, Timeout: time.Minute}
	a := competitionCommit(t, dir, "value.py", "x=1")
	b := competitionCommit(t, dir, "value.py", "x=2")
	runner := competitionCommit(t, dir, "run.py", "raise Exception()")
	o.Refs = []string{a, b, runner}
	r, err := Compete(t.Context(), o)
	if err != nil || r.Verdict != "unknown" {
		t.Fatal(r, err)
	}
	o.Contract = &BehaviorContract{Version: 1, Observations: []ObservationRule{{"project/price", "charge", []string{"2"}}}}
	r, err = Compete(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if r.Winner != "c2" || r.Candidates[2].Verdict != "rejected" || !strings.Contains(r.Text(), "[accepted]") {
		t.Fatal(r.Text())
	}
}

func TestCompetitionRejectsMalformedEditsAndEvidence(t *testing.T) {
	for _, text := range []string{`{"edits":[]}`, `{"edits":[{"file":0,"old":"n","new":"n"}]}`, `{"edits":[{"file":1,"old":"nn","new":"n"}]}`, `{"edits":[{"file":0,"old":"nn","new":"x","path":"x"}]}`, `{"edits":[{"file":0,"old":"nn","new":"nn"}]}`} {
		if _, err := applyEdits(&workspace.Baseline{}, []implementationSource{{"a.py", "nn", "a.py"}}, text); err == nil {
			t.Fatal(text)
		}
	}
	j := competitionJudge{base: &workspace.Baseline{ID: "base"}, plan: verification.ValidationPlan{ID: "plan"}}
	for _, path := range []string{"../a.py", "/tmp/a.go", ".pigo/x.js", "x_test.go", "foo.test.ts", "build.rs", "test/suite.py", "package.json", "conftest.py", "node_modules/value.js"} {
		if j.allowed(path) {
			t.Fatal(path)
		}
	}
	c := Competitor{Verdict: "unknown", Snapshot: "target", PatchDigest: "digest"}
	j.assess(&c, competitionRun{checks: []verification.Evidence{{BaseSnapshotID: "base", ValidationPlanID: "plan", CandidateSnapshotID: "target", PatchDigest: "wrong", Provenance: verification.ProvenanceRuntimeObserved, Status: verification.StatusPassed}}})
	if c.Verdict != "unknown" || !strings.Contains(c.Reason, "binding") {
		t.Fatal(c)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Compete(ctx, CompetitionOptions{Cwd: t.TempDir(), Refs: []string{"a", "b"}, Base: "HEAD", Parallel: 1, Timeout: time.Minute}); err == nil {
		t.Fatal("ignored cancellation")
	}
}

func TestCompetitionMixedInputsAndFailureIsolation(t *testing.T) {
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{"price.py": "def price(n): return n\n"})
	base := historyGit(t, dir, "rev-parse", "HEAD")
	ref := competitionCommit(t, dir, "price.py", "def price(n): return abs(n)\n")
	contract, err := ReadBehaviorContract(strings.NewReader(`{"version":1,"cases":[{"path":"price.py","function":"price","args":[-1],"expected":0}]}`))
	if err != nil {
		t.Fatal(err)
	}
	generate := func(ctx context.Context, request string, limit int) (ReviewAnswer, error) {
		if strings.Contains(request, "abs(n)") || strings.Contains(request, "expected") || limit != 512 {
			t.Errorf("leak or unexpected budget %q %d", request, limit)
		}
		return ReviewAnswer{Text: `{"edits":[{"file":0,"old":"return n","new":"return max(0,n)"}]}`}, nil
	}
	o := CompetitionOptions{Cwd: dir, Base: base, Refs: []string{ref}, Files: []string{"price.py"}, Models: []Implementer{{"local", generate}}, AllowGenerated: true, Task: "clamp negatives", Parallel: 1, Timeout: time.Minute, Contract: contract, MaxTokens: 512}
	r, err := Compete(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if r.Winner != "c2" || len(r.BaselineChecks) != 1 {
		t.Fatal(r.Text())
	}
	o.Models = append(o.Models, Implementer{"broken", func(context.Context, string, int) (ReviewAnswer, error) { return ReviewAnswer{OutputTokens: 513}, nil }})
	o.MaxTokens = 1024
	r, err = Compete(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if r.Winner != "" || r.Verdict != "unknown" || r.Candidates[1].Verdict != "satisfied" || !strings.Contains(r.Candidates[2].Reason, "budget") {
		t.Fatal(r.Text())
	}
	o.Contract = nil
	r, err = Compete(t.Context(), o)
	if err != nil || r.Verdict != "unknown" || r.Candidates[1].Verdict != "unknown" {
		t.Fatal(r, err)
	}
}

func TestCompetitionIdenticalPatchDisagreement(t *testing.T) {
	r := CompetitionReport{Candidates: []Competitor{{ID: "c1", PatchDigest: "p", Verdict: "violated"}, {ID: "c2", PatchDigest: "p", Verdict: "satisfied"}}}
	r.decide()
	if r.Verdict != "unknown" || r.Winner != "" || r.Reason == "" {
		t.Fatal(r)
	}
}

func TestCompetitionNodeArrow(t *testing.T) {
	needTools(t, "node")
	dir := initGateTestRepo(t, map[string]string{"price.js": "exports.price = n => n;\n", "price.test.js": `const test = require('node:test'); const assert = require('node:assert');
const {price} = require('./price.js'); test('positive', () => assert.equal(price(3),3));`})
	contract, err := ReadBehaviorContract(strings.NewReader(`{"version":1,"cases":[{"path":"price.js","function":"price","args":[-17],"expected":0}]}`))
	if err != nil {
		t.Fatal(err)
	}
	base := historyGit(t, dir, "rev-parse", "HEAD")
	a := competitionCommit(t, dir, "price.js", "exports.price = n => Math.abs(n);\n")
	b := competitionCommit(t, dir, "price.js", "exports.price = n => Math.max(n,0);\n")
	r, err := Compete(t.Context(), CompetitionOptions{Cwd: dir, Base: base, Refs: []string{a, b}, Contract: contract, Parallel: 2, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if r.Winner != "c2" {
		t.Fatal(r.Text())
	}
}

func TestCompetitionGenerationBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	c := Competitor{Verdict: "unknown"}
	m := Implementer{Connection: "local", Generate: func(context.Context, string, int) (ReviewAnswer, error) {
		cancel()
		return ReviewAnswer{Text: `{"edits":[{"file":0,"old":"n","new":"x"}]}`}, nil
	}}
	if snap := c.generate(ctx, &workspace.Baseline{}, m, 0, "change", []implementationSource{{"a.py", "n", "a.py"}}, 512); snap != nil || !strings.Contains(c.Reason, "expired") {
		t.Fatal(c)
	}
}
