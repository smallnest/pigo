// Package workspace implements immutable baselines, candidate worktrees,
// complete PatchSet diffs, conflict-checked journaled patch application, and
// workspace-scoped lifecycle ownership (invariants I1, I5, I6).
//
// It intentionally does NOT claim OS-level permission sandboxing; see
// docs/sandboxing.md for container/sandbox isolation.
package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const defaultMaxUntrackedBytes = 16 * 1024 * 1024

// FileKind distinguishes regular files, symlinks, and directories.
type FileKind string

const (
	KindFile    FileKind = "file"
	KindSymlink FileKind = "symlink"
)

// FileState captures the exact pre-change state of a dirty or untracked file in
// a Baseline (without hashing untouched tracked files across the entire repo).
type FileState struct {
	RelPath    string      `json:"rel_path"`
	Kind       FileKind    `json:"kind"`
	Mode       os.FileMode `json:"mode"`
	Digest     string      `json:"digest"`      // hex SHA-256 of bytes or symlink target
	LinkTarget string      `json:"link_target"` // set when Kind == KindSymlink
	Size       int64       `json:"size"`
	Binary     bool        `json:"binary"`
	Content    []byte      `json:"-"` // retained in memory for baseline overlay
	Deleted    bool        `json:"deleted,omitempty"`
}

// Baseline represents a frozen snapshot of the repository's starting state:
// BaseCommit (HEAD) + tracked working-tree/index diffs + selected untracked
// files. All candidates in a task derive from the same Baseline (invariant I1).
type Baseline struct {
	ID         string               `json:"id"`
	RepoRoot   string               `json:"repo_root"`
	BaseCommit string               `json:"base_commit"`
	CreatedAt  time.Time            `json:"created_at"`
	Files      map[string]FileState `json:"files"` // relPath -> dirty/untracked overlay
	Skipped    []string             `json:"skipped,omitempty"`
}

// BaselineOptions tunes which untracked files are included in a Baseline.
type BaselineOptions struct {
	MaxUntrackedBytes int64
	ExtraExcludeDirs  []string
}

var defaultExcludedDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"target":       true,
	".venv":        true,
	"vendor":       false, // keep vendor if tracked; untracked vendor is rare
}

// isExcludedRel returns true for paths that must never be copied into a
// baseline overlay (VCS internals, heavy build caches, or likely secrets).
func isExcludedRel(rel string, extraDirs []string) bool {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for _, p := range parts[:len(parts)-1] {
		if defaultExcludedDirs[p] {
			return true
		}
		for _, ex := range extraDirs {
			if p == ex {
				return true
			}
		}
	}
	base := parts[len(parts)-1]
	if base == ".env" || strings.HasPrefix(base, ".env.") || strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") {
		return true
	}
	return false
}

