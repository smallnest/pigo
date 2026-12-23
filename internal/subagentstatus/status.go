// Package subagentstatus keeps a queryable snapshot of the sub-agents a pigo
// process has dispatched. The runtime's task tool records each child's start,
// current activity and end here; the snapshot is written as JSON under
// $PIGO_HOME/subagents so external tools (such as Hyla's Subagents panel) can
// read it without attaching to the pigo process.
//
// The snapshot path is keyed by the pigo process id, so nested or concurrent
// pigo processes never clobber each other; each snapshot records its Hyla pane
// when HYLA_PANE is set. Each sub-agent record uses Hyla's subagent field names
// (id, type, task, tool, start, end, state) so a consumer can pass the records
// through directly.
package subagentstatus

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// SnapshotVersion is the schema version written in each snapshot file.
	SnapshotVersion = 1
	// MaxSubagents bounds a snapshot to the newest entries, keeping running
	// sub-agents and the ones that ended last.
	MaxSubagents = 24
	maxTaskRunes = 120
)

// Sub-agent states, matching Hyla's timeline states.
const (
	StateRunning = "running"
	StateDone    = "done"
	StateFailed  = "failed"
)

// Subagent is one dispatched sub-agent. JSON field names follow Hyla's
// proto.Subagent so a consumer can forward the object as-is.
type Subagent struct {
	ID     string `json:"id"`
	Type   string `json:"type,omitempty"`
	Task   string `json:"task,omitempty"`
	Model  string `json:"model,omitempty"`
	Tool   string `json:"tool,omitempty"`
	Turn   string `json:"turn,omitempty"`
	Path   string `json:"path,omitempty"`
	Start  int64  `json:"start"`
	End    int64  `json:"end,omitempty"`
	State  string `json:"state"`
	Tokens int    `json:"tokens,omitempty"`
}

// Snapshot is the persisted state of one pigo process.
type Snapshot struct {
	Version   int        `json:"version"`
	PID       int        `json:"pid"`
	Pane      string     `json:"pane,omitempty"`
	Session   string     `json:"session,omitempty"`
	Dir       string     `json:"dir,omitempty"`
	Updated   int64      `json:"updated"`
	Subagents []Subagent `json:"subagents"`
}

// Options configures a Tracker. Zero values are resolved from the environment:
// Path from PIGO_HOME/HYLA_PANE and PID from the current process.
type Options struct {
	Path    string
	Pane    string
	Session string
	Dir     string
	PID     int
	Now     func() time.Time
}

// Tracker records sub-agent lifecycle events for one pigo process and writes
// them atomically to its snapshot file. Methods are safe for concurrent use:
// parallel task calls update the same tracker from several goroutines.
type Tracker struct {
	mu      sync.Mutex
	path    string
	pane    string
	session string
	dir     string
	pid     int
	now     func() time.Time
	subs    map[string]*Subagent
}

// TrackerFromContext returns the tracker carried by ctx, or nil when none is
// attached. The runtime loop attaches the run's tracker to tool execution
// contexts.
func TrackerFromContext(ctx context.Context) *Tracker {
	t, _ := ctx.Value(trackerKey{}).(*Tracker)
	return t
}

type trackerKey struct{}

// WithTracker returns a child context carrying tracker for tool execution.
func WithTracker(ctx context.Context, tracker *Tracker) context.Context {
	if tracker == nil {
		return ctx
	}
	return context.WithValue(ctx, trackerKey{}, tracker)
}

// HomeDir returns pigo's home directory: $PIGO_HOME, or ~/.pigo when unset.
func HomeDir() string {
	if dir := os.Getenv("PIGO_HOME"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".pigo")
}

// Dir returns the directory holding sub-agent snapshots:
// $PIGO_HOME/subagents, or ~/.pigo/subagents when PIGO_HOME is unset. It
// returns "" when neither the environment nor the user home can be resolved.
func Dir() string {
	home := HomeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, "subagents")
}

// New returns a tracker for the current pigo process/session. The snapshot
// file is created lazily on the first sub-agent event; Close removes it.
func New(sessionID, dir string) *Tracker {
	return NewWithOptions(Options{
		Pane:    os.Getenv("HYLA_PANE"),
		Session: sessionID,
		Dir:     dir,
	})
}

