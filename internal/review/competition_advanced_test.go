package review

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

func competeForTest(t *testing.T, o CompetitionOptions) *CompetitionReport {
	t.Helper()
	r, err := Compete(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestChallengeAbsPrecisionAndDraft(t *testing.T) {
	needTools(t, "go")
	dir := initGateTestRepo(t, map[string]string{"go.mod": "module example.org/demo\n\ngo 1.24\n", "abs.go": "package demo\nimport \"math\"\nfunc Abs(n int64)int64{return int64(math.Abs(float64(n)))}\n"})
	right := competitionCommit(t, dir, "abs.go", "package demo\nfunc Abs(n int64)int64{if n<0{return -n};return n}\n")
	opts := BehaviorOptions{Cwd: dir, Base: "HEAD^", Target: right}
	r, err := Distinguish(t.Context(), opts, ChallengeOptions{Target: "abs.go:Abs", Property: "abs"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != "violated" || !slices.Equal(r.Violations, []string{"left"}) || r.Results["right"] != json.Number("9007199254740993") || len(r.Evidence) != 2 || r.Draft == nil {
		t.Fatal(r.Text())
	}
	opts.Contract = r.Draft
	check, err := DiffBehavior(t.Context(), opts)
	if err != nil || !check.Passed {
		t.Fatal(check, err)
	}
}

func TestChallengeCompetingViolations(t *testing.T) {
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{"value.py": "def value(n): return n\n", "test_value.py": `import unittest, value
class Demo(unittest.TestCase):
    def test_value(self): self.assertEqual(value.value(2),2)
`})
	base := historyGit(t, dir, "rev-parse", "HEAD")
	a := competitionCommit(t, dir, "value.py", "def value(n): return abs(n)\n")
	b := competitionCommit(t, dir, "value.py", "def value(n): return max(0,n)\n")
	bad := competitionCommit(t, dir, "value.py", "def value(n): return 42 if n==10 else max(0,n)\n")
	o := CompetitionOptions{Cwd: dir, Base: base, Refs: []string{a, b, bad}, Parallel: 2, Timeout: time.Minute, Challenge: &ChallengeOptions{}, Selection: Selection{Prefer: "maintenance"}}
	r := competeForTest(t, o)
	if r.Verdict != "tie" || r.Challenge.Verdict != "different" || r.Challenge.Draft != nil {
		t.Fatal(r.Text())
	}
	o.Challenge = &ChallengeOptions{Target: "value.py:value", Property: "clamp-zero"}
	r = competeForTest(t, o)
	if r.Winner != "c2" || len(r.Challenge.Draft.Cases) != 2 || !slices.Equal(r.Challenge.Violations, []string{"c1", "c3"}) {
		t.Fatal(r.Text())
	}
	o.Refs = []string{a, bad}
	r = competeForTest(t, o)
	if r.Verdict != "no_winner" {
		t.Fatal(r.Text())
	}
	o.Refs = []string{b, competitionCommit(t, dir, "value.py", "def value(n): return 3//n if n==0 else max(0,n)\n")}
	r = competeForTest(t, o)
	if r.Verdict != "unknown" || r.Challenge.Inconclusive == 0 {
		t.Fatal(r.Text())
	}
}

func TestCompetitionAgentIndependentRepair(t *testing.T) {
	// Use a fractional sentinel so a snapshot ID like base-15ba2ca3a145 cannot match.
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{"price.py": "def price(n): return n\n", "test_price.py": `import unittest, price
class Secret(unittest.TestCase):
    def test_hidden(self): self.assertEqual(price.price(-15.375),0)
`})
	makeAgent := func(which int) Implementer {
		turn := 0
		return Implementer{fmt.Sprint(which), func(ctx context.Context, input string, budget int) (ReviewAnswer, error) {
			if strings.Contains(input, "-15.375") || strings.Contains(input, "test_hidden") || strings.Contains(input, "Secret") || budget != 512 {
				t.Errorf("leaked test information or wrong budget %s %d", input, budget)
			}
			turn++
			if which == 1 {
				if strings.Contains(input, "abs(n)") {
					t.Error("candidate leak")
				}
				return ReviewAnswer{Text: []string{`{"action":"read","file":0}`, `{"action":"edit","edits":[{"file":0,"old":"return n","new":"return -n"}]}`, `{"action":"test"}`, `{"action":"finish"}`}[turn-1]}, nil
			}
			if turn == 3 && !strings.Contains(input, "failed") {
				t.Error("agent missed failed test feedback")
			}
			return ReviewAnswer{Text: []string{`{"action":"search","query":"price"}`, `{"action":"edit","edits":[{"file":0,"old":"return n","new":"return abs(n)"}]}`, `{"action":"edit","edits":[{"file":0,"old":"abs(n)","new":"max(0,n)"}]}`, `{"action":"finish"}`}[turn-1]}, nil
		}}
	}
	o := CompetitionOptions{Cwd: dir, Base: "HEAD", Files: []string{"price.py"}, Agents: []Implementer{makeAgent(1), makeAgent(2)}, MaxTokens: 4096, Turns: 4, Task: "handle negatives", AllowGenerated: true, Parallel: 2, Timeout: time.Minute}
	r := competeForTest(t, o)
	c := r.Candidates[1]
	if r.Winner != "c2" || len(c.Steps) != 4 || c.Steps[2].Status[0] != verification.StatusPassed || c.Steps[1].Snapshot == c.Snapshot || c.Checks[0].ValidationPlanID != r.PlanID {
		t.Fatal(r.Text())
	}
	if historyGit(t, dir, "status", "--porcelain") != "" || strings.Count(historyGit(t, dir, "worktree", "list", "--porcelain"), "worktree ") != 1 {
		t.Fatal("leaked changes")
	}
}

func TestCompetitionFusionAndSynthesis(t *testing.T) {
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{"a.py": "x=0\n", "b.py": "y=0\n", "test_logic.py": `import unittest, a, b
class Logic(unittest.TestCase):
    def test_a(self): self.assertEqual(a.x,1)
    def test_b(self): self.assertEqual(b.y,2)
`})
	base := historyGit(t, dir, "rev-parse", "HEAD")
	a := competitionCommit(t, dir, "a.py", "x=1\n")
	historyGit(t, dir, "checkout", "-q", "--detach", base)
	b := competitionCommit(t, dir, "b.py", "y=2\n")
	o := CompetitionOptions{Cwd: dir, Base: base, Refs: []string{a, b}, Fuse: true, Parallel: 2, Timeout: time.Minute}
	r := competeForTest(t, o)
	if r.Winner != "c3" || len(r.Candidates[2].Parents) != 2 || len(r.Candidates[2].Checks) == 0 || r.Candidates[2].Checks[0].CandidateSnapshotID != r.Candidates[2].Snapshot {
		t.Fatal(r.Text())
	}
	historyGit(t, dir, "checkout", "-q", "--detach", base)
	o.Refs[1] = competitionCommit(t, dir, "a.py", "x=2\n")
	r = competeForTest(t, o)
	if len(r.Candidates) != 2 || !strings.Contains(r.Fusion, "overlapping") {
		t.Fatal(r.Text())
	}
	o.FusionModel = &Implementer{"synth", func(ctx context.Context, request string, limit int) (ReviewAnswer, error) {
		if !strings.Contains(request, "alternatives") || !strings.Contains(request, "x=1") || !strings.Contains(request, "x=2") || strings.Contains(request, "test_b") {
			t.Fatal(request)
		}
		return ReviewAnswer{Text: `{"edits":[{"file":0,"old":"x=0","new":"x=1"},{"file":1,"old":"y=0","new":"y=2"}]}`}, nil
	}}
	o.Task = "combine"
	o.MaxTokens = 1024
	o.Files = []string{"a.py", "b.py"}
	if _, err := Compete(t.Context(), o); err == nil {
		t.Fatal("missing model consent")
	}
	o.AllowGenerated = true
	r = competeForTest(t, o)
	if r.Winner != "c3" || r.Candidates[2].Strategy != "synthesis" {
		t.Fatal(r.Text())
	}
}

func TestCompetitionAdaptiveEscalation(t *testing.T) {
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{"value.py": "x=2\n", "test_value.py": `import unittest,value
class Demo(unittest.TestCase):
    def test_value(self): self.assertEqual(value.x,2)
`})
	calls := 0
	m := Implementer{"demo", func(ctx context.Context, req string, limit int) (ReviewAnswer, error) {
		calls++
		replacement := "x=3"
		if calls == 2 {
			replacement = "x=1+1"
		}
		return ReviewAnswer{Text: fmt.Sprintf(`{"edits":[{"file":0,"old":"x=2","new":%q}]}`, replacement)}, nil
	}}
	o := CompetitionOptions{Cwd: dir, Base: "HEAD", Task: "cleanup", Files: []string{"value.py"}, Adaptive: true, Models: []Implementer{m}, MaxTokens: 4096, Timeout: time.Minute, Parallel: 1, AllowGenerated: true}
	r := competeForTest(t, o)
	if !r.Schedule.Escalated || calls != 2 || r.Winner != "c2" {
		t.Fatal(r.Text())
	}
	o.Task = "修复并发锁问题"
	_, s, e := planWorkers(o, false)
	if e != nil || s.Initial != 3 {
		t.Fatal(s, e)
	}
	o.MaxTokens = 256
	_, s, e = planWorkers(o, false)
	if e != nil || s.Limit != 1 {
		t.Fatal(s, e)
	}
	o.MaxTokens = -1024
	if _, err := Compete(t.Context(), o); err == nil {
		t.Fatal("negative budget")
	}
}