// CommitBaseline resolves a revision once and deliberately omits the current
// working tree overlay. A ref cannot be interpreted as a git option.
func CommitBaseline(ctx context.Context, cwd, ref string) (*Baseline, error) {
	root, err := gitOutput(ctx, cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	root = strings.TrimSpace(root)
	commit, err := gitOutput(ctx, root, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("resolve verification base %q: %w", ref, err)
	}
	b := &Baseline{RepoRoot: root, BaseCommit: strings.TrimSpace(commit), CreatedAt: time.Now().UTC()}
	b.ID = computeBaselineID(b)
	return b, nil
}

// FirstParentRange returns the integration history including both endpoints.
// A side branch can be an ancestor but not part of this first-parent chain.
func FirstParentRange(ctx context.Context, base, target *Baseline) ([]string, error) {
	history, err := gitOutput(ctx, base.RepoRoot, "rev-list", "--first-parent", "--reverse", base.BaseCommit+".."+target.BaseCommit, "--")
	if err != nil {
		return nil, err
	}
	commits := strings.Fields(history)
	if len(commits) > 0 {
		parent, err := gitOutput(ctx, base.RepoRoot, "rev-parse", "--verify", commits[0]+"^1")
		if err == nil && strings.TrimSpace(parent) == base.BaseCommit {
			return append([]string{base.BaseCommit}, commits...), nil
		}
	}
	return nil, fmt.Errorf("base must be an earlier commit on the target's first-parent history")
}

func CommitSubject(ctx context.Context, b *Baseline) (string, error) {
	subject, err := gitOutput(ctx, b.RepoRoot, "show", "-s", "--format=%s", b.BaseCommit, "--")
	return strings.TrimSpace(subject), err
}

// ChangedPaths compares two resolved commits, independently of the index and
// local edits. Treat a rename as removal and addition so both paths are checked.
func ChangedPaths(ctx context.Context, base, target *Baseline) ([]string, error) {
	raw, err := gitOutputBytes(ctx, base.RepoRoot, "diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", base.BaseCommit, target.BaseCommit, "--")
	if err != nil {
		return nil, err
	}
	var paths []string
	for part := range bytes.SplitSeq(raw, []byte{0}) {
		if len(part) > 0 {
			paths = append(paths, string(part))
		}
	}
	return paths, nil
}

// ProjectFiles lists tracked and non-ignored files relative to the invocation directory.
func ProjectFiles(ctx context.Context, cwd string) ([]string, error) {
	raw, err := gitOutputBytes(ctx, cwd, "ls-files", "--cached", "--others", "--exclude-standard", "-z", "--", ".")
	if err != nil {
		return nil, err
	}
	var names []string
	for part := range bytes.SplitSeq(raw, []byte{0}) {
		if len(part) > 0 && !isExcludedRel(string(part), nil) {
			names = append(names, string(part))
		}
	}
	return names, nil
}

// CaptureBaseline snapshots the current git repository state into an immutable
// Baseline without running a full-repository SHA-256 scan.
func CaptureBaseline(ctx context.Context, repoRoot string, opts BaselineOptions) (*Baseline, error) {
	top, err := gitOutput(ctx, repoRoot, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("workspace: not a git repository (%s): %w", repoRoot, err)
	}
	top = strings.TrimSpace(top)
	head, err := gitOutput(ctx, top, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("workspace: resolve HEAD: %w", err)
	}
	head = strings.TrimSpace(head)

	maxBytes := opts.MaxUntrackedBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxUntrackedBytes
	}

	b := &Baseline{
		RepoRoot:   top,
		BaseCommit: head,
		CreatedAt:  time.Now().UTC(),
		Files:      make(map[string]FileState),
	}

	// `git status --porcelain=v1 -z` captures staged, unstaged, deleted, and
	// untracked paths without scanning clean tracked files.
	rawStatus, err := gitOutputBytes(ctx, top, "status", "--porcelain=v1", "-z", "-uall")
	if err != nil {
		return nil, fmt.Errorf("workspace: git status: %w", err)
	}

	entries := bytes.Split(rawStatus, []byte{0})
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 {
			continue
		}
		xy := string(e[:2])
		rel := string(e[3:])
		// Rename/copy entries carry an extra NUL-separated original path.
		if (xy[0] == 'R' || xy[0] == 'C' || xy[1] == 'R' || xy[1] == 'C') && i+1 < len(entries) {
			orig := string(entries[i+1])
			i++
			if orig != "" && !isExcludedRel(orig, opts.ExtraExcludeDirs) {
				b.Files[filepath.ToSlash(orig)] = FileState{
					RelPath: filepath.ToSlash(orig),
					Deleted: true,
				}
			}
		}
		relSlash := filepath.ToSlash(rel)
		if isExcludedRel(relSlash, opts.ExtraExcludeDirs) {
			b.Skipped = append(b.Skipped, relSlash)
			continue
		}
		abs := filepath.Join(top, filepath.FromSlash(relSlash))
		st, lerr := os.Lstat(abs)
		if errors.Is(lerr, os.ErrNotExist) {
			b.Files[relSlash] = FileState{
				RelPath: relSlash,
				Deleted: true,
			}
			continue
		}
		if lerr != nil {
			return nil, fmt.Errorf("workspace: lstat %s: %w", relSlash, lerr)
		}
		if st.IsDir() {
			continue
		}
		if xy == "??" && st.Size() > maxBytes {
			b.Skipped = append(b.Skipped, relSlash)
			continue
		}
		fs, ferr := readFileState(relSlash, abs, st)
		if ferr != nil {
			return nil, ferr
		}
		b.Files[relSlash] = fs
	}

	sort.Strings(b.Skipped)
	b.ID = computeBaselineID(b)
	return b, nil
}

