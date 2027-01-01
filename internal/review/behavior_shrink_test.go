package review

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBehaviorShrink(t *testing.T) {
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{"price.py": "def cost(n, text, flag): return 1\n"})
	writeProject(t, dir, "price.py", "def cost(n, text, flag):\n    if n == 0: raise ValueError()\n    return 2 if n <= -3 and '折' in text else 1\n")
	historyGit(t, dir, "commit", "-qam", "boundary")
	contract, err := ReadBehaviorContract(strings.NewReader(`{"version":1,"cases":[{"path":"price.py","function":"cost","args":[-14,"abc折扣",true],"expected":1}]}`))
	if err != nil {
		t.Fatal(err)
	}
	opts := BehaviorOptions{Cwd: dir, Base: "HEAD^", Target: "HEAD", Contract: contract}
	r, err := ShrinkBehavior(t.Context(), opts, 40)
	if err != nil {
		t.Fatal(err)
	}
	if r.Minimized == nil || r.Inconclusive == 0 || r.Evidence.Verdict != "violated" || r.BudgetExhausted {
		t.Fatal(r)
	}
	args, _ := json.Marshal(r.Minimized.Cases[0].Args)
	if string(args) != `[-3,"折",false]` || contract.Cases[0].Args[1] != "abc折扣" {
		t.Fatal(r.Text())
	}
	r, err = ShrinkBehavior(t.Context(), opts, 2)
	if err != nil || r.Runs != 2 || !r.BudgetExhausted || r.Minimized == nil {
		t.Fatal(r, err)
	}
	opts.Base = "HEAD"
	r, err = ShrinkBehavior(t.Context(), opts, 4)
	if err != nil || r.Minimized != nil || r.Verdict != "unknown" {
		t.Fatal(r, err)
	}
}
