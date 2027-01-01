package review

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/workspace"
)

const proposeZero = `{"risks":["check the endpoint"],"cases":[{"target":"t1","args":[0],"expected":0}]}`

func TestIndependentProbeRunners(t *testing.T) {
	for _, tc := range []struct{ tool, path, base, after string }{
		{"go", "value.go", "package v\nfunc value(x int) int {return x}", "package v\nfunc value(x int) int {return x+1}"},
		{"node", "value.mjs", "export function value(x) {return x}", "export function value(x) {return x+1}"},
		{"node", "value.mts", "export function value(x: number) {return x}", "export function value(x: number) {return x+1}"},
		{"node", "value.cjs", "exports.value = (x) => x", "exports.value = (x) => x+1"},
		{"python3", "value.py", "def value(x): return x", "def value(x): return x+1"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			needTools(t, tc.tool)
			if tc.path == "value.mts" {
				if err := exec.Command("node", "-e", "if (!process.features.typescript) process.exit(1)").Run(); err != nil {
					t.Skip("Node lacks built-in TypeScript support")
				}
			}
			dir := initGateTestRepo(t, map[string]string{"sub/" + tc.path: tc.base, "sub/go.mod": "module example.org/v\n\ngo 1.24\n"})
			ctx := t.Context()
			base, err := workspace.CaptureBaseline(ctx, dir, workspace.BaselineOptions{})
			if err != nil {
				t.Fatal(err)
			}
			writeProject(t, dir, "sub/"+tc.path, tc.after)
			current, err := workspace.CaptureBaseline(ctx, dir, workspace.BaselineOptions{})
			if err != nil {
				t.Fatal(err)
			}
			targets := probeTargets(tc.path, []byte(tc.after))
			if len(targets) != 1 {
				t.Fatal(targets)
			}
			var plan reviewPlan
			if !plan.parse(proposeZero, map[string]probeTarget{"t1": targets[0]}) {
				t.Fatal("bad proposal")
			}
			r := plan.execute(ctx, "sub", base, current)
			if got := r.Cases[0]; got.Verdict != "violated" || len(got.Evidence) != 2 || got.Evidence[1].CandidateSnapshotID != current.ID {
				b, _ := json.Marshal(r)
				t.Fatal(string(b))
			}
			if exists(dir, "sub/"+plan.probes[0].name) {
				t.Error("test leaked")
			}
		})
	}
}

func TestIndependentReviewerRetry(t *testing.T) {
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{"value.py": "def value(x): return x\n", "test_value.py": "import unittest, value\nclass TestValue(unittest.TestCase):\n    def test_one(self): self.assertEqual(value.value(1),1)\n"})
	calls, charged := 0, 0
	ctx := t.Context()
	reviewer := func(ctx context.Context, request string, limit int) (ReviewAnswer, error) {
		calls++
		wantReport(t, request, "handle edge cases", "test_one", "value.py", "t1")
		if strings.Contains(request, "sk-private123456") || limit != 500 {
			t.Fatal(request, limit)
		}
		return ReviewAnswer{Model: "stub", OutputTokens: 35, Text: proposeZero}, nil
	}
	g := NewDeliveryGate(GateConfig{Cwd: dir, Level: "thorough", Reviewer: reviewer})
	g.BeginTask(ctx, "s", "handle edge cases sk-private123456", true)
	g.TrackReviewUsage(500, func(tokens int) { charged += tokens })
	writeProject(t, dir, "value.py", "def value(x): return x or 1\n")
	msgs := g.Deliver(ctx, true)
	if len(msgs) != 1 {
		t.Fatal(g.LastOutcome().Report)
	}
	prompt := agentcore.ContentToText(msgs[0].(agentcore.UserMessage).Content)
	wantReport(t, prompt, "value(0)", "pass → fail")
	if strings.Contains(prompt, "check the endpoint") || len(g.Deliver(ctx, true)) != 0 {
		t.Fatal(prompt)
	}
	writeProject(t, dir, "value.py", "def value(x): return x+0\n")
	if len(g.Deliver(ctx, true)) > 0 || calls != 1 || charged != 35 {
		t.Fatal(calls, charged)
	}
	wantReport(t, g.Verify(ctx, "s", "/verify --last", false, true), "[satisfied]", "pass → pass", "Advisory")
	writeProject(t, dir, "value.py", "def value(x): return 1//x\n")
	if len(g.Deliver(ctx, true)) != 0 || g.LastOutcome().Verdict != "unknown" {
		t.Fatal(g.LastOutcome().Report)
	}
}

