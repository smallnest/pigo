// This file implements FileSnapshotRecorder, the edit-rewind journal backing the
// /rewind command. Before the write and edit tools mutate a file they call
// Record(absPath), which captures the file's prior content (or notes that it did
// not exist). Snapshots accumulate per turn; Commit groups the turn's snapshots
// into a RestorePoint tagged with the conversation leaf that preceded the turn.
// Restore replays a suffix of the restore points in reverse to roll the working
// tree back to an earlier state, mirroring Claude Code's Esc-Esc rewind. The
// journal is in-memory and scoped to the running session; write/edit mutations
// are captured via pre-mutation file snapshots, and foreground bash mutations
// inside a git repository are captured via shadow-index git trees (never
// touching the user's real .git/index or commit history).
package agenttool

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// snapshotMaxBytes caps how large a file may be for its prior content to be held
// in the rewind journal. A file above this is still recorded (so rewind knows it
// changed) but its content is not retained, and rewind reports it as skipped
// rather than clobbering it with stale bytes.
const snapshotMaxBytes = 16 * 1024 * 1024

// fileSnapshot is the pre-mutation state of a single file: its content before the
// first write/edit of a turn, or a marker that it did not yet exist (so rewind
// deletes it). TooLarge marks a file that exceeded snapshotMaxBytes, whose
// content was not retained.
type fileSnapshot struct {
	Path       string
	Existed    bool
	TooLarge   bool
	StatFailed bool
	StatErr    string
	Content    []byte
}

// RestorePoint is one turn's worth of file snapshots (and optional git
// shadow-index state for bash mutations) plus the conversation leaf that
// preceded the turn. Rewinding to it restores every file to its pre-turn state
// and moves the active conversation leaf back to LeafID.
type RestorePoint struct {
	Seq             int
	Time            time.Time
	LeafID          string
	Label           string
	Snapshots       []fileSnapshot
	GitRoot         string
	GitBaseTree     string
	GitChangedPaths []string
}

// FileCount returns the number of unique files touched by this restore point
// across both write/edit snapshots and git shadow-index diffs.
func (p RestorePoint) FileCount() int {
	seen := make(map[string]struct{}, len(p.Snapshots)+len(p.GitChangedPaths))
	for _, s := range p.Snapshots {
		seen[filepath.Clean(s.Path)] = struct{}{}
	}
	for _, rel := range p.GitChangedPaths {
		if p.GitRoot != "" {
			seen[filepath.Clean(filepath.Join(p.GitRoot, filepath.FromSlash(rel)))] = struct{}{}
		} else {
			seen[rel] = struct{}{}
		}
	}
	return len(seen)
}

// FileSnapshotRecorder captures prior file content before write/edit mutations
// and optional git shadow-index tree snapshots around foreground bash commands,
// grouping them into per-turn RestorePoints. Its methods are safe for
// concurrent use.
type FileSnapshotRecorder struct {
	mu           sync.Mutex
	pending      map[string]fileSnapshot // absolute path -> first snapshot this turn
	order        []string                // first-touch order within the turn
	points       []RestorePoint
	nextSeq      int
	gitRoot      string
	turnBaseTree string
}

// NewFileSnapshotRecorder returns an empty recorder ready to record the first
// turn's mutations.
func NewFileSnapshotRecorder() *FileSnapshotRecorder {
	return &FileSnapshotRecorder{pending: map[string]fileSnapshot{}, nextSeq: 1}
}

// EnableGit activates shadow-index git snapshots for foreground bash commands
// when dir lies inside a git work tree. Returns true when enabled.
func (r *FileSnapshotRecorder) EnableGit(dir string) bool {
	if r == nil || strings.TrimSpace(dir) == "" {
		return false
	}
	cmd := exec.Command("git", "rev-parse", "--show-toplevel")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	root := strings.TrimSpace(string(out))
	if root == "" {
		return false
	}
	r.mu.Lock()
	r.gitRoot = filepath.Clean(root)
	r.mu.Unlock()
	return true
}

// GitRoot returns the detected git work-tree root, or "" when git snapshots
// are inactive.
func (r *FileSnapshotRecorder) GitRoot() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gitRoot
}

// BeforeBash captures the current git shadow-index tree before a foreground
// bash command runs, storing the turn's earliest baseline if unset. Returns ""
// when git snapshots are inactive or capture fails.
func (r *FileSnapshotRecorder) BeforeBash() string {
	root := r.GitRoot()
	if root == "" {
		return ""
	}
	tree, err := captureGitTree(root)
	if err != nil {
		return ""
	}
	r.mu.Lock()
	if r.turnBaseTree == "" {
		r.turnBaseTree = tree
	}
	r.mu.Unlock()
	return tree
}

