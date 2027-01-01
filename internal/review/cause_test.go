package review

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func runCause(t *testing.T, o CauseOptions, want string) *CauseReport {
	t.Helper()
	r, err := AnalyzeCause(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if r.Verdict != want || len(r.Trials) > r.MaxRuns || (want == "minimal") != (len(r.Patch) > 0) {
		t.Fatal(r.Text())
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ReadCauseReport(bytes.NewReader(data))
	if err != nil || parsed.Text() != r.Text() || len(parsed.Patch) > 0 {
		t.Fatal(parsed, err)
	}
	if want == "minimal" && r.PatchDigest != fmt.Sprintf("sha256:%x", sha256.Sum256(r.Patch)) {
		t.Fatal("patch not bound to evidence")
	}
	return r
}

func causeRepo(t *testing.T, condition string) string {
	t.Helper()
	needTools(t, "python3")
	return initGateTestRepo(t, map[string]string{"value.py": "a=0\n\nb=0\n\nc=0\n", "test_value.py": "import unittest,value\nclass Check(unittest.TestCase):\n    def test_value(self): self.assertTrue(" + condition + ")\n"})
}

func TestCauseJointAndAlternativeFixes(t *testing.T) {
	for _, tc := range []struct {
		condition, effect, alone string
		kept                     int
	}{
		{"value.a and value.b", "required", "violated", 2},
		{"value.a or value.b", "removable", "satisfied", 1},
	} {
		t.Run(tc.condition, func(t *testing.T) {
			dir := causeRepo(t, tc.condition)
			base := historyGit(t, dir, "rev-parse", "HEAD")
			target := competitionCommit(t, dir, "value.py", "a=1\n\nb=1\n\nc=1\n")
			writeProject(t, dir, "value.py", "unstaged invalid local code")
			o := CauseOptions{Cwd: dir, Base: base, Target: target}
			r := runCause(t, o, "analyzed")
			if len(r.Fixed) != 1 || len(r.Groups) != 3 || r.Groups[2].Effect != "removable" {
				t.Fatal(r.Text())
			}
			for _, g := range r.Groups[:2] {
				if g.Effect != tc.effect || r.Trials[g.Alone-1].Verdict != tc.alone {
					t.Fatal(r.Text())
				}
			}
			o.Minimize = true
			r = runCause(t, o, "minimal")
			if len(r.Kept) != tc.kept || !slices.Contains(r.Removed, 3) || bytes.Contains(r.Patch, []byte("+c=1")) {
				t.Fatal(r.Text())
			}
			for i, id := range r.Kept {
				trial := r.Trials[r.Groups[id-1].Without-1]
				if !slices.Equal(trial.Included, excluding(r.Kept, i, i+1)) || trial.Verdict != "violated" {
					t.Fatal(r.Text())
				}
			}
			o.MaxRuns = 5
			if !runCause(t, o, "unknown").Exhausted {
				t.Fatal("missing budget signal")
			}
			if strings.Count(historyGit(t, dir, "worktree", "list", "--porcelain"), "worktree ") != 1 {
				t.Fatal("leaked tree")
			}
		})
	}
}

func TestCauseDirtySelectionAndFailureControls(t *testing.T) {
	dir := causeRepo(t, "value.a == 2")
	writeProject(t, dir, "value.py", "a=1\nb=1\nc=0\n")
	historyGit(t, dir, "add", "value.py")
	o := CauseOptions{Cwd: dir, Minimize: true, Granularity: "line"}
	runCause(t, o, "not_fixed")
	writeProject(t, dir, "value.py", "a=2\n\nb=1\n\nc=0\n")
	writeProject(t, dir, "other.py", "unrelated=True\n")
	status := historyGit(t, dir, "status", "--porcelain")
	diff := historyGit(t, dir, "diff")
	index := historyGit(t, dir, "diff", "--cached")
	r := runCause(t, o, "minimal")
	if !r.Worktree || len(r.Removed) != 2 || !strings.Contains(string(r.Patch), "+a=2") {
		t.Fatal(r.Text())
	}
	if status != historyGit(t, dir, "status", "--porcelain") || diff != historyGit(t, dir, "diff") || index != historyGit(t, dir, "diff", "--cached") {
		t.Fatal("modified user's working tree or index")
	}
	writeProject(t, dir, "test_value.py", "raise Exception()")
	if _, err := AnalyzeCause(t.Context(), o); err == nil {
		t.Fatal("accepted test edit")
	}
	o.Files = []string{"value.py"}
	runCause(t, o, "minimal")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := AnalyzeCause(ctx, o); err == nil {
		t.Fatal("ignored cancellation")
	}
	ok := causeRepo(t, "value.a == 0")
	writeProject(t, ok, "value.py", "a=0\nb=1\n")
	runCause(t, CauseOptions{Cwd: ok}, "no_failure")
}

func TestCauseIncompleteSubsetCannotProveNecessity(t *testing.T) {
	needTools(t, "python3")
	o := CauseOptions{Minimize: true, Granularity: "line"}
	dir := initGateTestRepo(t, map[string]string{"a.py": "n=0\n", "b.py": "import a\nx=0\n", "test_b.py": "import b,unittest\nclass Demo(unittest.TestCase):\n    def test_x(self): self.assertEqual(b.x,1)\n"})
	writeProject(t, dir, "a.py", "n=0\nanswer=1\n")
	writeProject(t, dir, "b.py", "import a\nx=a.answer\n")
	o.Cwd = dir
	r := runCause(t, o, "unknown")
	if r.Exhausted || !strings.Contains(r.Text(), "unknown") {
		t.Fatal(r.Text())
	}
}

func TestCauseGoContract(t *testing.T) {
	needTools(t, "go")
	dir := initGateTestRepo(t, map[string]string{"go.mod": "module example.org/cause\n\ngo 1.24\n", "price.go": "package demo\nfunc Price(n int)int{return n}\nconst internal=1\n", "price_test.go": `package demo
import "testing"
func TestPositive(t *testing.T){if Price(2)!=2{t.Fatal()}}
`})
	writeProject(t, dir, "price.go", "package demo\nfunc Price(n int)int{return max(0,n)}\nconst internal=99\n")
	contract, err := ReadBehaviorContract(strings.NewReader(`{"version":1,"cases":[{"path":"price.go","function":"Price","args":[-2],"expected":0}]}`))
	if err != nil {
		t.Fatal(err)
	}
	r := runCause(t, CauseOptions{Cwd: dir, Minimize: true, Granularity: "line", Contract: contract}, "minimal")
	if len(r.Kept) != 1 || !slices.Equal(r.Removed, []int{2}) || !strings.Contains(r.Fixed[0], "Price") {
		t.Fatal(r.Text())
	}
}

func TestCauseRejectsUnstableBase(t *testing.T) {
	needTools(t, "sh")
	marker := filepath.Join(t.TempDir(), "seen")
	dir := initGateTestRepo(t, map[string]string{".pigo/verify.toml": `version=1
[[checks]]
name="check"
command=["sh","run.sh"]
report="json"`, "value.py": "x=0\n", "run.sh": fmt.Sprintf(`if test -e '%s'; then
 echo '{"tests":[{"name":"x","status":"passed"}]}'
else
 touch '%s'
 echo '{"tests":[{"name":"x","status":"failed"}]}'
 exit 1
fi
`, marker, marker)})
	writeProject(t, dir, "value.py", "x=1\n")
	r := runCause(t, CauseOptions{Cwd: dir, Approve: true, Minimize: true}, "unknown")
	if !strings.Contains(r.Reason, "control changed") {
		t.Fatal(r.Text())
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
}