func TestIndependentReviewerIsolation(t *testing.T) {
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{"value.py": "x=1\n", "test_value.py": pythonTest})
	ctx := t.Context()
	calls := 0
	reviewer := func(ctx context.Context, request string, limit int) (ReviewAnswer, error) {
		calls++
		return ReviewAnswer{}, errors.New("do not leak")
	}
	g := NewDeliveryGate(GateConfig{Cwd: dir, Reviewer: reviewer})
	g.BeginTask(ctx, "s", "update x", true)
	writeProject(t, dir, "value.py", "x=2\n")
	g.Deliver(ctx, true)
	if !g.LastOutcome().Passed || calls != 0 {
		t.Fatal(g.LastSummary())
	}
	g.VerifyWithReviewer(ctx, "s", "/verify --deep", false, false, reviewer)
	g.VerifyWithReviewer(ctx, "s", "/verify --deep", true, true, reviewer)
	if calls != 0 {
		t.Fatal("permission bypass")
	}
	report := g.VerifyWithReviewer(ctx, "s", "/verify --deep", true, false, reviewer)
	wantReport(t, report, "[unknown]", "review unavailable", "unittest passed")
	if strings.Contains(report, "do not leak") || calls != 1 {
		t.Fatal(report)
	}
	writeProject(t, dir, "value.py", "x=3\n")
	report = g.VerifyWithReviewer(ctx, "s", "/verify --deep", true, false, reviewer)
	wantReport(t, report, "[violated]", "unittest failed", "review unavailable")
}

func TestIndependentRejectUnsafe(t *testing.T) {
	targets := map[string]probeTarget{"t1": {path: "value.py", function: "value"}}
	for _, s := range []string{"null", "{}", proposeZero + "{}", strings.Replace(proposeZero, "t1", "../../evil", 1), strings.Replace(proposeZero, "[0]", "[{}]", 1), strings.Replace(proposeZero, "[0]", "[1.0]", 1), strings.Replace(proposeZero, "[0]", "[null]", 1), strings.Replace(proposeZero, `"expected":0`, `"expected":0,"command":"sh"`, 1)} {
		var p reviewPlan
		if p.parse(s, targets) {
			t.Fatal(s)
		}
	}
	var p reviewPlan
	if !p.parse(proposeZero, targets) {
		t.Fatal("valid case rejected")
	}
	dir := t.TempDir()
	writeProject(t, dir, "value.py", "def value(x): return x")
	test := p.probes[0]
	writeProject(t, dir, test.name, "existing")
	if test.install(dir) == nil {
		t.Fatal("overwritten")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, test.name)); string(b) != "existing" {
		t.Fatal(string(b))
	}
	var ps workspace.PatchSet
	for _, path := range []string{"other/src.py", "sub/.env", "sub/.hidden/key.go", "sub/credentials.py", "sub/vendor/a.go", "sub/test_value.py", "sub/node_modules/name/x.js"} {
		ps.Changes = append(ps.Changes, workspace.FileChange{Path: path, Kind: workspace.ChangeAdd, AfterKind: workspace.KindFile, AfterBytes: []byte("private")})
	}
	if files, _ := reviewChanges("sub", &ps); len(files) != 0 {
		t.Fatal(files)
	}
}

func TestIndependentReviewUnknown(t *testing.T) {
	needTools(t, "python3")
	dir := initGateTestRepo(t, map[string]string{"value.py": "x=2\ndef value(n): return n+1\n", "test_value.py": pythonTest})
	writeProject(t, dir, "value.py", "x=2\ndef value(n): return n+2\n")
	reviewer := func(context.Context, string, int) (ReviewAnswer, error) { return ReviewAnswer{Text: proposeZero}, nil }
	r := VerifyWorkspace(t.Context(), VerifyOptions{Cwd: dir, Deep: true, Reviewer: reviewer, Requirements: []string{"basic => test_value"}})
	wantReport(t, r.Report, "fail → fail [unknown]", "coverage 1/1")
	if r.Passed || r.Verdict != "unknown" || r.Coverage.Total != 1 || r.Coverage.Satisfied != 1 || len(r.Independent.Cases) != 1 {
		t.Fatal(r.Report)
	}
}