func TestCompetitionSelection(t *testing.T) {
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{"value.py": "x=2\n", "test_value.py": `import unittest,value
class Demo(unittest.TestCase):
    def test_value(self): self.assertEqual(value.x,2)
`})
	base := historyGit(t, dir, "rev-parse", "HEAD")
	a := competitionCommit(t, dir, "value.py", "import os\nx=2\n")
	b := competitionCommit(t, dir, "value.py", "x=1+1\n")
	o := CompetitionOptions{Cwd: dir, Base: base, Refs: []string{a, b}, Parallel: 2, Timeout: time.Minute, Selection: Selection{NoNewDependencies: true, Samples: 2}}
	r := competeForTest(t, o)
	if r.Winner != "c2" || r.Candidates[1].Metrics.P99 <= 0 || len(r.Candidates[1].Metrics.Trials) != 2 {
		t.Fatal(r.Text())
	}
	o.Selection = Selection{MaxMemory: 1, Samples: 2}
	r = competeForTest(t, o)
	if r.Winner != "" {
		t.Fatal(r.Text())
	}
	r = &CompetitionReport{Verdict: "tie", Candidates: []Competitor{{ID: "a", Verdict: "satisfied", Metrics: &Measurements{P99: 10, PeakRSS: 100}}, {ID: "b", Verdict: "satisfied", Metrics: &Measurements{P99: 20, PeakRSS: 20}}, {ID: "c", Verdict: "satisfied", Metrics: &Measurements{P99: 30, PeakRSS: 200}}}}
	r.rank(Selection{Pareto: true, Prefer: "memory"})
	if r.Winner != "b" || !slices.Equal(r.Frontier, []string{"a", "b"}) {
		t.Fatal(r)
	}
	m := measureChanges(&Competitor{}, []workspace.FileChange{{Path: "a.py", BeforeBytes: []byte("def old(n): return n"), AfterBytes: []byte("def f(n): return eval(n)")}})
	if len(m.APIChanges) != 1 || len(m.Security) != 1 {
		t.Fatal(m)
	}
}