// AfterBash captures the git shadow-index tree after a foreground bash command
// completes and returns repo-relative slash paths that changed since beforeTree.
func (r *FileSnapshotRecorder) AfterBash(beforeTree string) []string {
	changed, _ := r.AfterBashWithDiff(beforeTree, 0)
	return changed
}

// AfterBashWithDiff captures the git shadow-index tree after a foreground bash
// command completes, returning changed repo-relative slash paths and (when
// maxDiffBytes > 0) a bounded unified diff between beforeTree and afterTree.
func (r *FileSnapshotRecorder) AfterBashWithDiff(beforeTree string, maxDiffBytes int) (changed []string, diff string) {
	if beforeTree == "" {
		return nil, ""
	}
	root := r.GitRoot()
	if root == "" {
		return nil, ""
	}
	afterTree, err := captureGitTree(root)
	if err != nil || afterTree == beforeTree {
		return nil, ""
	}
	changed, err = gitDiffTreePaths(root, beforeTree, afterTree)
	if err != nil || len(changed) == 0 {
		return nil, ""
	}
	if maxDiffBytes > 0 {
		diff = gitDiffTreePatch(root, beforeTree, afterTree, maxDiffBytes)
	}
	return changed, diff
}

func gitDiffTreePatch(repoRoot, fromTree, toTree string, maxBytes int) string {
	cmd := exec.Command("git", "diff-tree", "-p", "--no-color", "--no-ext-diff", fromTree, toTree)
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return ""
	}
	if len(out) <= maxBytes {
		return string(out)
	}
	cut := bytes.LastIndexByte(out[:maxBytes], '\n')
	if cut <= 0 {
		cut = maxBytes
	}
	return string(out[:cut]) + "\n... (diff truncated)"
}

// Record captures the current on-disk state of absPath before it is mutated. Only
// the first call for a given path within a turn is retained, so the snapshot
// reflects the state at the turn's start (later mutations in the same turn are
// rolled back to that same baseline). A nil recorder is a no-op, so tools can
// hold an always-safe optional handle.
func (r *FileSnapshotRecorder) Record(absPath string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, seen := r.pending[absPath]; seen {
		return
	}
	snap := fileSnapshot{Path: absPath}
	info, err := os.Stat(absPath)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// File did not exist before this turn: rewind deletes it.
		snap.Existed = false
	case err != nil:
		// Preserve non-ENOENT stat failures (e.g. permission denied, I/O error)
		// instead of misclassifying the file as newly created and deleting it.
		snap.StatFailed = true
		snap.StatErr = err.Error()
	case info.IsDir():
		// A directory is never written by the file tools; skip content capture.
		snap.Existed = true
		snap.TooLarge = true
	case info.Size() > snapshotMaxBytes:
		snap.Existed = true
		snap.TooLarge = true
	default:
		data, readErr := os.ReadFile(absPath)
		if readErr != nil {
			snap.Existed = true
			snap.TooLarge = true
		} else {
			snap.Existed = true
			snap.Content = data
		}
	}
	r.pending[absPath] = snap
	r.order = append(r.order, absPath)
}

// Commit closes the current turn: if any files were recorded (via write/edit
// snapshots or git shadow-index changes from bash) it appends a RestorePoint
// tagged with leafID and label, then clears the pending buffer. A turn that
// mutated no files creates no restore point. It reports whether a restore point
// was created.
func (r *FileSnapshotRecorder) Commit(leafID, label string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	snaps := make([]fileSnapshot, 0, len(r.order))
	for _, p := range r.order {
		snaps = append(snaps, r.pending[p])
	}
	baseTree := r.turnBaseTree
	gitRoot := r.gitRoot
	r.pending = map[string]fileSnapshot{}
	r.order = nil
	r.turnBaseTree = ""
	r.mu.Unlock()

	var gitChanged []string
	var recordedTree string
	if baseTree != "" && gitRoot != "" {
		if curTree, err := captureGitTree(gitRoot); err == nil && curTree != baseTree {
			if changed, derr := gitDiffTreePaths(gitRoot, baseTree, curTree); derr == nil && len(changed) > 0 {
				gitChanged = changed
				recordedTree = baseTree
			}
		}
	}
	if len(snaps) == 0 && len(gitChanged) == 0 {
		return false
	}

	r.mu.Lock()
	r.points = append(r.points, RestorePoint{
		Seq:             r.nextSeq,
		Time:            time.Now().UTC(),
		LeafID:          leafID,
		Label:           label,
		Snapshots:       snaps,
		GitRoot:         gitRoot,
		GitBaseTree:     recordedTree,
		GitChangedPaths: gitChanged,
	})
	r.nextSeq++
	r.mu.Unlock()
	return true
}

