package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// SnapshotSource reads one admitted implementation file, including model overlays.
func SnapshotSource(ctx context.Context, b *Baseline, path string) ([]byte, error) {
	if f, ok := b.Files[path]; ok {
		if f.Kind != KindFile || f.Deleted {
			return nil, fmt.Errorf("invalid source %q", path)
		}
		return bytes.Clone(f.Content), nil
	}
	return CommittedSource(ctx, b, path, 512<<10)
}

// CommittedSource reads a tracked, non-executable regular blob, never a
// working-tree file, symlink target, or path selected by a Git pathspec.
func CommittedSource(ctx context.Context, b *Baseline, path string, limit int) ([]byte, error) {
	entry, err := gitOutputBytes(ctx, b.RepoRoot, "--literal-pathspecs", "ls-tree", "-z", b.BaseCommit, "--", path)
	if err != nil {
		return nil, err
	}
	if len(entry) == 0 {
		return nil, fmt.Errorf("%q: %w", path, os.ErrNotExist)
	}
	header, name, _ := strings.Cut(string(entry), "\t")
	if name != path+"\x00" || !strings.HasPrefix(header, "100644 blob ") {
		return nil, fmt.Errorf("expected regular tracked source: %q", path)
	}
	blob := strings.TrimPrefix(header, "100644 blob ")
	size, err := gitOutput(ctx, b.RepoRoot, "cat-file", "-s", blob)
	if err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(size))
	if err != nil || n > limit {
		return nil, fmt.Errorf("source exceeds input budget: %q", path)
	}
	return gitOutputBytes(ctx, b.RepoRoot, "cat-file", "blob", blob)
}

// ImplementationPatch compares immutable commits, or the freshly materialized
// overlay in tree before running any candidate-controlled commands.
func ImplementationPatch(ctx context.Context, base, target *Baseline, tree string) ([]string, []byte, error) {
	dir := base.RepoRoot
	refs := []string{base.BaseCommit}
	if len(target.Files) > 0 {
		if tree == "" || base.BaseCommit != target.BaseCommit {
			return nil, nil, fmt.Errorf("overlay requires a matching isolated tree")
		}
		dir = tree
		args := []string{"--literal-pathspecs", "add", "-N", "-f", "--"}
		for path := range target.Files {
			args = append(args, path)
		}
		if _, err := gitOutput(ctx, dir, args...); err != nil {
			return nil, nil, err
		}
	} else {
		if _, err := gitOutput(ctx, dir, "merge-base", "--is-ancestor", base.BaseCommit, target.BaseCommit); err != nil {
			return nil, nil, fmt.Errorf("candidate must descend from BASE: %w", err)
		}
		refs = append(refs, target.BaseCommit)
	}
	diff := func(options ...string) ([]byte, error) {
		args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--ignore-submodules=none", "--no-color", "--src-prefix=a/", "--dst-prefix=b/"}
		args = append(args, options...)
		args = append(args, refs...)
		return gitOutputBytes(ctx, dir, append(args, "--")...)
	}
	raw, err := diff("--raw", "-z")
	if err != nil {
		return nil, nil, err
	}
	var paths []string
	for len(raw) > 0 {
		header, rest, _ := bytes.Cut(raw, []byte{0})
		name, remaining, ok := bytes.Cut(rest, []byte{0})
		fields := strings.Fields(string(header))
		if !ok || len(fields) != 5 || fields[1] != "100644" || (fields[0] != ":100644" && fields[0] != ":000000") {
			return nil, nil, fmt.Errorf("only ordinary source additions or edits allowed: %q", name)
		}
		if len(target.Files) > 0 {
			if _, ok := target.Files[string(name)]; !ok {
				return nil, nil, fmt.Errorf("unexpected overlay path %q", name)
			}
		}
		paths = append(paths, string(name))
		raw = remaining
	}
	if len(paths) == 0 || len(paths) > 64 || len(target.Files) > 0 && len(paths) != len(target.Files) {
		return nil, nil, fmt.Errorf("expected 1–64 changed source files")
	}
	patch, err := diff("--binary", "--full-index")
	if err != nil {
		return nil, nil, err
	}
	if len(patch) == 0 || len(patch) > 2<<20 || bytes.Contains(patch, []byte("\nGIT binary patch\n")) {
		return nil, nil, fmt.Errorf("expected a nonempty text patch up to 2 MiB")
	}
	return paths, patch, nil
}

// SourceChanges materializes only admitted paths. Missing base blobs denote additions.
func SourceChanges(ctx context.Context, base, target *Baseline, paths []string) ([]FileChange, error) {
	var changes []FileChange
	for _, path := range paths {
		before, err := SnapshotSource(ctx, base, path)
		kind := ChangeModify
		if errors.Is(err, os.ErrNotExist) {
			kind = ChangeAdd
		} else if err != nil {
			return nil, err
		}
		after, err := SnapshotSource(ctx, target, path)
		if err != nil {
			return nil, err
		}
		changes = append(changes, FileChange{Path: path, Kind: kind, BeforeBytes: before, AfterBytes: after, AfterMode: 0644, AfterKind: KindFile})
	}
	return changes, nil
}

// FuseSources performs a three-way merge for each overlapping path. Never
// expose conflict markers or choose one side of a conflict implicitly.
func FuseSources(ctx context.Context, base *Baseline, parents [][]FileChange) (*Baseline, error) {
	dir, err := os.MkdirTemp("", "pigo-fuse-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	files := map[string]FileChange{}
	for _, parent := range parents {
		for _, ch := range parent {
			prev, seen := files[ch.Path]
			if !seen {
				files[ch.Path] = ch
				continue
			}
			if bytes.Equal(prev.AfterBytes, ch.AfterBytes) {
				continue
			}
			if ch.Kind == ChangeAdd {
				return nil, fmt.Errorf("conflicting additions in %q", ch.Path)
			}
			for name, src := range map[string][]byte{"left": prev.AfterBytes, "base": ch.BeforeBytes, "right": ch.AfterBytes} {
				if err := os.WriteFile(filepath.Join(dir, name), src, 0600); err != nil {
					return nil, err
				}
			}
			merged, e := gitOutputBytes(ctx, dir, "merge-file", "-p", "left", "base", "right")
			if e != nil {
				return nil, fmt.Errorf("cannot merge overlapping edits in %q", ch.Path)
			}
			ch.AfterBytes = merged
			files[ch.Path] = ch
		}
	}
	var changes []FileChange
	for _, ch := range files {
		if ch.Kind == ChangeAdd || !bytes.Equal(ch.BeforeBytes, ch.AfterBytes) {
			changes = append(changes, ch)
		}
	}
	if len(changes) == 0 || len(changes) > 64 {
		return nil, fmt.Errorf("fusion requires 1–64 files")
	}
	return base.WithFiles(changes)
}