func TestChallengeSolePropertyAndImplicitTarget(t *testing.T) {
	needTools(t, "python3")
	const helper = "def helper(x): return x\n"
	dir := initGateTestRepo(t, map[string]string{"n.py": helper + "def f(n): return n\n"})
	base := historyGit(t, dir, "rev-parse", "HEAD")
	a := competitionCommit(t, dir, "n.py", helper+"def f(n): return abs(n)\n")
	b := competitionCommit(t, dir, "n.py", helper+"def f(n): return max(n,0)\n")
	d, err := Distinguish(t.Context(), BehaviorOptions{Cwd: dir, Base: a, Target: b}, ChallengeOptions{})
	if err != nil || d.Target != "n.py:f" || d.Verdict != "different" {
		t.Fatal(d, err)
	}
	o := CompetitionOptions{Cwd: dir, Base: base, Refs: []string{a, b}, Timeout: time.Minute, Parallel: 2, Challenge: &ChallengeOptions{Property: "clamp-zero", Target: "n.py:f"}}
	r := competeForTest(t, o)
	if r.Winner != "c2" {
		t.Fatal(r.Text())
	}
	o.Challenge.Target = "n.py:missing"
	r = competeForTest(t, o)
	if r.Verdict != "unknown" || r.Winner != "" {
		t.Fatal(r.Text())
	}
}
