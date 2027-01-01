package workspace

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smallnest/pigo/internal/agenttool"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rename_me.txt"), []byte("movable\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "initial")
	return dir
}

func TestBaselineIncludesDirtyAndUntrackedAndExcludesSecrets(t *testing.T) {
	repo := initTestRepo(t)
	// Dirty tracked file + untracked file + secret .env file that must be skipped.
	if err := os.WriteFile(filepath.Join(repo, "keep.txt"), []byte("user-dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "draft.txt"), []byte("user-untracked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	b, err := CaptureBaseline(context.Background(), repo, BaselineOptions{})
	if err != nil {
		t.Fatalf("CaptureBaseline: %v", err)
	}
	if _, ok := b.Files["keep.txt"]; !ok {
		t.Error("baseline missing dirty tracked keep.txt")
	}
	if _, ok := b.Files["draft.txt"]; !ok {
		t.Error("baseline missing untracked draft.txt")
	}
	if _, ok := b.Files[".env"]; ok {
		t.Error("baseline must exclude .env secret file")
	}
}

func TestPatchSetDiffsAgainstBaselineNotHEAD(t *testing.T) {
	repo := initTestRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "keep.txt"), []byte("user-dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := CaptureBaseline(context.Background(), repo, BaselineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(b, filepath.Join(t.TempDir(), "ws"))
	t.Cleanup(func() { mgr.DestroyAll(context.Background()) })

	c1, err := mgr.CreateCandidate(context.Background(), "branch-a")
	if err != nil {
		t.Fatalf("CreateCandidate: %v", err)
	}
	// Candidate sees user-dirty baseline!
	got, err := os.ReadFile(filepath.Join(c1.Dir, "keep.txt"))
	if err != nil || string(got) != "user-dirty\n" {
		t.Fatalf("candidate keep.txt = %q, err = %v", got, err)
	}
	// Add a new file, rename rename_me.txt, and add a symlink.
	if err := os.WriteFile(filepath.Join(c1.Dir, "added.bin"), []byte{0, 1, 2, 3}, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(c1.Dir, "rename_me.txt"), filepath.Join(c1.Dir, "renamed.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("keep.txt", filepath.Join(c1.Dir, "link.txt")); err != nil {
		t.Fatal(err)
	}

	ps, snapID, err := mgr.FreezeCandidate(context.Background(), c1)
	if err != nil {
		t.Fatalf("FreezeCandidate: %v", err)
	}
	if snapID == "" || ps.Digest() == "" {
		t.Fatalf("expected non-empty snapID/digest, got %q / %q", snapID, ps.Digest())
	}

	byPath := map[string]FileChange{}
	for _, ch := range ps.Changes {
		byPath[ch.Path] = ch
	}
	if _, ok := byPath["keep.txt"]; ok {
		t.Fatalf("keep.txt unchanged vs baseline; must not appear in PatchSet: %+v", byPath)
	}
	if byPath["added.bin"].Kind != ChangeAdd || !byPath["added.bin"].Binary {
		t.Fatalf("expected binary ChangeAdd for added.bin, got %+v", byPath["added.bin"])
	}
	if byPath["renamed.txt"].Kind != ChangeRename || byPath["renamed.txt"].OldPath != "rename_me.txt" {
		t.Fatalf("expected ChangeRename for renamed.txt, got %+v", byPath["renamed.txt"])
	}
	if byPath["link.txt"].Kind != ChangeSymlink || byPath["link.txt"].AfterLink != "keep.txt" {
		t.Fatalf("expected ChangeSymlink for link.txt, got %+v", byPath["link.txt"])
	}

	// Preflight + apply to main repo preserves user's dirty keep.txt and applies candidate changes.
	journalDir := t.TempDir()
	rec, err := ApplyWithJournal(repo, ps, journalDir)
	if err != nil || !rec.Completed {
		t.Fatalf("ApplyWithJournal: rec=%+v err=%v", rec, err)
	}
	if got, _ := os.ReadFile(filepath.Join(repo, "keep.txt")); string(got) != "user-dirty\n" {
		t.Fatalf("user-dirty keep.txt altered: %q", got)
	}
	if target, err := os.Readlink(filepath.Join(repo, "link.txt")); err != nil || target != "keep.txt" {
		t.Fatalf("link.txt target = %q, err = %v", target, err)
	}
	if _, err := os.Stat(filepath.Join(repo, "rename_me.txt")); !os.IsNotExist(err) {
		t.Fatalf("rename_me.txt should have been moved")
	}
}

func TestApplyDetectsConflictAndNeverOverwritesUserEdit(t *testing.T) {
	repo := initTestRepo(t)
	b, err := CaptureBaseline(context.Background(), repo, BaselineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(b, filepath.Join(t.TempDir(), "ws"))
	t.Cleanup(func() { mgr.DestroyAll(context.Background()) })

	c1, err := mgr.CreateCandidate(context.Background(), "branch")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c1.Dir, "keep.txt"), []byte("agent-edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ps, _, err := mgr.FreezeCandidate(context.Background(), c1)
	if err != nil {
		t.Fatal(err)
	}

	// User concurrently edits keep.txt in main repo (invariant I5).
	if err := os.WriteFile(filepath.Join(repo, "keep.txt"), []byte("user-concurrent-edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyWithJournal(repo, ps, t.TempDir()); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("expected conflict error, got %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(repo, "keep.txt")); string(got) != "user-concurrent-edit\n" {
		t.Fatalf("user edit overwritten: %q", got)
	}
}

func TestDestroyTerminatesBackgroundJobsAndCleanups(t *testing.T) {
	repo := initTestRepo(t)
	b, err := CaptureBaseline(context.Background(), repo, BaselineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(b, filepath.Join(t.TempDir(), "ws"))

	cand, err := mgr.CreateCandidate(context.Background(), "bg")
	if err != nil {
		t.Fatal(err)
	}
	cleanupCalled := false
	cand.RegisterCleanup(func() { cleanupCalled = true })

	bt := &agenttool.BashTool{Dir: cand.Dir, Jobs: cand.Jobs}
	args, _ := json.Marshal(map[string]any{"command": "sleep 30", "run_in_background": true})
	if _, err := bt.Execute(context.Background(), "1", args, nil); err != nil {
		t.Fatalf("start bg job: %v", err)
	}

	destroyCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := mgr.Destroy(destroyCtx, cand); err != nil {
		t.Fatalf("Destroy: %v", err)
	}
	if !cleanupCalled {
		t.Error("expected cleanup hook called during Destroy")
	}
	if cand.Accepting() {
		t.Error("destroyed candidate should not accept work")
	}
	if _, err := os.Stat(cand.Dir); !os.IsNotExist(err) {
		t.Errorf("candidate dir should be removed, stat err = %v", err)
	}
}

func TestBaselineOverlayReplacesSymlinkWithoutChangingTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "original")
	if err := os.WriteFile(target, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	b := &Baseline{Files: map[string]FileState{"link": {Kind: KindFile, Mode: 0600, Content: []byte("candidate")}}}
	if err := applyBaselineOverlay(b, dir); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "untouched" {
		t.Errorf("original changed: %q %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "link")); err != nil || string(data) != "candidate" {
		t.Errorf("overlay missing: %q %v", data, err)
	}
}
