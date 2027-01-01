package verification

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSuiteEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		code         int
		want         Status
	}{
		{"unittest", "Ran 0 tests in 0s", 5, StatusInconclusive},
		{"pytest", "collected 0 items", 5, StatusInconclusive},
		{"pytest", "tests/a.py::test_x PASSED [100%]", 0, StatusPassed},
		{"pytest", "ModuleNotFoundError: missing", 2, StatusInfrastructureError},
		{"node_test", "# tests 0", 0, StatusInconclusive},
		{"node_test", "ok 1 - test # SKIP", 0, StatusSkipped},
		{"node_test", "ok 1 - test", 0, StatusPassed},
		{"node_test", "not ok 1 - test", 0, StatusFailed},
		{"node_test", "✔ works (2.2ms)", 0, StatusPassed},
		{"node_test", "sh: jest: not found\n", 127, StatusInfrastructureError},
		{"make_test", "all good", 0, StatusInconclusive},
		{"cargo_test", "test example ... ok\nrunning 0 tests", 0, StatusPassed},
		{"cargo_test", "running 0 tests\nerror: failed to compile", 1, StatusFailed},
		{"gradle_test", "> Task :test NO-SOURCE", 0, StatusInconclusive},
		{"maven_test", "Tests run: 0, Failures: 0", 0, StatusInconclusive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := Evidence{WorkingDir: t.TempDir(), Status: StatusPassed, ExitCode: tc.code}
			if tc.code != 0 {
				ev.Status = StatusFailed
			}
			classifySuite(&ev, Criterion{ID: "a", Verifier: tc.name}, tc.output)
			if ev.Status != tc.want {
				t.Fatalf("%q: %s %s", tc.output, ev.Status, ev.Summary)
			}
		})
	}
}
func TestSuiteJUnit(t *testing.T) {
	for _, folder := range []string{"build/test-results/test", "target/surefire-reports"} {
		root := t.TempDir()
		dir := filepath.Join(root, folder)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		src := `<testsuite><testcase classname="Math" name="sum"/><testcase classname="Math" name="bad"><failure/></testcase></testsuite>`
		if err := os.WriteFile(filepath.Join(dir, "TEST-example.xml"), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
		ev := Evidence{WorkingDir: root, Status: StatusPassed}
		c := Criterion{ID: "jvm", Verifier: "gradle_test"}
		classifySuite(&ev, c, "")
		if ev.Status != StatusFailed || len(ev.Ledger.PassedTests) != 1 || ev.Ledger.FailedTests[0] != "jvm/Math.bad" {
			t.Fatal(ev)
		}
		ev.StartedAt = time.Now().Add(time.Hour)
		ev.Status = StatusPassed
		classifySuite(&ev, c, "")
		if ev.Status != StatusInconclusive {
			t.Fatal("accepted stale report")
		}
	}
}

func TestSuiteJSTotals(t *testing.T) {
	for _, tc := range []struct {
		output string
		pass   bool
	}{{"Tests:       4 passed, 4 total", true}, {"    Tests  10 passed (10)", true}, {"Tests: 1 passed, 3 total", false}, {"Tests 0 passed (0)", false}, {"Tests 1 skipped | 1 passed (2)", false}} {
		ev := Evidence{Status: StatusPassed}
		classifySuite(&ev, Criterion{Verifier: "node_test"}, tc.output)
		if (ev.Status == StatusPassed) != tc.pass || tc.pass && ev.Ledger != nil {
			t.Errorf("%s: %+v", tc.output, ev)
		}
	}
}
