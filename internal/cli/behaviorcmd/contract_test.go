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

func behaviorCLI(t *testing.T, code int, args ...string) string {
	t.Helper()
	var out, diag bytes.Buffer
	if got := Run(args, strings.NewReader(""), &out, &diag); got != code {
		t.Fatalf("%v: want %d, got %d: %s %s", args, code, got, &out, &diag)
	}
	if code == 2 && diag.Len() == 0 && out.Len() == 0 {
		t.Fatalf("missing error: %v", args)
	}
	return out.String()
}
func TestBehaviorContractCLI(t *testing.T) {
	root := t.TempDir()
	file := func(name string) string { return filepath.Join(root, name+".json") }
	write := func(name, data string) {
		if err := os.WriteFile(file(name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("old", `{"version":1,"cases":[{"path":"price.py","function":"price","args":[1],"expected":1}]}`)
	write("draft", `{"version":1,"cases":[{"path":"price.py","function":"price","args":[2],"expected":2}]}`)
	write("changed", `{"version":1,"cases":[{"path":"price.py","function":"price","args":[1],"expected":2}]}`)
	run := func(code int, args ...string) string {
		t.Helper()
		return behaviorCLI(t, code, append([]string{"contract"}, args...)...)
	}
	run(0, "evolve", file("old"), file("draft"), "--reason", "expand", "--out", file("new"))
	run(2, "evolve", file("old"), file("draft"), "--reason", "expand", "--out", file("new"))
	if got := run(0, "diff", file("old"), file("new")); !strings.Contains(got, "added") {
		t.Fatal(got)
	}
	var inv review.ContractInventory
	if err := json.Unmarshal([]byte(run(0, "list", file("new"), "--json")), &inv); err != nil || len(inv.Entries) != 2 || inv.Revision != 2 {
		t.Fatal(err, inv)
	}
	id, next := inv.Entries[0].ID, inv.Entries[1].ID
	run(2, "retire", file("new"), id, "--reason", "skip")
	run(2, "deprecate", file("new"), id)
	run(2, "deprecate", file("new"), id, "--reason", "upgrade", "--replacement", id)
	run(0, "deprecate", file("new"), id, "--reason", "upgrade", "--replacement", next, "--out", file("depr"))
	run(0, "diff", file("new"), file("depr"))
	run(0, "retire", file("depr"), id, "--reason", "migrated", "--out", file("retired"))
	run(2, "evolve", file("retired"), file("changed"), "--reason", "restore")
	if got := run(1, "diff", file("depr"), file("retired"), "--json"); !strings.Contains(got, "retired") {
		t.Fatal(got)
	}
	if got := run(1, "diff", file("retired"), file("old")); !strings.Contains(got, "history_rewritten") || !strings.Contains(got, "removed") {
		t.Fatal(got)
	}
	if got := run(0, "list", file("retired")); !strings.Contains(got, "migrated") || !strings.Contains(got, "Revision 4") {
		t.Fatal(got)
	}
	write("breaking", run(0, "evolve", file("old"), file("changed"), "--reason", "new rounding"))
	if got := run(1, "diff", file("old"), file("breaking")); !strings.Contains(got, "expectation_changed") || !strings.Contains(got, id) {
		t.Fatal(got)
	}
}

func TestBehaviorBisectShrinkCLI(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip(err)
	}
	t.Setenv("PIGO_HOME", t.TempDir())
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		b, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatal(err, string(b))
		}
		return strings.TrimSpace(string(b))
	}
	write := func(name, data string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.org")
	write("price.py", "def price(x): return 0\n")
	git("add", ".")
	git("commit", "-qm", "base")
	git("tag", "v1")
	write("price.py", "def price(x): return int(x >= 2)\n")
	git("commit", "-qam", "regression")
	bad := git("rev-parse", "HEAD")
	git("commit", "--allow-empty", "-qm", "docs")
	write("cases.json", `{"version":1,"cases":[{"path":"price.py","function":"price","args":[8],"expected":0}]}`)
	original, err := loadContract(filepath.Join(root, "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"bisect", "v1", "HEAD", "-C", root, "--contract", "cases.json", "--rule", original.Inventory().Entries[0].ID, "--shrink", "--out", "small.json", "--json"}
	behaviorCLI(t, 2, args...)
	var r review.BisectReport
	if err := json.Unmarshal([]byte(behaviorCLI(t, 1, append(args, "--approve")...)), &r); err != nil || r.FirstBad != bad || len(r.Hunks) != 1 || r.Hunks[0].Path != "price.py" || r.Hunks[0].NewStart != 1 || r.Reproducer == nil {
		t.Fatal(err, r)
	}
	small, err := loadContract(filepath.Join(root, "small.json"))
	if err != nil || small.Cases[0].Args[0] != json.Number("2") {
		t.Fatal(err, small)
	}
	behaviorCLI(t, 1, "diff", "v1", "HEAD", "-C", root, "--approve", "--contract", "small.json")
	behaviorCLI(t, 2, "shrink", "v1", "HEAD", "-C", root, "--approve")
	if git("status", "--porcelain", "--untracked-files=no") != "" || strings.Count(git("worktree", "list"), "\n") != 0 {
		t.Fatal("worktree changed")
	}
}
