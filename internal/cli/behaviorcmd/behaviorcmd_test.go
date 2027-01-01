package behaviorcmd

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/review"
)

func TestBehaviorDiffCLI(t *testing.T) {
	for _, tool := range []string{"git", "sh"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	t.Setenv("PIGO_HOME", t.TempDir())
	root := t.TempDir()
	dir := filepath.Join(root, "api")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, data)
		}
		return strings.TrimSpace(string(data))
	}
	write := func(name, src string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(tag string) { git("add", "."); git("commit", "-qm", tag); git("tag", tag) }
	git("init", "-q")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.org")
	write(".pigo/verify.toml", `version=1
[[checks]]
name="checkout"
command=["sh","run.sh"]
report="json"
`)
	write("run.sh", "echo ran > generated\ncat result\n")
	write("result", `{"tests":[{"name":"refund","status":"passed","observations":["code=ok","calls=1"]}]}`)
	commit("v1")
	// Generate a real project report, then retain only its named observations.
	verified := review.VerifyWorkspace(t.Context(), review.VerifyOptions{Cwd: dir, ApproveConfig: true})
	if !verified.Passed {
		t.Fatal(verified.Report)
	}
	data, err := json.Marshal(verified)
	if err != nil {
		t.Fatal(err)
	}
	var captured, stderr bytes.Buffer
	if code := Run([]string{"capture", "-"}, bytes.NewReader(data), &captured, &stderr); code != 0 {
		t.Fatal(&stderr)
	}
	if strings.Contains(captured.String(), "run.sh") || !strings.Contains(captured.String(), "calls=1") {
		t.Fatal(&captured)
	}
	write("result", `{"tests":[{"name":"refund","status":"passed","observations":["code=ok","calls=2"]}]}`)
	write(".pigo/verify.toml", "invalid target config")
	commit("v2")
	write("result", `{"tests":[{"name":"refund","status":"failed"},{"name":"extra","status":"passed"}]}`)
	commit("v3")
	write("run.sh", "echo 'replacement'\n")
	commit("v4")
	write("result", "dirty")
	git("add", ".")
	write("result", "even dirtier")
	write("untracked", "local")
	write("lock.json", captured.String())
	write("approved.json", strings.Replace(captured.String(), "calls=1", "calls=2", 1))
	write("missing.json", strings.Replace(captured.String(), "refund", "missing", 1))
	status := git("status", "--porcelain")
	call := func(code int, base, target string, flags ...string) review.BehaviorReport {
		t.Helper()
		var out, diag bytes.Buffer
		args := append([]string{"diff", base, target, "-C", dir, "--json"}, flags...)
		if got := Run(args, nil, &out, &diag); got != code {
			t.Fatalf("%v => %d want %d: %s %s", args, got, code, &out, &diag)
		}
		var r review.BehaviorReport
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatal(err, &out, &diag)
		}
		return r
	}
	if r := call(2, "v1", "v2"); !strings.Contains(r.Summary, "untrusted") {
		t.Fatal(r)
	}
	call(2, "v1", "missing", "--approve")
	if r := call(0, "v1", "v1", "--strict", "--approve"); !r.Passed || r.Deltas[0].Kind != "unchanged" {
		t.Fatal(r)
	}
	r := call(0, "v1", "v2", "--approve")
	if r.Verdict != "unknown" || r.Deltas[0].Kind != "changed" || r.Deltas[0].ObservationsAfter[1] != "calls=2" || len(r.Timings) != 1 || r.BaseCommit != git("rev-parse", "v1") || r.TargetCommit != git("rev-parse", "v2") {
		t.Fatal(r)
	}
	if r.BaselineChecks[0].ValidationPlanID != r.PlanID || r.Checks[0].ValidationPlanID != r.PlanID || r.BaselineChecks[0].CandidateSnapshotID == r.Checks[0].CandidateSnapshotID {
		t.Fatal(r)
	}
	call(1, "v1", "v2", "--approve", "--strict")
	if r := call(1, "v1", "v2", "--approve", "--contract", "lock.json"); r.Verdict != "violated" || r.Deltas[0].Kind != "contract_violation" {
		t.Fatal(r.Text())
	}
	if r := call(0, "v1", "v2", "--approve", "--contract", "approved.json", "--strict"); !r.Passed || r.Deltas[0].Kind != "accepted" {
		t.Fatal(r.Text())
	}
	if r := call(1, "v1", "v2", "--approve", "--contract", "missing.json", "--strict"); r.Verdict != "unknown" {
		t.Fatal(r.Text())
	}
	if r := call(1, "v1", "v3", "--approve"); r.Verdict != "violated" || r.Deltas[0].Kind != "added" || r.Deltas[1].Kind != "regression" {
		t.Fatal(r)
	}
	if r := call(1, "v1", "v4", "--approve", "--strict"); r.Verdict != "unknown" || !strings.Contains(r.Text(), "runner changed") {
		t.Fatal(r)
	}
	if _, err := os.Stat(filepath.Join(dir, "generated")); !os.IsNotExist(err) || status != git("status", "--porcelain") || strings.Count(git("worktree", "list", "--porcelain"), "worktree ") != 1 {
		t.Fatal("checkout or worktrees changed")
	}
}

func TestBehaviorUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"bad"}, {"diff", "HEAD"}, {"diff", "A", "B", "--deep", "--contract", "a"}, {"diff", "A", "B", "--timeout=0s"}, {"capture", "-"}} {
		var out, diag bytes.Buffer
		if code := Run(args, strings.NewReader("{}"), &out, &diag); code != 2 || diag.Len() == 0 {
			t.Fatal(args, code)
		}
	}
}
