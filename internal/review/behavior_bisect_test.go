package review

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func historyGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

func TestBehaviorBisectHistory(t *testing.T) {
	needTools(t, "sh")
	dir := initGateTestRepo(t, map[string]string{".pigo/verify.toml": `version=1
[[checks]]
name="demo"
report="json"
command=["sh","check.sh"]`, "check.sh": "cat result\n", "result": `{"tests":[{"name":"refund","status":"passed","observations":["1"]}]}`})
	base := historyGit(t, dir, "rev-parse", "HEAD")
	commit := func(value string) string {
		writeProject(t, dir, "result", `{"tests":[{"name":"refund","status":"passed","observations":["`+value+`"]}]}`)
		historyGit(t, dir, "commit", "-qam", "value "+value)
		return historyGit(t, dir, "rev-parse", "HEAD")
	}
	first := commit("2")
	good := commit("1")
	commit("3")
	commit("4")
	writeProject(t, dir, "result", "dirty")
	c, err := ReadBehaviorContract(strings.NewReader(`{"version":1,"observations":[{"check":"project/demo","case":"refund","expected":["1"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	opts := BehaviorOptions{Cwd: dir, Base: base, Target: "HEAD", Contract: c, Approve: true}
	b, err := BisectBehavior(t.Context(), opts, 10)
	if err != nil || b.FirstBad != first || b.LastGood != base || b.Verdict != "violated" || b.ChangedPaths[0] != "result" {
		t.Fatal(b, err)
	}
	b, err = BisectBehavior(t.Context(), opts, 1)
	if err != nil || b.FirstBad != "" || b.Verdict != "unknown" {
		t.Fatal(b, err)
	}
	opts.Target = good
	b, err = BisectBehavior(t.Context(), opts, 3)
	if err != nil || b.Verdict != "satisfied" {
		t.Fatal(b, err)
	}
	opts.Base, opts.Target = good, base
	if _, err := BisectBehavior(t.Context(), opts, 4); err == nil {
		t.Fatal("accepted reverse history")
	}
	opts.Base = commit("1")
	writeProject(t, dir, "result", "invalid")
	historyGit(t, dir, "commit", "-qam", "unavailable")
	opts.Target = commit("2")
	b, err = BisectBehavior(t.Context(), opts, 10)
	if err != nil || b.Verdict != "unknown" || b.FirstBad != "" || b.FirstKnownBad != opts.Target {
		t.Fatal(b, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := BisectBehavior(ctx, opts, 10); err == nil {
		t.Error("cancel ignored")
	}
	if strings.Count(historyGit(t, dir, "worktree", "list", "--porcelain"), "worktree ") != 1 {
		t.Fatal("worktree leaked")
	}
}
