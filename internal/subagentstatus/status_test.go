package subagentstatus

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTrackerLifecycleWritesSnapshot(t *testing.T) {
	dir := t.TempDir()
	now := time.UnixMilli(1_700_000_000_000)
	tracker := NewWithOptions(Options{
		Path:    filepath.Join(dir, "pane-abc.json"),
		Pane:    "abc",
		Session: "sess-1",
		Dir:     "/work/proj",
		PID:     42,
		Now:     func() time.Time { return now },
	})

	tracker.Start("call-1", "task", "  read\nthe   repo  ")
	now = now.Add(time.Second)
	tracker.Update("call-1", "Reading", 128)
	snap := tracker.Snapshot()
	if len(snap.Subagents) != 1 {
		t.Fatalf("subagents = %d, want 1", len(snap.Subagents))
	}
	s := snap.Subagents[0]
	if s.ID != "call-1" || s.Type != "task" || s.Task != "read the repo" || s.Tool != "Reading" || s.Tokens != 128 || s.State != StateRunning || s.End != 0 {
		t.Fatalf("running subagent = %+v", s)
	}
	if snap.Pane != "abc" || snap.Session != "sess-1" || snap.PID != 42 || snap.Dir != "/work/proj" {
		t.Fatalf("snapshot identity = %+v", snap)
	}

	now = now.Add(time.Second)
	tracker.Finish("call-1", false)
	loaded, err := LoadFile(tracker.Path())
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if len(loaded.Subagents) != 1 {
		t.Fatalf("loaded subagents = %d, want 1", len(loaded.Subagents))
	}
	got := loaded.Subagents[0]
	if got.State != StateDone || got.End == 0 || got.Tool != "" {
		t.Fatalf("finished subagent = %+v", got)
	}
	raw, err := os.ReadFile(tracker.Path())
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("snapshot is not JSON: %v", err)
	}
	if obj["version"].(float64) != SnapshotVersion {
		t.Fatalf("version = %v, want %d", obj["version"], SnapshotVersion)
	}
}

func TestTrackerFailureAndClose(t *testing.T) {
	dir := t.TempDir()
	tracker := NewWithOptions(Options{Path: filepath.Join(dir, "snap.json"), Session: "s"})
	tracker.Start("id", "task", "do work")
	tracker.Finish("id", true)
	loaded, err := LoadFile(tracker.Path())
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if loaded.Subagents[0].State != StateFailed {
		t.Fatalf("state = %q, want failed", loaded.Subagents[0].State)
	}

	tracker.Close()
	if _, err := os.Stat(filepath.Join(dir, "snap.json")); !os.IsNotExist(err) {
		t.Fatalf("snapshot still exists after Close (err=%v)", err)
	}
}

func TestTrackerPrunesOldestEndedAndKeepsRunning(t *testing.T) {
	dir := t.TempDir()
	now := time.UnixMilli(1_000)
	tracker := NewWithOptions(Options{
		Path: filepath.Join(dir, "snap.json"),
		Now:  func() time.Time { now = now.Add(time.Millisecond); return now },
	})
	for i := 0; i < MaxSubagents; i++ {
		id := string(rune('a' + i%26))
		id = id + time.Duration(i).String()
		tracker.Start(id, "task", "work")
		tracker.Finish(id, false)
	}
	tracker.Start("still-running", "task", "work")
	tracker.Start("newest", "task", "work")
	snap := tracker.Snapshot()
	if len(snap.Subagents) != MaxSubagents {
		t.Fatalf("subagents = %d, want %d", len(snap.Subagents), MaxSubagents)
	}
	if snap.Subagents[0].State != StateRunning || snap.Subagents[1].State != StateRunning {
		t.Fatalf("running entries must sort first: %+v", snap.Subagents[:2])
	}
	for _, s := range snap.Subagents {
		if s.ID == "still-running" || s.ID == "newest" {
			continue
		}
		if s.State != StateDone {
			t.Fatalf("unexpected state after prune: %+v", s)
		}
	}
}

func TestEnvPathsAndContext(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PIGO_HOME", home)
	t.Setenv("HYLA_PANE", "pane-9")
	tr := New("sess-1", "/w")
	if got, want := tr.Path(), filepath.Join(home, "subagents", fmt.Sprintf("pid-%d.json", os.Getpid())); got != want {
		t.Fatalf("Path() = %q, want %q", got, want)
	}
	if snap := tr.Snapshot(); snap.Pane != "pane-9" {
		t.Fatalf("Pane = %q, want pane-9", snap.Pane)
	}
	ctx := WithTracker(context.Background(), tr)
	if got := TrackerFromContext(ctx); got != tr {
		t.Fatalf("TrackerFromContext = %p, want %p", got, tr)
	}
	if got := TrackerFromContext(context.Background()); got != nil {
		t.Fatalf("bare context tracker = %v, want nil", got)
	}
}

func TestLoadDirSortsAndSkipsInvalid(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PIGO_HOME", dir)
	statusDir := filepath.Join(dir, "subagents")
	if err := os.MkdirAll(statusDir, 0o755); err != nil {
		t.Fatal(err)
	}
	a := Snapshot{Version: SnapshotVersion, PID: 1, Pane: "p1", Updated: 100, Subagents: []Subagent{}}
	b := Snapshot{Version: SnapshotVersion, PID: 2, Pane: "p2", Updated: 200, Subagents: []Subagent{{ID: "x", State: StateDone}}}
	for name, snap := range map[string]Snapshot{"one.json": a, "two.json": b} {
		data, _ := json.Marshal(snap)
		if err := os.WriteFile(filepath.Join(statusDir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(statusDir, "bad.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := LoadDir()
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(got) != 2 || got[0].Pane != "p2" || got[1].Pane != "p1" {
		t.Fatalf("LoadDir = %+v, want p2 then p1", got)
	}
}