// Points returns a copy of the committed restore points, oldest first.
func (r *FileSnapshotRecorder) Points() []RestorePoint {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]RestorePoint, len(r.points))
	copy(out, r.points)
	return out
}

// Restore rolls the working tree back to the state before the restore point at
// index idx (0-based into the Points slice). It replays that point and every
// later point in reverse, restoring each file's prior content (or deleting files
// that did not exist), then drops those points from the journal so the next
// rewind starts from the new tip. It returns the conversation leaf to switch to
// (the target point's LeafID), the list of restored file paths, and any
// non-fatal warnings (e.g. files skipped because they were too large or a
// restore write failed).
func (r *FileSnapshotRecorder) Restore(idx int) (leafID string, restored []string, warnings []string, err error) {
	if r == nil {
		return "", nil, nil, fmt.Errorf("no restore points")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if idx < 0 || idx >= len(r.points) {
		return "", nil, nil, fmt.Errorf("restore point %d out of range (have %d)", idx+1, len(r.points))
	}
	leafID = r.points[idx].LeafID

	applied := map[string]bool{}
	hadHardFailure := false

	// If any point from idx onward recorded a git shadow-index baseline, restore
	// the working tree against the earliest baseline tree first.
	var gitRoot, targetTree string
	gitPathSet := map[string]struct{}{}
	for i := idx; i < len(r.points); i++ {
		pt := r.points[i]
		if targetTree == "" && pt.GitBaseTree != "" && pt.GitRoot != "" {
			gitRoot = pt.GitRoot
			targetTree = pt.GitBaseTree
		}
		for _, rel := range pt.GitChangedPaths {
			gitPathSet[rel] = struct{}{}
		}
	}
	if targetTree != "" && gitRoot != "" {
		if curTree, err := captureGitTree(gitRoot); err != nil {
			warnings = append(warnings, fmt.Sprintf("git snapshot failed: %v", err))
			hadHardFailure = true
		} else {
			if diffPaths, derr := gitDiffTreePaths(gitRoot, targetTree, curTree); derr == nil {
				for _, rel := range diffPaths {
					gitPathSet[rel] = struct{}{}
				}
			} else {
				warnings = append(warnings, fmt.Sprintf("git diff-tree failed: %v", derr))
				hadHardFailure = true
			}
			paths := make([]string, 0, len(gitPathSet))
			for rel := range gitPathSet {
				paths = append(paths, rel)
			}
			sort.Strings(paths)
			gRestored, gWarnings, gFail := gitRestoreFromTree(gitRoot, targetTree, paths)
			warnings = append(warnings, gWarnings...)
			if gFail {
				hadHardFailure = true
			}
			for _, abs := range gRestored {
				applied[filepath.Clean(abs)] = true
				restored = append(restored, abs)
			}
		}
	}

	// A file touched across several turns must end at its OLDEST (pre-target)
	// baseline. Iterate points oldest→newest and keep only the first snapshot seen
	// for each path, skipping paths already restored via git shadow-index.
	for i := idx; i < len(r.points); i++ {
		for _, s := range r.points[i].Snapshots {
			cleanPath := filepath.Clean(s.Path)
			if applied[cleanPath] {
				continue
			}
			applied[cleanPath] = true
			w, hardFail := applySnapshot(s)
			if w != "" {
				warnings = append(warnings, w)
				if hardFail {
					hadHardFailure = true
				}
				continue
			}
			restored = append(restored, s.Path)
		}
	}

	// Retain restore points when any real filesystem failure occurred so the user
	// does not silently lose recovery history after a partial rewind.
	if hadHardFailure {
		return leafID, restored, warnings, fmt.Errorf("restore incomplete (%d error(s)); restore points were retained", len(warnings))
	}

	r.points = r.points[:idx]
	if len(r.points) > 0 {
		r.nextSeq = r.points[len(r.points)-1].Seq + 1
	} else {
		r.nextSeq = 1
	}
	return leafID, restored, warnings, nil
}

// applySnapshot restores one file to its recorded prior state: rewrite the prior
// content, or delete the file if it did not exist before. It returns a warning
// string and whether the failure was a hard filesystem error (as opposed to an
// informational skip such as TooLarge).
func applySnapshot(s fileSnapshot) (string, bool) {
	if s.StatFailed {
		return fmt.Sprintf("%s: skipped (stat failed before edit: %s)", s.Path, s.StatErr), true
	}
	if s.TooLarge {
		return fmt.Sprintf("%s: skipped (too large to snapshot; left unchanged)", s.Path), false
	}
	if !s.Existed {
		if err := os.Remove(s.Path); err != nil && !os.IsNotExist(err) {
			return fmt.Sprintf("%s: could not delete: %v", s.Path, err), true
		}
		return "", false
	}
	if err := os.WriteFile(s.Path, s.Content, filePerm); err != nil {
		return fmt.Sprintf("%s: could not restore: %v", s.Path, err), true
	}
	return "", false
}

// withShadowIndex runs fn with a temporary GIT_INDEX_FILE so shadow-index
// operations never touch the user's real .git/index.
func withShadowIndex(fn func(env []string) error) error {
	tmpDir, err := os.MkdirTemp("", "pigo-idx-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	// Do not pre-create the file; git treats an empty 0-byte index as corrupt.
	idxPath := filepath.Join(tmpDir, "index")
	env := append(os.Environ(), "GIT_INDEX_FILE="+idxPath)
	return fn(env)
}

func captureGitTree(repoRoot string) (string, error) {
	var tree string
	err := withShadowIndex(func(env []string) error {
		add := exec.Command("git", "add", "-A")
		add.Dir = repoRoot
		add.Env = env
		if out, err := add.CombinedOutput(); err != nil {
			return fmt.Errorf("git add -A: %w: %s", err, strings.TrimSpace(string(out)))
		}
		wt := exec.Command("git", "write-tree")
		wt.Dir = repoRoot
		wt.Env = env
		out, err := wt.Output()
		if err != nil {
			return fmt.Errorf("git write-tree: %w", err)
		}
		tree = strings.TrimSpace(string(out))
		return nil
	})
	return tree, err
}

func parseNULPaths(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	parts := bytes.Split(data, []byte{0})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if len(p) > 0 {
			out = append(out, string(p))
		}
	}
	return out
}

func gitDiffTreePaths(repoRoot, fromTree, toTree string) ([]string, error) {
	cmd := exec.Command("git", "diff-tree", "-r", "--name-only", "-z", fromTree, toTree)
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return parseNULPaths(out), nil
}

func gitTreeFileSet(repoRoot, tree string) (map[string]struct{}, error) {
	cmd := exec.Command("git", "ls-tree", "-r", "--name-only", "-z", tree)
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	paths := parseNULPaths(out)
	set := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		set[p] = struct{}{}
	}
	return set, nil
}

