package cli

import (
	"os/exec"
	"strings"
	"testing"
)

func TestNaturalReview(t *testing.T) {
	for text, want := range map[string]string{
		"帮我验收刚才的改动":                    "/verify",
		"查看上次验收报告":                     "/verify --last",
		"请对比修改前后的测试结果。":                "/verify --diff",
		"比较 main 和 feature/shop 这两个分支": "/behavior diff main feature/shop",
		"以 base 为基准，比较 fix 和 free，用 cases.json 验收，挑出更好的实现": "/behavior compete base fix free --contract cases.json",
		"查看验收历史": "/auto history",
	} {
		r := naturalReview(text)
		if got := strings.Join(append([]string{r.command}, r.args...), " "); got != want {
			t.Errorf("%s: %s", text, got)
		}
	}
	for _, text := range []string{"帮我比较 Go 和 Python", "比较 fix 和 free 这两个分支好吗？", "怎么验收刚才的改动", "别验收刚才的改动", "解释一下‘查看验收历史’", "比较 --approve 和 fix，挑出更好的实现", "比较 a 和 b，挑出更好的实现 --out file", "验收刚才的改动\n再改代码", "/autopilot", "/verifyfoo"} {
		if ReviewCommand(text) != "" {
			t.Errorf("unexpected local action: %s", text)
		}
	}
	if !naturalReview("帮我比较 fix 和 free，挑出更好的实现").inferBase {
		t.Fatal("missing merge base")
	}
	if naturalReview("帮我比较这两个分支，挑出更好的实现").hint == "" {
		t.Fatal("missing refs")
	}
}

func TestReviewCommonAncestor(t *testing.T) {
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(data))
		}
		return strings.TrimSpace(string(data))
	}
	git("init", "-q")
	git("config", "user.email", "test@example.org")
	git("config", "user.name", "Test")
	git("commit", "--allow-empty", "-qm", "base")
	base := git("rev-parse", "HEAD")
	git("tag", "base")
	for _, name := range []string{"fix", "free"} {
		git("checkout", "-qb", name, base)
		git("commit", "--allow-empty", "-qm", name)
	}
	req := naturalReview("帮我比较 fix 和 free，用 cases.json 验收，挑出更好的实现")
	if err := req.resolveBase(t.Context(), dir); err != nil || req.args[1] != base || req.args[2] != git("rev-parse", "fix") || req.args[3] != git("rev-parse", "free") {
		t.Fatal(req, err)
	}
	req = naturalReview("比较 base 和 free，挑出更好的实现")
	if err := req.resolveBase(t.Context(), dir); err == nil {
		t.Fatal("an ancestor cannot compete against itself")
	}
}
