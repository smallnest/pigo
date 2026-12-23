package swarm

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// WorkspaceMode controls whether a swarm worker runs in the coordinator's
// working directory or in its own isolated git worktree.
type WorkspaceMode string

const (
	WorkspaceInherit  WorkspaceMode = "inherit"
	WorkspaceWorktree WorkspaceMode = "worktree"
)

// ParseWorkspaceMode parses workspace mode aliases from tool/CLI input
// (accepting Antigravity's "share"/"branch" alongside "worktree").
func ParseWorkspaceMode(s string) (WorkspaceMode, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "inherit":
		return WorkspaceInherit, nil
	case "worktree", "share", "branch":
		return WorkspaceWorktree, nil
	default:
		return "", fmt.Errorf("invalid workspace mode %q (want inherit|worktree)", s)
	}
}

// CreateWorktree creates an isolated git worktree for a worker off HEAD of the
// repository containing repoRoot. Returns the worktree path, branch name, and
// base commit SHA.
func CreateWorktree(ctx context.Context, repoRoot, swarmID, workerName string) (dir, branch, baseSHA string, err error) {
	top, err := gitOutput(ctx, repoRoot, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", "", fmt.Errorf("worktree requires a git repository (%s): %w", repoRoot, err)
	}
	baseSHA, err = gitOutput(ctx, top, "rev-parse", "HEAD")
	if err != nil {
		return "", "", "", fmt.Errorf("worktree requires at least one commit in %s: %w", top, err)
	}
	parentDir := filepath.Join(os.TempDir(), "pigo-swarm-"+sanitizeSegment(swarmID))
	if err := os.MkdirAll(parentDir, 0o700); err != nil {
		return "", "", "", fmt.Errorf("create worktree root: %w", err)
	}
	baseSeg := sanitizeSegment(workerName)
	seg := baseSeg
	for attempt := 1; ; attempt++ {
		candidateBranch := fmt.Sprintf("pigo-swarm/%s/%s", sanitizeSegment(swarmID), seg)
		candidateDir := filepath.Join(parentDir, seg)
		_, refErr := gitOutput(ctx, top, "show-ref", "--verify", "--quiet", "refs/heads/"+candidateBranch)
		_, statErr := os.Stat(candidateDir)
		if refErr != nil && os.IsNotExist(statErr) {
			branch = candidateBranch
			dir = candidateDir
			break
		}
		seg = fmt.Sprintf("%s-%d", baseSeg, attempt+1)
	}
	if _, err := gitOutput(ctx, top, "worktree", "add", "-b", branch, dir, "HEAD"); err != nil {
		return "", "", "", fmt.Errorf("create git worktree for %q: %w", workerName, err)
	}
	return dir, branch, baseSHA, nil
}

// InspectWorktree reports whether dir has uncommitted changes and how many
// commits were added on top of baseSHA.
func InspectWorktree(ctx context.Context, dir, baseSHA string) (dirty bool, commits int, summary string) {
	if dir == "" {
		return false, 0, ""
	}
	if out, err := gitOutput(ctx, dir, "status", "--porcelain"); err == nil && strings.TrimSpace(out) != "" {
		dirty = true
	}
	if baseSHA != "" {
		if out, err := gitOutput(ctx, dir, "rev-list", "--count", baseSHA+"..HEAD"); err == nil {
			if n, convErr := strconv.Atoi(strings.TrimSpace(out)); convErr == nil {
				commits = n
			}
		}
	}
	var parts []string
	if commits > 0 {
		parts = append(parts, fmt.Sprintf("%d commit(s)", commits))
	}
	if dirty {
		parts = append(parts, "uncommitted changes")
	}
	if len(parts) == 0 {
		return false, 0, "clean"
	}
	return dirty, commits, strings.Join(parts, ", ")
}

// RemoveWorktree removes a worker's git worktree directory and optionally
// deletes its branch. Empty swarm parent directories are cleaned up best-effort.
func RemoveWorktree(ctx context.Context, repoRoot, dir, branch string, deleteBranch bool) error {
	if dir == "" {
		return nil
	}
	top := repoRoot
	if resolved, err := gitOutput(ctx, repoRoot, "rev-parse", "--show-toplevel"); err == nil && resolved != "" {
		top = resolved
	}
	var firstErr error
	if _, err := gitOutput(ctx, top, "worktree", "remove", "--force", dir); err != nil {
		firstErr = err
		_ = os.RemoveAll(dir)
		_, _ = gitOutput(ctx, top, "worktree", "prune")
	}
	if deleteBranch && branch != "" {
		if _, err := gitOutput(ctx, top, "branch", "-D", branch); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	parentDir := filepath.Dir(dir)
	if strings.HasPrefix(filepath.Base(parentDir), "pigo-swarm-") {
		_ = os.Remove(parentDir) // only succeeds if empty
	}
	return firstErr
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg != "" {
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(stdout.String()), nil
}

func sanitizeSegment(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "worker"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}
