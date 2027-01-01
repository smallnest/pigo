package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ChangeKind enumerates every filesystem mutation a PatchSet can represent.
type ChangeKind string

const (
	ChangeAdd        ChangeKind = "add"
	ChangeModify     ChangeKind = "modify"
	ChangeDelete     ChangeKind = "delete"
	ChangeRename     ChangeKind = "rename"
	ChangeModeChange ChangeKind = "mode_change"
	ChangeSymlink    ChangeKind = "symlink"
	ChangeTypeChange ChangeKind = "type_change"
)

// FileChange captures one file's before/after state for conflict detection and
// reversible patch application.
type FileChange struct {
	Kind        ChangeKind  `json:"kind"`
	Path        string      `json:"path"`
	OldPath     string      `json:"old_path,omitempty"` // populated for ChangeRename
	Binary      bool        `json:"binary,omitempty"`
	BeforeKind  FileKind    `json:"before_kind,omitempty"`
	AfterKind   FileKind    `json:"after_kind,omitempty"`
	BeforeMode  os.FileMode `json:"before_mode,omitempty"`
	AfterMode   os.FileMode `json:"after_mode,omitempty"`
	BeforeDig   string      `json:"before_digest,omitempty"`
	AfterDig    string      `json:"after_digest,omitempty"`
	BeforeLink  string      `json:"before_link,omitempty"`
	AfterLink   string      `json:"after_link,omitempty"`
	BeforeBytes []byte      `json:"-"`
	AfterBytes  []byte      `json:"-"`
}

// PatchSet is the complete diff between a Candidate directory and the frozen
// Workspace Baseline (Candidate - Baseline, never Candidate - HEAD).
type PatchSet struct {
	BaselineID  string       `json:"baseline_id"`
	CandidateID string       `json:"candidate_id"`
	Changes     []FileChange `json:"changes"`
}

// Digest returns a deterministic SHA-256 hex digest covering every change entry.
func (p *PatchSet) Digest() string {
	if p == nil {
		return ""
	}
	h := sha256.New()
	_, _ = io.WriteString(h, p.BaselineID+"\n"+p.CandidateID+"\n")
	sorted := make([]FileChange, len(p.Changes))
	copy(sorted, p.Changes)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Path != sorted[j].Path {
			return sorted[i].Path < sorted[j].Path
		}
		return sorted[i].Kind < sorted[j].Kind
	})
	for _, c := range sorted {
		_, _ = fmt.Fprintf(h, "%s:%s:%s:%s:%o:%s:%o:%s\n",
			c.Kind, c.OldPath, c.Path, c.BeforeKind, c.BeforeMode, c.BeforeDig, c.AfterMode, c.AfterDig)
	}
	return "patch-" + hex.EncodeToString(h.Sum(nil))[:16]
}

// IsEmpty reports whether the PatchSet contains zero file changes.
func (p *PatchSet) IsEmpty() bool {
	return p == nil || len(p.Changes) == 0
}

// DiffAgainstBaseline computes Candidate - Baseline by comparing every path
// touched in either the baseline overlay or the candidate worktree relative to
// BaseCommit.
func DiffAgainstBaseline(ctx context.Context, baseline *Baseline, candidateDir, candidateID string) (*PatchSet, error) {
	return diffFrom(ctx, baseline, candidateDir, candidateID, "")
}

// DiffFromCommit includes paths already committed between the base and HEAD
// as well as staged, unstaged and untracked worktree changes. Use both sides
// of renames so selection can run checks for both affected directories.
func DiffFromCommit(ctx context.Context, base, current *Baseline) (*PatchSet, error) {
	return diffFrom(ctx, base, current.RepoRoot, current.ID, current.BaseCommit)
}

