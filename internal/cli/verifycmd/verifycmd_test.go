package verifycmd

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/review"
	"github.com/smallnest/pigo/internal/trust"
)

func TestVerifyCLI(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip(err)
	}
	t.Setenv("PIGO_HOME", t.TempDir())
	t.Setenv("PIGO_PRIVATE_TEST_TOKEN", "secret")
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, b)
		}
	}
	write := func(name, content string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.org")
	const cfg = `version=1
[[checks]]
name="backend"
paths=["api/**/*.demo"]
dir="api"
command=["sh","check.sh","$(exit 9)"]
report="json"
[[checks]]
name="client"
paths=["ui/**"]
command=["sh","ui/run.sh"]
report="tap"
[[checks]]
name="extended"
deep=true
command=["sh","junit.sh"]
report="junit"
`
	write(".pigo/verify.toml", cfg)
	write("api/value.demo", "before")
	write("api/check.sh", `test -z "$PIGO_PRIVATE_TEST_TOKEN" && test "$1" = '$(exit 9)' || exit 1
 echo diagnostics >&2
 touch generated
 echo '{"tests":[{"name":"value","status":"passed"}]}'`)
	write("ui/run.sh", "echo 'ok 1 - works'")
	write("junit.sh", `echo '<testsuite><testcase name="deep"/></testsuite>'`)
	git("add", ".")
	git("commit", "-qm", "base")
	call := func(code int, verdict string, args ...string) review.GateOutcome {
		t.Helper()
		var out, diag bytes.Buffer
		got := Run(append([]string{"-C", root, "--json"}, args...), &out, &diag)
		var r review.GateOutcome
		if err := json.Unmarshal(out.Bytes(), &r); err != nil || got != code || r.Verdict != verdict || r.Version != 1 || strings.Contains(out.String(), "diagnostics") {
			t.Fatalf("%v => %d %v %s %s", args, got, err, &out, &diag)
		}
		return r
	}
	call(2, "unknown")
	r := call(0, "satisfied", "--approve", "--deep")
	if len(r.Checks) != 3 || r.Checks[0].WorkingDir != "api" || r.Checks[0].CandidateSnapshotID != r.Candidate || r.Checks[0].Ledger.PassedTests[0] != "project/backend/value" {
		t.Fatal(r)
	}
	if _, err := os.Stat(filepath.Join(root, "api/generated")); !os.IsNotExist(err) {
		t.Fatal("command ran in checkout")
	}
	mgr, err := trust.NewManager(trust.DefaultPath())
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetDecision(canonical, trust.Trusted); err != nil {
		t.Fatal(err)
	}
	call(2, "unknown") // --approve was temporary
	call(0, "satisfied", "--trust-config")
	write("api/value.demo", "after")
	git("commit", "-qam", "changed")
	r = call(0, "satisfied", "--base", "HEAD~1")
	if len(r.Checks) != 1 || r.Checks[0].CriterionID != "project/backend" {
		t.Fatalf("wrong scope: %+v", r)
	}
	r = call(1, "unknown", "--base", "HEAD~1", "--strict", "--require", "new behavior => fix:value", "--require", "existing => value")
	if r.Coverage == nil || r.Coverage.Covered != 1 || r.Coverage.Unknown != 1 || r.ContractID == "" || len(r.BaselineChecks) != 1 || r.Requirements[0].Before != "pass" {
		t.Fatal(r)
	}
	call(1, "unknown", "--base", "HEAD~1", "--regression", "--strict")
	call(0, "unknown", "--base", "HEAD")
	call(1, "unknown", "--base", "HEAD", "--strict")
	write("ui/untracked.demo", "x")
	r = call(0, "satisfied", "--base", "HEAD")
	if len(r.Checks) != 1 || r.Checks[0].CriterionID != "project/client" {
		t.Fatal(r)
	}
	write("ui/run.sh", "echo 'not ok 1 - broken'")
	git("add", "ui/run.sh")
	call(1, "violated", "--base", "HEAD")
	write("ui/run.sh", "echo '1..0'")
	call(0, "unknown")
	call(1, "unknown", "--strict")
	write(".pigo/verify.toml", cfg+"\n# changed\n")
	call(2, "unknown")
	call(2, "unknown", "--base", "--help")
	write(".pigo/verify.toml", strings.Replace(cfg, "dir=\"api\"", "dir=\"..\"", 1))
	call(2, "unknown", "--approve")
}

func TestVerifyCLIUsage(t *testing.T) {
	for _, args := range [][]string{{"--agent", "reviewer"}, {"--deep", "--agent="}, {"--deep", "--agent", "--strict"}, {"--bad"}, {"--timeout=0s"}, {"--base="}, {"extra"}, {"--help"}} {
		var out, diag bytes.Buffer
		want := 2
		if args[0] == "--help" {
			want = 0
		}
		if got := Run(args, &out, &diag); got != want || diag.Len() == 0 {
			t.Fatalf("%v => %d %s", args, got, &diag)
		}
	}
}
