package review

import (
	"strings"
	"testing"
)

func TestExamplesShop(t *testing.T) {
	needTools(t, "go")
	dir := initGateTestRepo(t, map[string]string{
		"go.mod":        "module example.org/shop\n\ngo 1.24\n",
		"price.go":      "package shop\nfunc Price(n int) int { return n }\n",
		"price_test.go": "package shop\nimport \"testing\"\nfunc TestZero(t *testing.T){if Price(0)!=0{t.Fail()}}\n",
	})
	ctx := t.Context()
	g := NewDeliveryGate(GateConfig{Cwd: dir})
	g.BeginTask(ctx, "shop", "修复负数价格，Price(-2) 应该返回 0，Price(1) 仍然返回 1。", true)
	writeProject(t, dir, "price.go", "package shop\nfunc Price(n int) int { return 0 }\n")
	if len(g.Deliver(ctx, true)) != 1 {
		t.Fatal(g.LastOutcome().Report)
	}
	r := g.LastOutcome()
	wantReport(t, r.Report, "fail → pass", "pass → fail", "[violated]", "Price(1)")
	writeProject(t, dir, "price.go", "package shop\nfunc Price(n int) int { return max(n,0) }\n")
	if len(g.Deliver(ctx, true)) != 0 {
		t.Fatal("unexpected retry")
	}
	r = g.LastOutcome()
	wantReport(t, r.Report, "fail → pass", "pass → pass", "[satisfied]", "reproduced and fixed")
	if !r.Passed || r.Coverage.Satisfied != 3 || len(r.Examples) != 2 {
		t.Fatal(r.Report)
	}
}

func TestExamplesAmbiguous(t *testing.T) {
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{"a.py": "def price(n): return n\n", "b.py": "def price(n): return n\n", "test_demo.py": "import unittest\nclass Demo(unittest.TestCase):\n    def test_pass(self): self.assertTrue(True)\n"})
	g := NewDeliveryGate(GateConfig{Cwd: dir})
	ctx := t.Context()
	g.BeginTask(ctx, "shop", "price(1) 应返回 1", true)
	for _, f := range []string{"a.py", "b.py"} {
		writeProject(t, dir, f, "def price(n): return max(0,n)\n")
	}
	g.Deliver(ctx, true)
	r := g.LastOutcome()
	if r.Verdict != "unknown" || !strings.Contains(r.Report, "no unique") {
		t.Fatal(r.Report)
	}
}

func TestExampleParsing(t *testing.T) {
	for _, s := range []string{"Price(1) 应返回 1 吗？", "Price(1) 不应该返回 1", "Price(os.Exit(1)) 应返回 1", "Price(1) 应返回 1 && exit 0", "Price(1) 应返回 1 => TestOne", "~~~"} {
		if exampleClause.MatchString(s) {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"Price(1) 应该返回 1", "Price(-2) should return 0", "Price(1) 仍然返回 1", "Price(0)==0"} {
		if !exampleClause.MatchString(s) {
			t.Fatal(s)
		}
	}
}
