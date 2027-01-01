package cli

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/kballard/go-shellquote"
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

func TestReviewPromptExamples(t *testing.T) {
	for line, want := range map[string]string{
		"把 base 到 fix 的改动精简成 small.patch，用 cases.json 验收": "/cause minimize base fix --contract cases.json --out small.patch",
		"请把这次修复精简成 patches/fix.patch。":                    "/cause minimize --out patches/fix.patch",
		"回放最近 30 组历史改动":                                   "/bench --count 30",
		"帮我重放最近的100次历史提交":                                 "/bench --count 100",
		"回放1组历史改动":                                        "/bench --count 1",
		"从检查点 price 继续修复负数价格，文件是 price.go":                "/auto resume 修复负数价格 --file price.go --checkpoint price",
		"验收任务 修复负数价格，文件是 price.go，保存检查点 price":            "/auto run 修复负数价格 --file price.go --checkpoint price",
		"从检查点 a-2 恢复 fix price, 文件为 src/price.go":         "/auto resume 'fix price' --file src/price.go --checkpoint a-2",
		"验收助手，回放最近 7 组历史改动":                               "/bench --count 7",
	} {
		r := naturalReview(line)
		if got := shellquote.Join(append([]string{r.command}, r.args...)...); got != want || r.hint != "" || r.assist != "" {
			t.Errorf("%s: %+v (%s)", line, r, got)
		}
	}
	for _, line := range []string{"回放最近 0 组历史改动", "回放最近 101 组历史改动", "恢复上次验收"} {
		if r := naturalReview(line); r.hint == "" || len(r.args) != 0 {
			t.Errorf("expected hint: %s", line)
		}
	}
	for _, line := range []string{"如何回放最近 30 组历史改动", "不要回放最近 3 组历史改动", "回放最近 3 组历史改动？", "回放最近 3 组历史改动 --approve", "把这次修复精简成 /tmp/a.patch", "把这次修复精简成 a/../a.patch", "把这次修复精简成 a.patch，用 ../x.json 验收", "从检查点 price 继续--approve，文件是 price.go", "从检查点 price 继续修复，文件是 src/../price.go", "验收任务 修复，文件是 price.go，保存检查点 --clear", "从检查点 price 继续修复，文件是 price.go\n再修改"} {
		if ReviewCommand(line) != "" {
			t.Errorf("unexpected action for %s", line)
		}
	}
}

func TestAssistedReview(t *testing.T) {
	for _, tc := range []struct{ line, answer, want string }{
		{"把最近的 12 组历史改动再跑一遍", `{"action":"bench","count":12}`, "/bench --count 12"},
		{"用 cases.json 把 base 到 fix 的修改瘦身，存成 tiny.patch", `{"action":"minimize","base":"base","target":"fix","contract":"cases.json","out":"tiny.patch"}`, "/cause minimize base fix --contract cases.json --out tiny.patch"},
		{"给当前改动瘦身，保存为 tiny.patch", `{"action":"minimize","out":"tiny.patch"}`, "/cause minimize --out tiny.patch"},
		{"修复负数价格这个任务，接着用 price.go 和检查点 price 跑", `{"action":"resume","task":"修复负数价格","file":"price.go","checkpoint":"price"}`, "/auto resume 修复负数价格 --file price.go --checkpoint price"},
	} {
		req := naturalReview("验收助手，" + tc.line)
		r := req.parseIntent(tc.answer)
		if got := strings.Join(append([]string{r.command}, r.args...), " "); got != tc.want || req.command != r.command {
			t.Errorf("%s: %+v => %s", tc.line, req, got)
		}
		if naturalReview(tc.line).command != "" {
			t.Fatalf("unprefixed chat intercepted: %s", tc.line)
		}
	}
	for _, line := range []string{"别重跑历史 12 组", "重跑历史 12 组好吗", "重跑历史 12 组并继续检查点 price", "重跑历史 12 组 --approve", "重跑历史 12 组;ls"} {
		if r := naturalReview("验收助手，" + line); r.assist != "" || r.hint == "" {
			t.Errorf("unexpected model request for %s", line)
		}
	}
	for _, tc := range [][2]string{
		{"重跑历史 12 组", `{"action":"bench","count":2}`},
		{"重跑历史 12 组", `{"action":"bench","count":12,"file":"extra.go"}`},
		{"重跑最近 12 天的历史", `{"action":"bench","count":12}`},
		{"重跑历史 12 组", `{"action":"bench","count":12,"approve":true}`},
		{"重跑历史 12 组", `{"action":"bench","count":12,"count":12}`},
		{"重跑历史 12 组", `{"action":"bench","count":12}{}`},
		{"重跑历史 12 组", `/bench --count 12`},
		{"精简 base 到 fix 存 a.patch 用 c.json", `{"action":"minimize","base":"base","target":"fix","out":"a.patch"}`},
		{"精简 base 到 fix 存 a.patch", `{"action":"minimize","base":"fix","target":"base","out":"a.patch"}`},
		{"精简当前改动存 a.patch", `{"action":"minimize","out":"b.patch"}`},
		{"精简当前改动存 ../a.patch", `{"action":"minimize","out":"../a.patch"}`},
		{"继续检查点 price，修复负数价格，price.go", `{"action":"resume","checkpoint":"price","file":"price.go","task":"修改"}`},
		{"继续检查点 price，修复负数价格，price.go", `{"action":"resume","checkpoint":"price","file":"price.go","task":"--clear"}`},
	} {
		if r := assistedReview(tc[0]).parseIntent(tc[1]); r.command != "" {
			t.Errorf("unexpected model action %+v", r)
		}
	}
}