func diffFrom(ctx context.Context, baseline *Baseline, candidateDir, candidateID, head string) (*PatchSet, error) {
	if baseline == nil {
		return nil, errors.New("workspace: nil baseline")
	}
	touched := make(map[string]bool)
	for rel := range baseline.Files {
		touched[rel] = true
	}

	if head != "" && baseline.BaseCommit != head {
		names, err := gitOutputBytes(ctx, candidateDir, "diff", "--name-only", "--no-renames", "-z", baseline.BaseCommit, head, "--")
		if err != nil {
			return nil, err
		}
		for part := range bytes.SplitSeq(names, []byte{0}) {
			if len(part) > 0 && !isExcludedRel(string(part), nil) {
				touched[string(part)] = true
			}
		}
	}
	rawStatus, err := gitOutputBytes(ctx, candidateDir, "status", "--porcelain=v1", "-z", "-uall")
	if err != nil {
		return nil, fmt.Errorf("workspace: candidate git status: %w", err)
	}
	for i, entries := 0, bytes.Split(rawStatus, []byte{0}); i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 {
			continue
		}
		xy := string(e[:2])
		rel := filepath.ToSlash(string(e[3:]))
		if (xy[0] == 'R' || xy[0] == 'C' || xy[1] == 'R' || xy[1] == 'C') && i+1 < len(entries) {
			orig := filepath.ToSlash(string(entries[i+1]))
			i++
			if orig != "" && !isExcludedRel(orig, nil) {
				touched[orig] = true
			}
		}
		if !isExcludedRel(rel, nil) {
			touched[rel] = true
		}
	}

	paths := make([]string, 0, len(touched))
	for p := range touched {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var added, deleted []FileChange
	var others []FileChange

	for _, rel := range paths {
		before, beforeExists, err := stateFromBaseline(ctx, baseline, rel)
		if err != nil {
			return nil, err
		}
		after, afterExists, err := stateFromDisk(candidateDir, rel)
		if err != nil {
			return nil, err
		}

		switch {
		case !beforeExists && !afterExists:
			continue
		case !beforeExists && afterExists:
			kind := ChangeAdd
			if after.Kind == KindSymlink {
				kind = ChangeSymlink
			}
			added = append(added, FileChange{
				Kind:       kind,
				Path:       rel,
				Binary:     after.Binary,
				AfterKind:  after.Kind,
				AfterMode:  after.Mode,
				AfterDig:   after.Digest,
				AfterLink:  after.LinkTarget,
				AfterBytes: after.Content,
			})
		case beforeExists && !afterExists:
			deleted = append(deleted, FileChange{
				Kind:        ChangeDelete,
				Path:        rel,
				Binary:      before.Binary,
				BeforeKind:  before.Kind,
				BeforeMode:  before.Mode,
				BeforeDig:   before.Digest,
				BeforeLink:  before.LinkTarget,
				BeforeBytes: before.Content,
			})
		default:
			if before.Kind == after.Kind && before.Digest == after.Digest && before.Mode == after.Mode {
				continue
			}
			kind := ChangeModify
			switch {
			case before.Kind != after.Kind:
				kind = ChangeTypeChange
			case after.Kind == KindSymlink:
				kind = ChangeSymlink
			case before.Digest == after.Digest && before.Mode != after.Mode:
				kind = ChangeModeChange
			}
			others = append(others, FileChange{
				Kind:        kind,
				Path:        rel,
				Binary:      before.Binary || after.Binary,
				BeforeKind:  before.Kind,
				AfterKind:   after.Kind,
				BeforeMode:  before.Mode,
				AfterMode:   after.Mode,
				BeforeDig:   before.Digest,
				AfterDig:    after.Digest,
				BeforeLink:  before.LinkTarget,
				AfterLink:   after.LinkTarget,
				BeforeBytes: before.Content,
				AfterBytes:  after.Content,
			})
		}
	}

	// Pair pure Delete + Add entries with identical digests into Rename entries.
	delByDig := make(map[string][]int)
	for i, d := range deleted {
		if d.BeforeKind == KindFile && d.BeforeDig != "" {
			delByDig[d.BeforeDig] = append(delByDig[d.BeforeDig], i)
		}
	}
	usedDel := make(map[int]bool)
	var changes []FileChange
	changes = append(changes, others...)
	for _, a := range added {
		if a.AfterKind == KindFile {
			if idxs := delByDig[a.AfterDig]; len(idxs) > 0 {
				di := idxs[0]
				delByDig[a.AfterDig] = idxs[1:]
				usedDel[di] = true
				d := deleted[di]
				changes = append(changes, FileChange{
					Kind:        ChangeRename,
					OldPath:     d.Path,
					Path:        a.Path,
					Binary:      a.Binary,
					BeforeKind:  d.BeforeKind,
					AfterKind:   a.AfterKind,
					BeforeMode:  d.BeforeMode,
					AfterMode:   a.AfterMode,
					BeforeDig:   d.BeforeDig,
					AfterDig:    a.AfterDig,
					BeforeBytes: d.BeforeBytes,
					AfterBytes:  a.AfterBytes,
				})
				continue
			}
		}
		changes = append(changes, a)
	}
	for i, d := range deleted {
		if !usedDel[i] {
			changes = append(changes, d)
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].Path != changes[j].Path {
			return changes[i].Path < changes[j].Path
		}
		return changes[i].Kind < changes[j].Kind
	})

	return &PatchSet{
		BaselineID:  baseline.ID,
		CandidateID: candidateID,
		Changes:     changes,
	}, nil
}

