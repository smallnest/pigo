package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smallnest/pigo/internal/agenttool"
)

// Candidate is an isolated git worktree derived from a frozen Baseline with its
// own WorkspaceContext and BashJobStore so destroying it cleanly terminates
// every background process it spawned (invariant I6).
type Candidate struct {
	ID         string
	BaselineID string
	Dir        string
	Ctx        context.Context
	Cancel     context.CancelFunc
	Jobs       *agenttool.BashJobStore
	SnapshotID string
	Patch      *PatchSet

	mu        sync.Mutex
	accepting bool
	destroyed bool
	onClose   []func()
}

// RegisterCleanup registers a hook (for example, closing an LSP client or file
// watcher) invoked during Destroy after background jobs stop.
func (c *Candidate) RegisterCleanup(fn func()) {
	if c == nil || fn == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onClose = append(c.onClose, fn)
}

// Accepting reports whether the candidate still accepts new work.
func (c *Candidate) Accepting() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.accepting && !c.destroyed
}

// Manager creates, freezes, and destroys candidate worktrees derived from a
// single immutable Baseline (invariants I1 and I6).
type Manager struct {
	BaseDir  string
	Baseline *Baseline

	mu         sync.Mutex
	candidates map[string]*Candidate
	seq        atomic.Int64
}

// NewManager constructs a Manager bound to baseline. When baseDir is empty,
// candidates are created under a temporary directory managed by the caller or
// removed on Destroy.
func NewManager(baseline *Baseline, baseDir string) *Manager {
	if baseDir == "" {
		baseDir = filepath.Join(os.TempDir(), "pigo-workspaces")
	}
	return &Manager{
		BaseDir:    baseDir,
		Baseline:   baseline,
		candidates: make(map[string]*Candidate),
	}
}

// CreateCandidate checks out a detached git worktree at Baseline.BaseCommit and
// overlays Baseline.Files (dirty + selected untracked state).
func (m *Manager) CreateCandidate(ctx context.Context, label string) (*Candidate, error) {
	if m == nil || m.Baseline == nil {
		return nil, fmt.Errorf("workspace: manager has no baseline")
	}
	if err := os.MkdirAll(m.BaseDir, 0o700); err != nil {
		return nil, fmt.Errorf("workspace: mkdir base dir: %w", err)
	}
	id := fmt.Sprintf("cand-%d-%s", m.seq.Add(1), sanitizeLabel(label))
	dir := filepath.Join(m.BaseDir, m.Baseline.ID+"-"+id)
	if _, err := gitOutput(ctx, m.Baseline.RepoRoot, "worktree", "add", "--detach", dir, m.Baseline.BaseCommit); err != nil {
		return nil, fmt.Errorf("workspace: create worktree: %w", err)
	}
	if err := applyBaselineOverlay(m.Baseline, dir); err != nil {
		_, _ = gitOutput(context.Background(), m.Baseline.RepoRoot, "worktree", "remove", "--force", dir)
		_ = os.RemoveAll(dir)
		return nil, err
	}

	wsCtx, wsCancel := context.WithCancel(context.Background())
	cand := &Candidate{
		ID:         id,
		BaselineID: m.Baseline.ID,
		Dir:        dir,
		Ctx:        wsCtx,
		Cancel:     wsCancel,
		Jobs:       agenttool.NewBashJobStoreWithContext(wsCtx),
		accepting:  true,
	}
	m.mu.Lock()
	m.candidates[id] = cand
	m.mu.Unlock()
	return cand, nil
}

// FreezeCandidate computes the PatchSet (Candidate - Baseline) and assigns a
// deterministic SnapshotID bound to that exact candidate state (invariant I2).
func (m *Manager) FreezeCandidate(ctx context.Context, cand *Candidate) (*PatchSet, string, error) {
	if cand == nil {
		return nil, "", fmt.Errorf("workspace: nil candidate")
	}
	ps, err := DiffAgainstBaseline(ctx, m.Baseline, cand.Dir, cand.ID)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256([]byte(m.Baseline.ID + ":" + cand.ID + ":" + ps.Digest()))
	snapID := "snap-" + hex.EncodeToString(sum[:])[:12]

	cand.mu.Lock()
	cand.Patch = ps
	cand.SnapshotID = snapID
	cand.mu.Unlock()
	return ps, snapID, nil
}

// Destroy shuts down a candidate strictly in the v2 §4.4 order:
//  1. Stop accepting new work.
//  2. Cancel the workspace context (stopping workers).
//  3. Kill and wait for all workspace-owned background jobs.
//  4. Run registered cleanup hooks (LSP, file watchers).
//  5. Remove the git worktree and directory.
func (m *Manager) Destroy(ctx context.Context, cand *Candidate) error {
	if cand == nil {
		return nil
	}
	cand.mu.Lock()
	if cand.destroyed {
		cand.mu.Unlock()
		return nil
	}
	cand.accepting = false
	cand.destroyed = true
	cleanups := append(([]func())(nil), cand.onClose...)
	cand.onClose = nil
	cand.mu.Unlock()

	if cand.Cancel != nil {
		cand.Cancel()
	}

	waitCtx := ctx
	if waitCtx == nil {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	if cand.Jobs != nil {
		cand.Jobs.KillAndWait(waitCtx)
	}

	for _, fn := range cleanups {
		fn()
	}

	_, _ = gitOutput(context.Background(), m.Baseline.RepoRoot, "worktree", "remove", "--force", cand.Dir)
	_ = os.RemoveAll(cand.Dir)
	_, _ = gitOutput(context.Background(), m.Baseline.RepoRoot, "worktree", "prune")

	m.mu.Lock()
	delete(m.candidates, cand.ID)
	m.mu.Unlock()
	return nil
}

// DestroyAll terminates and cleans up every active candidate managed by m.
func (m *Manager) DestroyAll(ctx context.Context) {
	if m == nil {
		return
	}
	m.mu.Lock()
	all := make([]*Candidate, 0, len(m.candidates))
	for _, c := range m.candidates {
		all = append(all, c)
	}
	m.mu.Unlock()
	for _, c := range all {
		_ = m.Destroy(ctx, c)
	}
}

func sanitizeLabel(s string) string {
	if s == "" {
		return "c"
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s) && len(out) < 20; i++ {
		ch := s[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			out = append(out, ch)
		}
	}
	if len(out) == 0 {
		return "c"
	}
	return string(out)
}
