package behaviorcmd

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCauseCLI(t *testing.T) {
	for _, tool := range []string{"git", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	root := t.TempDir()
	api := filepath.Join(root, "api")
	if err := os.Mkdir(api, 0755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		b, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatal(string(b), e)
		}
		return string(b)
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(api, name), []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("price.py", "def price(n): return n\nunused = 0\n")
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=t@example.org", "commit", "-qm", "base")
	write("price.py", "def price(n): return max(0,n)\nunused = 1\n")
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=t@example.org", "commit", "-qm", "fix")
	write("cases.json", `{"version":1,"cases":[{"path":"price.py","function":"price","args":[-2],"expected":0}]}`)
	git("tag", "previous-fix")
	git("checkout", "--detach", "HEAD^")
	call := func(want int, input string, args ...string) string {
		t.Helper()
		var out, diag bytes.Buffer
		code := RunCause(args, strings.NewReader(input), &out, &diag)
		if code != want {
			t.Fatalf("%v: got %d want %d: %s %s", args, code, want, &out, &diag)
		}
		return out.String()
	}
	args := []string{"minimize", "HEAD", "previous-fix", "-C", api, "--approve", "--granularity", "line", "--contract", "cases.json", "--out", "repair.patch", "--json"}
	data := call(0, "", append(args, "--report", "result.json")...)
	if !strings.Contains(data, `"verdict":"minimal"`) || strings.Contains(data, "unused = 1") {
		t.Fatal(data)
	}
	git("apply", "--check", "api/repair.patch")
	fromFile := call(0, "", "explain", filepath.Join(api, "result.json"))
	if fromFile != call(0, data, "explain", "-") || !strings.Contains(fromFile, "removed [2]") {
		t.Fatal(fromFile)
	}
	call(2, strings.Replace(data, `"kept":[1]`, `"kept":[2]`, 1), "explain")
	call(2, strings.Replace(data, `"validation_plan_id":"`, `"validation_plan_id":"wrong-`, 1), "explain")
	call(2, "", args...)
	call(2, "", "minimize", "--max-runs", "0")
	call(2, "", "analyze", "--out", "patch")
	call(2, "", "analyze", "--approve", "-C", api, "--file", "../outside.py")
	call(1, "", "analyze", "HEAD", "previous-fix", "--approve", "-C", api)
	git("apply", "api/repair.patch")
	result, err := os.ReadFile(filepath.Join(api, "price.py"))
	if err != nil || string(result) != "def price(n): return max(0,n)\nunused = 0\n" {
		t.Fatal(string(result), err)
	}
}