func stateFromBaseline(ctx context.Context, b *Baseline, rel string) (FileState, bool, error) {
	if f, ok := b.Files[rel]; ok {
		if f.Deleted {
			return FileState{}, false, nil
		}
		return f, true, nil
	}
	// Fall back to the git object in BaseCommit for clean tracked paths.
	lsOut, err := gitOutput(ctx, b.RepoRoot, "--literal-pathspecs", "ls-tree", b.BaseCommit, "--", rel)
	if err != nil {
		return FileState{}, false, err
	}
	lsOut = strings.TrimSpace(lsOut)
	if lsOut == "" {
		return FileState{}, false, nil
	}
	fields := strings.Fields(lsOut)
	if len(fields) < 3 {
		return FileState{}, false, nil
	}
	gitMode := fields[0]
	data, err := gitOutputBytes(ctx, b.RepoRoot, "show", b.BaseCommit+":"+rel)
	if err != nil {
		return FileState{}, false, err
	}
	if gitMode == "120000" {
		target := string(data)
		sum := sha256.Sum256([]byte("symlink:" + target))
		return FileState{
			RelPath:    rel,
			Kind:       KindSymlink,
			Mode:       0o777,
			Digest:     hex.EncodeToString(sum[:]),
			LinkTarget: target,
			Size:       int64(len(target)),
		}, true, nil
	}
	perm := os.FileMode(0o644)
	if gitMode == "100755" {
		perm = 0o755
	}
	sum := sha256.Sum256(data)
	return FileState{
		RelPath: rel,
		Kind:    KindFile,
		Mode:    perm,
		Digest:  hex.EncodeToString(sum[:]),
		Size:    int64(len(data)),
		Binary:  isBinaryBytes(data),
		Content: data,
	}, true, nil
}

func stateFromDisk(root, rel string) (FileState, bool, error) {
	abs := filepath.Join(root, filepath.FromSlash(rel))
	st, err := os.Lstat(abs)
	if errors.Is(err, os.ErrNotExist) {
		return FileState{}, false, nil
	}
	if err != nil {
		return FileState{}, false, fmt.Errorf("workspace: lstat %s: %w", rel, err)
	}
	if st.IsDir() {
		return FileState{}, false, nil
	}
	fs, err := readFileState(rel, abs, st)
	if err != nil {
		return FileState{}, false, err
	}
	return fs, true, nil
}