func readFileState(rel, abs string, st os.FileInfo) (FileState, error) {
	if st.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(abs)
		if err != nil {
			return FileState{}, fmt.Errorf("workspace: readlink %s: %w", rel, err)
		}
		sum := sha256.Sum256([]byte("symlink:" + target))
		return FileState{
			RelPath:    rel,
			Kind:       KindSymlink,
			Mode:       st.Mode().Perm(),
			Digest:     hex.EncodeToString(sum[:]),
			LinkTarget: target,
			Size:       int64(len(target)),
		}, nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return FileState{}, fmt.Errorf("workspace: read %s: %w", rel, err)
	}
	sum := sha256.Sum256(data)
	return FileState{
		RelPath: rel,
		Kind:    KindFile,
		Mode:    st.Mode().Perm(),
		Digest:  hex.EncodeToString(sum[:]),
		Size:    int64(len(data)),
		Binary:  isBinaryBytes(data),
		Content: data,
	}, nil
}

func isBinaryBytes(data []byte) bool {
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	return bytes.IndexByte(sample, 0) >= 0
}

func computeBaselineID(b *Baseline) string {
	h := sha256.New()
	_, _ = io.WriteString(h, b.BaseCommit)
	keys := make([]string, 0, len(b.Files))
	for k := range b.Files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f := b.Files[k]
		if f.Deleted {
			_, _ = fmt.Fprintf(h, "\nD:%s", k)
			continue
		}
		_, _ = fmt.Fprintf(h, "\n%s:%s:%o:%s", f.Kind, k, f.Mode, f.Digest)
	}
	return "base-" + hex.EncodeToString(h.Sum(nil))[:12]
}

// WithFiles returns a distinct snapshot without changing the original dirty
// overlay. Verification uses it to replay a test on the pre-fix code.
func (b *Baseline) WithFiles(files []FileChange) (*Baseline, error) {
	if len(files) == 0 {
		return b, nil
	}
	overlay := *b
	overlay.Files = maps.Clone(b.Files)
	if overlay.Files == nil {
		overlay.Files = map[string]FileState{}
	}
	for _, ch := range files {
		rel := filepath.FromSlash(ch.Path)
		if !filepath.IsLocal(rel) || filepath.Clean(rel) != rel || isExcludedRel(ch.Path, nil) || ch.AfterKind != KindFile || ch.Binary || !ch.AfterMode.IsRegular() {
			return nil, fmt.Errorf("invalid overlay file %q", ch.Path)
		}
		data := bytes.Clone(ch.AfterBytes)
		sum := sha256.Sum256(data)
		overlay.Files[ch.Path] = FileState{RelPath: ch.Path, Kind: KindFile, Mode: ch.AfterMode.Perm(), Digest: hex.EncodeToString(sum[:]), Size: int64(len(data)), Content: data}
	}
	overlay.ID = computeBaselineID(&overlay)
	return &overlay, nil
}

// applyBaselineOverlay materializes the baseline's dirty/untracked overlay onto
// a freshly checked-out HEAD worktree directory.
func applyBaselineOverlay(b *Baseline, dstDir string) error {
	// An overlay can replace a tracked symlink with a regular file. Never
	// follow the old target when materializing an isolated candidate.
	root, err := os.OpenRoot(dstDir)
	if err != nil {
		return err
	}
	defer root.Close()
	keys := make([]string, 0, len(b.Files))
	for k := range b.Files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f := b.Files[k]
		dst := filepath.FromSlash(k)
		if f.Deleted {
			if err := root.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("workspace: overlay delete %s: %w", k, err)
			}
			continue
		}
		if err := root.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return fmt.Errorf("workspace: overlay mkdir %s: %w", k, err)
		}
		if err := root.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("workspace: overlay replace %s: %w", k, err)
		}
		if f.Kind == KindSymlink {
			if err := root.Symlink(f.LinkTarget, dst); err != nil {
				return fmt.Errorf("workspace: overlay symlink %s: %w", k, err)
			}
			continue
		}
		if err := root.WriteFile(dst, f.Content, f.Mode); err != nil {
			return fmt.Errorf("workspace: overlay write %s: %w", k, err)
		}
	}
	return nil
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	b, err := gitOutputBytes(ctx, dir, args...)
	return string(b), err
}

func gitOutputBytes(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// CommonAncestor returns a single unambiguous merge base for two pinned commits.
func CommonAncestor(ctx context.Context, left, right *Baseline) (string, error) {
	if left.RepoRoot != right.RepoRoot {
		return "", fmt.Errorf("candidates must belong to the same repository")
	}
	raw, err := gitOutput(ctx, left.RepoRoot, "merge-base", "--all", "--", left.BaseCommit, right.BaseCommit)
	if err != nil {
		return "", err
	}
	bases := strings.Fields(raw)
	if len(bases) != 1 {
		return "", fmt.Errorf("no unique merge base, specify BASE explicitly with /behavior compete")
	}
	return bases[0], nil
}
