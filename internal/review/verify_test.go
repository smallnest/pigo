package review

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func verifyRepo(t *testing.T) string {
	return initGateTestRepo(t, map[string]string{
		"go.mod":      "module example.org/check\n\ngo 1.24\n",
		"add.go":      "package check\nfunc Add() int {return 1}\n",
		"add_test.go": "package check\nimport (\"os\";\"testing\")\nfunc TestAdd(t *testing.T){if os.Getenv(\"PIGO_FAKE_TOKEN\")!=\"\" {t.Fatal(\"leak\")}; if err:=os.WriteFile(\"generated\",nil,0600);err!=nil {t.Fatal(err)}; if Add()!=2{t.Fatal(Add())}}\n",
	})
}
func change(t *testing.T, dir, src string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "add.go"), []byte("package check\nfunc Add() int {return "+src+"}\n"), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyManualTaskLifecycle(t *testing.T) {
	dir := verifyRepo(t)
	ctx := context.Background()
	g := NewDeliveryGate(GateConfig{Cwd: dir, ManualOnly: true})
	call := func(line, expected string) {
		t.Helper()
		if got := g.Verify(ctx, "s", line, true, false); !strings.Contains(got, expected) {
			t.Fatalf("%s: %s, want %s", line, got, expected)
		}
	}
	call("/verify", "unassessed")
	call("/verify --status", "enabled=false")
	call("/verify --last", "No verification")
	call("/verify --deep --last", "usage:")
	call("/verify --bad", "usage:")
	t.Setenv("PIGO_FAKE_TOKEN", "secret")
	change(t, dir, "2") // dirty before task, unlike HEAD
	g.BeginTask(ctx, "s", "change Add", true)
	change(t, dir, "3")
	if msgs := g.Deliver(ctx, true); len(msgs) > 0 || g.LastSummary() != "" {
		t.Fatal("manual mode ran auto gate")
	}
	g.BeginTask(ctx, "s", "just a question", true)
	g.Deliver(ctx, true)
	call("/verify --diff", "TestAdd: pass → fail")
	call("/verify --last", "[violated]")
	if _, err := os.Stat(filepath.Join(dir, "generated")); !os.IsNotExist(err) {
		t.Error("test escaped temporary tree")
	}
	data, err := exec.Command("git", "-C", dir, "worktree", "list", "--porcelain").Output()
	if err != nil || strings.Count(string(data), "worktree ") != 1 {
		t.Fatalf("worktrees: %s, %v", data, err)
	}
	change(t, dir, "2")
	call("/verify --last", "STALE")
	call("/verify", "[satisfied]")
	if got := g.Verify(ctx, "s", "/verify --last", false, true); !strings.Contains(got, "[satisfied]") {
		t.Error(got)
	}
	if got := g.Verify(ctx, "other", "/verify --last", true, false); !strings.Contains(got, "No verification") {
		t.Error(got)
	}
	if got := g.Verify(ctx, "s", "/verify", true, true); !strings.Contains(got, "Read-only") {
		t.Error(got)
	}
	if got := g.Verify(ctx, "s", "/verify", false, false); !strings.Contains(got, "trusted") {
		t.Error(got)
	}
	deep := g.Verify(ctx, "s", "/verify --deep", true, false)
	if !strings.Contains(deep, "race ") || (!strings.Contains(deep, "[satisfied]") && !strings.Contains(deep, "[unknown]")) {
		t.Fatal(deep)
	}
	t.Setenv("PATH", t.TempDir())
	call("/verify --last", "STALE")
}

func TestVerifyNoTestsAndUnchangedRetry(t *testing.T) {
	ctx := context.Background()
	dir := initGateTestRepo(t, map[string]string{"go.mod": "module example.org/goonly\n\ngo 1.24\n", "add.go": "package check\n"})
	g := NewDeliveryGate(GateConfig{Cwd: dir})
	g.BeginRun(ctx)
	change(t, dir, "2")
	if len(g.Deliver(ctx, true)) != 0 || g.LastOutcome().Verdict != "unknown" {
		t.Fatal(g.LastSummary())
	}
	change(t, dir, "oops")
	if len(g.Deliver(ctx, true)) != 1 || len(g.Deliver(ctx, true)) != 0 {
		t.Error("expected exactly one bounce for unchanged failure")
	}
}

func TestVerifyObservationsAndRequiredTests(t *testing.T) {
	dir := verifyRepo(t)
	ctx := context.Background()
	src := "package check\nimport \"testing\"\nfunc TestAdd(t *testing.T){ t.Log(\"PIGO_OBSERVE count=\",Add()) }\n"
	if err := os.WriteFile(filepath.Join(dir, "add_test.go"), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	g := NewDeliveryGate(GateConfig{Cwd: dir, ManualOnly: true})
	g.BeginTask(ctx, "s", "fix Add", true)
	change(t, dir, "2")
	g.Deliver(ctx, false)
	if got := g.Verify(ctx, "s", "/verify --diff", true, false); !strings.Contains(got, "[unknown]") || !strings.Contains(got, "count= 2") {
		t.Fatal(got)
	}
	g.BeginTask(ctx, "s", "- [ ] TestMissing\n- [ ] manual review", true)
	change(t, dir, "3")
	g.Deliver(ctx, false)
	if got := g.Verify(ctx, "s", "/verify", true, false); !strings.Contains(got, "[unknown]") || !strings.Contains(got, "missing 1 expected") || !strings.Contains(got, "no executable check for: manual review") {
		t.Fatal(got)
	}
}

func TestVerifyCancellationStopsInFlightTest(t *testing.T) {
	dir := verifyRepo(t)
	started := filepath.Join(t.TempDir(), "started")
	src := fmt.Sprintf(`package check
import ("os";"testing";"time")
func TestWait(t *testing.T){if err:=os.WriteFile(%q,nil,0600);err!=nil{t.Fatal(err)};time.Sleep(time.Minute)}`, started)
	if err := os.WriteFile(filepath.Join(dir, "add_test.go"), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	g := NewDeliveryGate(GateConfig{Cwd: dir, ManualOnly: true})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	g.BeginTask(ctx, "s", "fix Add", true)
	change(t, dir, "2")
	g.Deliver(ctx, false)
	done := make(chan string, 1)
	go func() { done <- g.Verify(ctx, "s", "/verify --deep", true, false) }()
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		select {
		case res := <-done:
			t.Fatalf("ended before cancel: %s", res)
		case <-ctx.Done():
			t.Fatal("test did not start")
		case <-time.After(25 * time.Millisecond):
		}
	}
	cancel()
	select {
	case res := <-done:
		if !strings.Contains(res, "unknown") || !strings.Contains(res, "cancel") {
			t.Fatal(res)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("verification did not stop")
	}
}
