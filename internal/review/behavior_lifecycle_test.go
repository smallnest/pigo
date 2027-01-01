package review

import (
	"strings"
	"testing"
)

func TestBehaviorLifecycleEnforcement(t *testing.T) {
	needTools(t, "sh")
	dir := initGateTestRepo(t, map[string]string{".pigo/verify.toml": `version=1
[[checks]]
name="pay"
report="json"
command=["sh","check.sh"]`, "check.sh": `echo '{"tests":[{"name":"refund","status":"passed","observations":["two"]}]}'`})
	c, err := ReadBehaviorContract(strings.NewReader(`{"version":1,"observations":[{"check":"project/pay","case":"refund","expected":["one"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	id := c.Inventory().Entries[0].ID
	deprecated, err := EditBehaviorContract(c, nil, "deprecate", id, "new protocol", "")
	if err != nil {
		t.Fatal(err)
	}
	retired, err := EditBehaviorContract(deprecated, nil, "retire", id, "migrated", "")
	if err != nil {
		t.Fatal(err)
	}
	opts := BehaviorOptions{Cwd: dir, Base: "HEAD", Target: "HEAD", Approve: true, Contract: deprecated}
	r, err := DiffBehavior(t.Context(), opts)
	if err != nil || len(r.Deprecated) != 1 || r.Verdict != "violated" || len(r.Checks) != 1 {
		t.Fatal(r, err)
	}
	opts.Contract = retired
	r, err = DiffBehavior(t.Context(), opts)
	if err != nil || len(r.Retired) != 1 || r.Verdict != "unknown" || len(r.Checks) > 0 {
		t.Fatal(r, err)
	}
	if len(c.History) > 0 || len(deprecated.History) != 1 {
		t.Fatal("changed source contract")
	}
	retired.History[1].ID = "bad"
	if retired.validate() == nil {
		t.Error("accepted orphan event")
	}
}
