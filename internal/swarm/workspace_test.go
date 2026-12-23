package swarm

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial")
	return dir
}

func TestParseWorkspaceMode(t *testing.T) {
	cases := []struct {
		in   string
		want WorkspaceMode
		err  bool
	}{
		{"", WorkspaceInherit, false},
		{"inherit", WorkspaceInherit, false},
		{"worktree", WorkspaceWorktree, false},
		{"share", WorkspaceWorktree, false},
		{"branch", WorkspaceWorktree, false},
		{"unknown", "", true},
	}
	for _, tc := range cases {
		got, err := ParseWorkspaceMode(tc.in)
		if tc.err {
			if err == nil {
				t.Errorf("ParseWorkspaceMode(%q): expected error", tc.in)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("ParseWorkspaceMode(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
}

func TestWorktreeLifecycleAndIsolation(t *testing.T) {
	repo := initTestRepo(t)
	ctx := context.Background()

	dir, branch, baseSHA, err := CreateWorktree(ctx, repo, "test-swarm", "alpha")
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	if dir == "" || branch == "" || baseSHA == "" {
		t.Fatalf("CreateWorktree returned empty field: dir=%q branch=%q base=%q", dir, branch, baseSHA)
	}
	t.Cleanup(func() {
		_ = RemoveWorktree(context.Background(), repo, dir, branch, true)
	})

	// Clean initially.
	dirty, commits, summary := InspectWorktree(ctx, dir, baseSHA)
	if dirty || commits != 0 || summary != "clean" {
		t.Fatalf("initial InspectWorktree = (%v, %d, %q), want (false, 0, clean)", dirty, commits, summary)
	}

	// Edit inside worktree must not leak into main repo.
	if err := os.WriteFile(filepath.Join(dir, "worker.txt"), []byte("isolated"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, "worker.txt")); !os.IsNotExist(err) {
		t.Fatal("worktree edit leaked into main working tree")
	}

	dirty, commits, summary = InspectWorktree(ctx, dir, baseSHA)
	if !dirty || commits != 0 || !strings.Contains(summary, "uncommitted") {
		t.Fatalf("dirty InspectWorktree = (%v, %d, %q)", dirty, commits, summary)
	}

	if err := RemoveWorktree(ctx, repo, dir, branch, true); err != nil {
		t.Fatalf("RemoveWorktree: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("expected worktree dir to be removed: %s", dir)
	}
}

func TestCreateWorktreeNonGitFailsCleanly(t *testing.T) {
	_, _, _, err := CreateWorktree(context.Background(), t.TempDir(), "s1", "w1")
	if err == nil {
		t.Fatal("expected error for non-git directory")
	}
}
