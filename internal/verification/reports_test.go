package verification

import "testing"

func TestVerifyReportFormats(t *testing.T) {
	for _, tc := range []struct {
		format, body string
		exit         int
		want         Status
	}{
		{"tap", "TAP version 13\n1..1\nok 1 - works", 0, StatusPassed},
		{"tap", "ok", 0, StatusInconclusive},
		{"tap", "1..2\nok 1 - works", 0, StatusInconclusive},
		{"tap", "ok 1 - skipped # SKIP unavailable", 0, StatusInconclusive},
		{"tap", "not ok 1 - broken", 0, StatusFailed},
		{"tap", "ok 1 - works", 1, StatusFailed},
		{"tap", "ok 1 - works\nBail out!", 0, StatusInconclusive},
		{"json", `{"tests":[{"name":"x","status":"failed"}],"verdict":"satisfied"}`, 0, StatusFailed},
		{"json", `{"tests":[{"name":"x","status":"passed"},{"name":"x","status":"passed"}]}`, 0, StatusInconclusive},
		{"json", `{"tests":[{"name":"x","status":"unknown"}]}`, 0, StatusInconclusive},
		{"json", `{"tests":[]}`, 0, StatusInconclusive},
		{"json", "oops", 0, StatusInconclusive},
		{"junit", `<testsuites><testsuite><testcase name="x"/></testsuite></testsuites>`, 0, StatusPassed},
		{"junit", `<testsuite><testcase name="x"><error/></testcase></testsuite>`, 0, StatusFailed},
		{"junit", `<testsuite><testcase name="x"><skipped/></testcase></testsuite>`, 0, StatusInconclusive},
	} {
		ev := Evidence{Status: StatusPassed, ExitCode: tc.exit}
		classifyReport(&ev, Criterion{ID: "check", Report: tc.format}, []byte(tc.body))
		if ev.Status != tc.want {
			t.Errorf("%s %s -> %+v", tc.format, tc.body, ev)
		}
	}
}
