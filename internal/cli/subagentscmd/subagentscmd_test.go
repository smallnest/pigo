package subagentscmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/subagentstatus"
)

func writeSnapshots(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("PIGO_HOME", home)
	dir := filepath.Join(home, "subagents")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	a := subagentstatus.NewWithOptions(subagentstatus.Options{Path: filepath.Join(dir, "pane-a.json"), Pane: "pane-a", Session: "sess-a", PID: 11})
	a.Start("sub-a", "task", "build parser")
	a.Update("sub-a", "Reading", 10)
	b := subagentstatus.NewWithOptions(subagentstatus.Options{Path: filepath.Join(dir, "pane-b.json"), Pane: "pane-b", Session: "sess-b", PID: 22})
	b.Start("sub-b", "task", "run tests")
	b.Finish("sub-b", false)
	return home
}

func TestRunJSONFiltersByPaneAndEnv(t *testing.T) {
	writeSnapshots(t)
	t.Setenv("HYLA_PANE", "pane-a")

	var out, errOut bytes.Buffer
	if code := Run([]string{"--json"}, &out, &errOut); code != 0 {
		t.Fatalf("Run code = %d, stderr=%s", code, errOut.String())
	}
	var payload struct {
		Read      int64                     `json:"read"`
		Snapshots []subagentstatus.Snapshot `json:"snapshots"`
	}
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatalf("json output: %v\n%s", err, out.String())
	}
	if payload.Read == 0 || len(payload.Snapshots) != 1 {
		t.Fatalf("payload = %+v", payload)
	}
	snap := payload.Snapshots[0]
	if snap.Pane != "pane-a" || len(snap.Subagents) != 1 || snap.Subagents[0].Tool != "Reading" {
		t.Fatalf("snapshot = %+v", snap)
	}

	out.Reset()
	errOut.Reset()
	if code := Run([]string{"--json", "--all"}, &out, &errOut); code != 0 {
		t.Fatalf("Run --all code = %d, stderr=%s", code, errOut.String())
	}
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatalf("json all output: %v", err)
	}
	if len(payload.Snapshots) != 2 {
		t.Fatalf("--all snapshots = %d, want 2", len(payload.Snapshots))
	}
}

func TestRunHumanAndSessionFilter(t *testing.T) {
	writeSnapshots(t)
	t.Setenv("HYLA_PANE", "pane-a")

	var out, errOut bytes.Buffer
	if code := Run([]string{"--session", "sess-b"}, &out, &errOut); code != 0 {
		t.Fatalf("Run code = %d, stderr=%s", code, errOut.String())
	}
	got := out.String()
	if !strings.Contains(got, "pane pane-b") || !strings.Contains(got, "run tests") || !strings.Contains(got, "done") {
		t.Fatalf("human output = %q", got)
	}
	if strings.Contains(got, "build parser") {
		t.Fatalf("session filter leaked other pane: %q", got)
	}
}

func TestRunNoSubagentsAndBadArgs(t *testing.T) {
	t.Setenv("PIGO_HOME", t.TempDir())
	var out, errOut bytes.Buffer
	if code := Run(nil, &out, &errOut); code != 0 {
		t.Fatalf("Run code = %d, stderr=%s", code, errOut.String())
	}
	if strings.TrimSpace(out.String()) != "no subagents" {
		t.Fatalf("empty output = %q", out.String())
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"--pane"}, &out, &errOut); code != 2 {
		t.Fatalf("bad args code = %d, want 2", code)
	}
}
