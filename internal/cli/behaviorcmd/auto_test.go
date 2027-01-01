package behaviorcmd

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAutoCLI(t *testing.T) {
	if _, e := exec.LookPath("python3"); e != nil {
		t.Skip(e)
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if data, e := cmd.CombinedOutput(); e != nil {
			t.Fatal(e, string(data))
		}
	}
	write := func(file, data string) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	git("init", "-q")
	write("logic.py", "n=0\nextra=0\n")
	write("test_logic.py", "import unittest,logic\nclass Test(unittest.TestCase):\n    def test_n(self): self.assertEqual(logic.n,1)\n")
	git("add", ".")
	git("-c", "user.name=test", "-c", "user.email=a@example.org", "commit", "-qm", "base")
	write("logic.py", "n=1\nextra=1\n")
	call := func(want int, args ...string) string {
		t.Helper()
		var out, diag bytes.Buffer
		if got := RunAuto(append(args, "-C", dir), &out, &diag); got != want {
			t.Fatalf("%v: %d %s %s", args, got, &out, &diag)
		}
		return out.String()
	}
	if !strings.Contains(call(0, "plan", "--task", "退款", "--json"), `"risk":"high"`) {
		t.Fatal("plan")
	}
	args := []string{"--task", "fix n", "--file", "logic.py", "--granularity", "line", "--approve", "--checkpoint", "sample"}
	call(0, append([]string{"run", "--out", "fix.patch", "--report", "result.json"}, args...)...)
	if !strings.Contains(call(0, append([]string{"resume"}, args...)...), "resume_subset") {
		t.Fatal("resume")
	}
	patch, e := os.ReadFile(filepath.Join(dir, "fix.patch"))
	if e != nil || bytes.Contains(patch, []byte("+extra=1")) {
		t.Fatal(e, string(patch))
	}
	if !strings.Contains(call(0, "history"), "1 project outcomes") {
		t.Fatal("history")
	}
	call(0, "history", "--clear")
	if strings.TrimSpace(call(0, "history", "--json")) != "[]" {
		t.Fatal("clear")
	}
	call(2, "run", "--task", "fix n", "--approve", "--agent", "fake", "--file", "logic.py")
	call(2, "resume", "--task", "fix n", "--approve", "--checkpoint", "../oops")
	call(2, "run", "--task", "noop", "--approve", "--max-runs", "-1")
	if got := RunBench([]string{"--count", "0", "--approve", "-C", dir}, &bytes.Buffer{}, &bytes.Buffer{}); got != 2 {
		t.Fatal(got)
	}
}