// NewWithOptions returns a tracker with explicit identity fields. Empty Path
// is resolved under Dir() using Pane, else PID.
func NewWithOptions(opts Options) *Tracker {
	pid := opts.PID
	if pid == 0 {
		pid = os.Getpid()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	path := opts.Path
	if path == "" {
		if dir := Dir(); dir != "" {
			path = filepath.Join(dir, fmt.Sprintf("pid-%d.json", pid))
		}
	}
	return &Tracker{
		path:    path,
		pane:    strings.TrimSpace(opts.Pane),
		session: opts.Session,
		dir:     opts.Dir,
		pid:     pid,
		now:     now,
		subs:    make(map[string]*Subagent),
	}
}

// Path returns the snapshot file path ("" when no directory could be resolved).
func (t *Tracker) Path() string {
	if t == nil {
		return ""
	}
	return t.path
}

// SetSession updates the session id recorded in subsequent snapshots. It is
// called at the start of each run so a session switch is reflected without
// rewriting the file immediately.
func (t *Tracker) SetSession(id string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.session = id
	t.mu.Unlock()
}

// Start records a newly dispatched sub-agent as running.
func (t *Tracker) Start(id, typ, task string) {
	if t == nil || id == "" {
		return
	}
	t.mu.Lock()
	now := t.now().UnixMilli()
	t.subs[id] = &Subagent{
		ID:    id,
		Type:  typ,
		Task:  oneLine(task, maxTaskRunes),
		Tool:  "Starting",
		Start: now,
		State: StateRunning,
	}
	t.pruneLocked()
	t.writeLocked()
	t.mu.Unlock()
}

// SetModel records the LLM model id running a sub-agent or worker and writes
// the snapshot if it changed.
func (t *Tracker) SetModel(id, model string) {
	if t == nil || id == "" || model == "" {
		return
	}
	t.mu.Lock()
	s, ok := t.subs[id]
	if ok && s.Model != model {
		s.Model = model
		t.writeLocked()
	}
	t.mu.Unlock()
}

// Update refreshes a running sub-agent's current activity and token estimate.
func (t *Tracker) Update(id, activity string, tokens int) {
	if t == nil || id == "" {
		return
	}
	t.mu.Lock()
	s, ok := t.subs[id]
	if !ok {
		s = &Subagent{ID: id, Start: t.now().UnixMilli(), State: StateRunning}
		t.subs[id] = s
	}
	changed := false
	if activity != "" {
		act := oneLine(activity, maxTaskRunes)
		if s.Tool != act {
			s.Tool = act
			changed = true
		}
	}
	if s.Tokens != tokens {
		s.Tokens = tokens
		changed = true
	}
	if changed {
		t.pruneLocked()
		t.writeLocked()
	}
	t.mu.Unlock()
}

// Finish marks a sub-agent done or failed and clears its current activity.
func (t *Tracker) Finish(id string, failed bool) {
	if t == nil || id == "" {
		return
	}
	t.mu.Lock()
	s, ok := t.subs[id]
	if ok {
		if failed {
			s.State = StateFailed
		} else {
			s.State = StateDone
		}
		s.End = t.now().UnixMilli()
		s.Tool = ""
		t.writeLocked()
	}
	t.mu.Unlock()
}

// Snapshot returns a sorted copy of the tracker's current state.
func (t *Tracker) Snapshot() Snapshot {
	if t == nil {
		return Snapshot{Version: SnapshotVersion}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.snapshotLocked()
}

func (t *Tracker) snapshotLocked() Snapshot {
	snap := Snapshot{
		Version:   SnapshotVersion,
		PID:       t.pid,
		Pane:      t.pane,
		Session:   t.session,
		Dir:       t.dir,
		Updated:   t.now().UnixMilli(),
		Subagents: make([]Subagent, 0, len(t.subs)),
	}
	for _, s := range t.subs {
		snap.Subagents = append(snap.Subagents, *s)
	}
	sort.SliceStable(snap.Subagents, func(i, j int) bool {
		a, b := snap.Subagents[i], snap.Subagents[j]
		ra, rb := a.State == StateRunning, b.State == StateRunning
		if ra != rb {
			return ra
		}
		if a.Start != b.Start {
			return a.Start > b.Start
		}
		return a.Task < b.Task
	})
	return snap
}

func (t *Tracker) pruneLocked() {
	for len(t.subs) > MaxSubagents {
		var oldestID string
		var oldestEnd int64
		for id, s := range t.subs {
			if s.State == StateRunning {
				continue
			}
			if oldestID == "" || s.End < oldestEnd {
				oldestID, oldestEnd = id, s.End
			}
		}
		if oldestID == "" {
			return
		}
		delete(t.subs, oldestID)
	}
}

func (t *Tracker) writeLocked() {
	if t.path == "" {
		return
	}
	data, err := json.MarshalIndent(t.snapshotLocked(), "", "  ")
	if err != nil {
		return
	}
	data = append(data, '\n')
	dir := filepath.Dir(t.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".subagents-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	if err := os.Rename(tmpName, t.path); err != nil {
		return
	}
	cleanup = false
}

// Close removes the snapshot file so a cleanly exited process leaves no stale
// sub-agent list behind.
func (t *Tracker) Close() {
	if t == nil || t.path == "" {
		return
	}
	t.mu.Lock()
	path := t.path
	t.path = ""
	t.mu.Unlock()
	_ = os.Remove(path)
}

// LoadDir reads all valid snapshot files under Dir(), newest first.
func LoadDir() ([]Snapshot, error) {
	return loadDir(Dir())
}

func loadDir(dir string) ([]Snapshot, error) {
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Snapshot
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		snap, err := LoadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		out = append(out, snap)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Updated > out[j].Updated })
	return out, nil
}

// LoadFile reads one snapshot file.
func LoadFile(path string) (Snapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Snapshot{}, err
	}
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return Snapshot{}, err
	}
	if snap.Subagents == nil {
		snap.Subagents = []Subagent{}
	}
	return snap, nil
}

// oneLine collapses whitespace to single spaces and truncates to max runes.
func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}
