package agenttool

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMutationServiceSeparatesReadAndWriteRoots(t *testing.T) {
	ws := t.TempDir()
	ro := t.TempDir()
	roFile := filepath.Join(ro, "SKILL.md")
	writeFileT(t, roFile, "read only")

	m := NewMutationService(ws, []string{ro}, NewFileSnapshotRecorder())
	if _, err := m.WriteFile(MutationRequest{Path: roFile, Content: []byte("hacked")}); err == nil {
		t.Fatal("expected write into ReadableRoots to be rejected")
	}
	if got := readFileT(t, roFile); got != "read only" {
		t.Fatalf("read-only file mutated: %q", got)
	}

	// WriteTool wired with Mutator also blocks writes into ExtraRoots.
	wt := &WriteTool{Root: ws, ExtraRoots: []string{ro}, Mutator: m}
	args, _ := json.Marshal(writeToolArgs{Path: roFile, Content: "nope"})
	res, err := wt.Execute(context.Background(), "1", args, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected error result when WriteTool targets ExtraRoots, got %+v", res)
	}
	if got := readFileT(t, roFile); got != "read only" {
		t.Fatalf("read-only file mutated via WriteTool: %q", got)
	}
}

func TestMutationServiceOptimisticVersionAndListener(t *testing.T) {
	ws := t.TempDir()
	f := filepath.Join(ws, "a.go")
	writeFileT(t, f, "package a\n")
	origDigest, _, err := DigestFile(f)
	if err != nil {
		t.Fatal(err)
	}

	var events []MutationEvent
	snap := NewFileSnapshotRecorder()
	m := NewMutationService(ws, nil, snap)
	m.OnMutate(func(ev MutationEvent) { events = append(events, ev) })

	// Matching digest succeeds and emits event.
	res, err := m.WriteFile(MutationRequest{
		Path:           "a.go",
		Content:        []byte("package a\nvar X = 1\n"),
		ExpectedDigest: origDigest,
		RequireExists:  true,
	})
	if err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if res.Action != "modify" || len(events) != 1 {
		t.Fatalf("res=%+v events=%+v", res, events)
	}

	// Stale digest fails with ErrVersionConflict and leaves file untouched.
	_, err = m.WriteFile(MutationRequest{
		Path:           "a.go",
		Content:        []byte("bad"),
		ExpectedDigest: origDigest,
	})
	if !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("err = %v, want ErrVersionConflict", err)
	}
	if got := readFileT(t, f); got != "package a\nvar X = 1\n" {
		t.Fatalf("file changed after conflict: %q", got)
	}
}

func TestRecorderRetainsPointsOnStatOrWriteFailure(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "keep.txt")
	writeFileT(t, f, "important")

	r := NewFileSnapshotRecorder()
	r.pending[f] = fileSnapshot{Path: f, StatFailed: true, StatErr: "permission denied"}
	r.order = []string{f}
	r.Commit("leaf0", "stat fail")

	_, _, warnings, err := r.Restore(0)
	if err == nil {
		t.Fatal("expected Restore error on StatFailed snapshot")
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "permission denied") {
		t.Fatalf("warnings = %v", warnings)
	}
	if got := readFileT(t, f); got != "important" {
		t.Fatalf("file should not be deleted on StatFailed: %q", got)
	}
	if len(r.Points()) != 1 {
		t.Fatalf("expected restore point retained on failure, got %d", len(r.Points()))
	}
}

func TestBashJobStoreKillAndWaitOnWorkspaceCancel(t *testing.T) {
	wsCtx, wsCancel := context.WithCancel(context.Background())
	defer wsCancel()
	jobs := NewBashJobStoreWithContext(wsCtx)
	bt := &BashTool{Dir: t.TempDir(), Jobs: jobs}

	args, _ := json.Marshal(bashToolArgs{Command: "sleep 30", RunInBackground: true})
	_, err := bt.Execute(context.Background(), "1", args, nil)
	if err != nil {
		t.Fatalf("start background: %v", err)
	}
	if got := len(jobs.List()); got != 1 {
		t.Fatalf("jobs len = %d, want 1", got)
	}

	killCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if n := jobs.KillAndWait(killCtx); n != 1 {
		t.Fatalf("KillAndWait killed %d, want 1", n)
	}
	status, _, _ := jobs.List()[0].snapshot()
	if status != BashExited {
		t.Fatalf("job status = %s, want exited", status)
	}
}