func gitRestoreFromTree(gitRoot, targetTree string, paths []string) (restored []string, warnings []string, hardFail bool) {
	if len(paths) == 0 {
		return nil, nil, false
	}
	existing, err := gitTreeFileSet(gitRoot, targetTree)
	if err != nil {
		return nil, []string{fmt.Sprintf("git ls-tree failed: %v", err)}, true
	}
	var toCheckout []string
	var toDelete []string
	for _, rel := range paths {
		if _, ok := existing[rel]; ok {
			toCheckout = append(toCheckout, rel)
		} else {
			toDelete = append(toDelete, rel)
		}
	}
	for _, rel := range toDelete {
		abs := filepath.Clean(filepath.Join(gitRoot, filepath.FromSlash(rel)))
		if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
			warnings = append(warnings, fmt.Sprintf("%s: could not delete: %v", abs, err))
			hardFail = true
			continue
		}
		restored = append(restored, abs)
	}
	if len(toCheckout) > 0 {
		err := withShadowIndex(func(env []string) error {
			rt := exec.Command("git", "read-tree", targetTree)
			rt.Dir = gitRoot
			rt.Env = env
			if out, err := rt.CombinedOutput(); err != nil {
				return fmt.Errorf("git read-tree: %w: %s", err, strings.TrimSpace(string(out)))
			}
			var stdin bytes.Buffer
			for _, rel := range toCheckout {
				stdin.WriteString(rel)
				stdin.WriteByte(0)
			}
			co := exec.Command("git", "checkout-index", "-f", "--stdin", "-z")
			co.Dir = gitRoot
			co.Env = env
			co.Stdin = &stdin
			if out, err := co.CombinedOutput(); err != nil {
				return fmt.Errorf("git checkout-index: %w: %s", err, strings.TrimSpace(string(out)))
			}
			return nil
		})
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("git restore failed: %v", err))
			hardFail = true
		} else {
			for _, rel := range toCheckout {
				restored = append(restored, filepath.Clean(filepath.Join(gitRoot, filepath.FromSlash(rel))))
			}
		}
	}
	return restored, warnings, hardFail
}
