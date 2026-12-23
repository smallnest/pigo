package swarm

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/runtime"
	"github.com/smallnest/pigo/internal/subagentstatus"
)

// WorkerState represents a worker's lifecycle state in the swarm roster.
type WorkerState string

const (
	WorkerWorking WorkerState = "working"
	WorkerWaiting WorkerState = "waiting"
	WorkerFailed  WorkerState = "failed"
	WorkerKilled  WorkerState = "killed"
)

// BoardEntry is one immutable message on the swarm's shared message board.
type BoardEntry struct {
	Seq     int       `json:"seq"`
	At      time.Time `json:"at"`
	From    string    `json:"from"`
	To      string    `json:"to,omitempty"`
	Kind    string    `json:"kind"` // "brief", "result", "error", "model", "kill", "note"
	Content string    `json:"content"`
}

// WorkerSnapshot is a read-only view of a worker's state for status output.
type WorkerSnapshot struct {
	Name          string        `json:"name"`
	State         WorkerState   `json:"state"`
	Brief         string        `json:"brief,omitempty"`
	Model         string        `json:"model"`
	Provider      string        `json:"provider,omitempty"`
	Connection    string        `json:"connection,omitempty"`
	ThinkingLevel string        `json:"thinking_level,omitempty"`
	Workspace     WorkspaceMode `json:"workspace"`
	WorkDir       string        `json:"work_dir,omitempty"`
	Branch        string        `json:"branch,omitempty"`
	Activity      string        `json:"activity,omitempty"`
	Tokens        int           `json:"tokens,omitempty"`
	Elapsed       time.Duration `json:"elapsed,omitempty"`
	LastOutput    string        `json:"last_output,omitempty"`
	Error         string        `json:"error,omitempty"`
}

// BoardFilter selects a subset of shared board entries.
type BoardFilter struct {
	Limit int
	From  string
	Kind  string
	Query string
}

// WorkerResult is the outcome returned when waiting on a worker turn.
type WorkerResult struct {
	Name            string
	State           WorkerState
	Model           string
	Provider        string
	Workspace       WorkspaceMode
	WorkDir         string
	Branch          string
	WorktreeSummary string
	Output          string
	Error           string
	Elapsed         time.Duration
}

// ModelSwitchResult reports the result of switching one worker's LLM.
type ModelSwitchResult struct {
	Name     string
	OldModel string
	NewModel string
	Provider string
}

// AddRequest configures spawning one worker or a fan-out group of workers.
type AddRequest struct {
	Name          string
	Brief         string
	Model         string
	Models        []string
	Provider      string
	Connection    string
	ThinkingLevel string
	Workspace     string
	N             int
	Tasks         []string
	Wait          *bool
}

// ManagerConfig configures a swarm Manager.
type ManagerConfig struct {
	RepoRoot     string
	Resolver     *LLMResolver
	ChildTools   func(workDir string) []agentcore.AgentTool
	Sem          chan struct{}
	DefaultModel string
}

type worker struct {
	name          string
	brief         string
	llm           ResolvedLLM
	workspace     WorkspaceMode
	workDir       string
	branch        string
	baseSHA       string
	state         WorkerState
	activity      string
	tokens        int
	startedAt     time.Time
	finishedAt    time.Time
	lastOutput    string
	errMsg        string
	pendingNotice string
	agentCtx      *agentcore.AgentContext
	cancel        context.CancelFunc
	done          chan struct{}
}

// Manager owns the swarm roster, shared message board, git worktrees, and
// concurrent worker goroutines. One Manager exists per pigo run (attached to
// Env.Swarm and the `swarm` tool).
//
// Locking rule: mu protects Manager's in-memory maps and board slice; it is
// NEVER held while waiting on the semaphore, executing git commands, or running
// a worker agent loop.
type Manager struct {
	mu           sync.Mutex
	swarmID      string
	repoRoot     string
	resolver     *LLMResolver
	childTools   func(workDir string) []agentcore.AgentTool
	sem          chan struct{}
	title        string
	defaultModel string
	workers      map[string]*worker
	order        []string
	board        []BoardEntry
	nextSeq      int
	lifeCtx      context.Context
	lifeCancel   context.CancelFunc
}

var workerNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,23}$`)

// ValidateWorkerName checks roster naming rules (lowercase, 1-24 chars,
// excluding reserved names "all", "coordinator", and "coordinator-*").
func ValidateWorkerName(name string) error {
	if !workerNameRe.MatchString(name) {
		return fmt.Errorf("invalid worker name %q (must match ^[a-z0-9][a-z0-9_-]{0,23}$)", name)
	}
	if name == "all" || name == "coordinator" || strings.HasPrefix(name, "coordinator-") {
		return fmt.Errorf("worker name %q is reserved", name)
	}
	return nil
}

// NewManager constructs a swarm Manager.
func NewManager(cfg ManagerConfig) *Manager {
	repoRoot := cfg.RepoRoot
	if repoRoot == "" {
		repoRoot, _ = os.Getwd()
	}
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	return &Manager{
		swarmID:      strconv.FormatInt(time.Now().UnixNano(), 36),
		repoRoot:     repoRoot,
		resolver:     cfg.Resolver,
		childTools:   cfg.ChildTools,
		sem:          cfg.Sem,
		defaultModel: strings.TrimSpace(cfg.DefaultModel),
		workers:      make(map[string]*worker),
		lifeCtx:      lifeCtx,
		lifeCancel:   lifeCancel,
	}
}

// Resolver returns the manager's shared LLM resolver.
func (m *Manager) Resolver() *LLMResolver { return m.resolver }

// Tool returns the coordinator-facing `swarm` tool backed by this manager.
func (m *Manager) Tool() *SwarmTool { return &SwarmTool{mgr: m} }

// SetTitle sets the swarm display title.
func (m *Manager) SetTitle(title string) {
	m.mu.Lock()
	m.title = strings.TrimSpace(title)
	m.mu.Unlock()
}

// Title returns the swarm display title.
func (m *Manager) Title() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.title
}

// DefaultModel returns the default worker model spec ("" means inherit parent).
func (m *Manager) DefaultModel() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.defaultModel
}

// SetDefaultModel updates the default worker model spec used when Add omits an
// explicit model. "" / "inherit" clears it back to inheriting the main model.
func (m *Manager) SetDefaultModel(spec string) (ResolvedLLM, error) {
	s := strings.TrimSpace(spec)
	if s == "" || strings.EqualFold(s, "inherit") || strings.EqualFold(s, "auto") {
		m.mu.Lock()
		m.defaultModel = ""
		m.mu.Unlock()
		return m.resolver.Resolve(ModelRequest{})
	}
	resolved, err := m.resolver.Resolve(ModelRequest{Model: s})
	if err != nil {
		return ResolvedLLM{}, err
	}
	m.mu.Lock()
	m.defaultModel = s
	m.mu.Unlock()
	return resolved, nil
}

// Add validates, resolves LLMs for, optionally creates worktrees for, and
// launches one worker or a fan-out group. When Wait is nil or true, Add blocks
// until all newly spawned workers finish.
func (m *Manager) Add(ctx context.Context, toolCallID string, req AddRequest) ([]WorkerResult, error) {
	baseName := strings.TrimSpace(req.Name)
	brief := strings.TrimSpace(req.Brief)
	if brief == "" && len(req.Tasks) == 0 {
		return nil, fmt.Errorf("swarm add requires a brief")
	}
	wsMode, err := ParseWorkspaceMode(req.Workspace)
	if err != nil {
		return nil, err
	}

	modes := 0
	if req.N > 1 {
		modes++
	}
	if len(req.Tasks) > 0 {
		modes++
	}
	if len(req.Models) > 0 {
		modes++
	}
	if modes > 1 {
		return nil, fmt.Errorf("swarm add accepts at most one fan-out mode: n, tasks, or models")
	}

	type spawnSpec struct {
		name     string
		brief    string
		modelReq ModelRequest
	}
	defaultModel := m.DefaultModel()
	baseModelReq := ModelRequest{
		Model:         strings.TrimSpace(req.Model),
		Provider:      strings.TrimSpace(req.Provider),
		Connection:    strings.TrimSpace(req.Connection),
		ThinkingLevel: strings.TrimSpace(req.ThinkingLevel),
	}
	if baseModelReq.Model == "" && baseModelReq.Provider == "" && baseModelReq.Connection == "" && defaultModel != "" {
		baseModelReq.Model = defaultModel
	}

	var specs []spawnSpec
	switch {
	case len(req.Models) > 0:
		for i, mod := range req.Models {
			mreq := baseModelReq
			mreq.Model = strings.TrimSpace(mod)
			specs = append(specs, spawnSpec{
				name:     fmt.Sprintf("%s-%d", baseName, i+1),
				brief:    brief,
				modelReq: mreq,
			})
		}
	case len(req.Tasks) > 0:
		for i, slice := range req.Tasks {
			slice = strings.TrimSpace(slice)
			combined := slice
			if brief != "" && slice != "" {
				combined = brief + "\n\nAssigned slice:\n" + slice
			} else if brief != "" {
				combined = brief
			}
			specs = append(specs, spawnSpec{
				name:     fmt.Sprintf("%s-%d", baseName, i+1),
				brief:    combined,
				modelReq: baseModelReq,
			})
		}
	case req.N > 1:
		for i := 0; i < req.N; i++ {
			specs = append(specs, spawnSpec{
				name:     fmt.Sprintf("%s-%d", baseName, i+1),
				brief:    brief,
				modelReq: baseModelReq,
			})
		}
	default:
		specs = append(specs, spawnSpec{
			name:     baseName,
			brief:    brief,
			modelReq: baseModelReq,
		})
	}

	// Validate every worker name, check duplicates, and resolve every LLM up
	// front before creating any worktree or starting any goroutine.
	seen := make(map[string]bool, len(specs))
	resolvedLLMs := make([]ResolvedLLM, len(specs))
	m.mu.Lock()
	existing := make(map[string]bool, len(m.workers))
	for k, w := range m.workers {
		if w.state != WorkerKilled {
			existing[k] = true
		}
	}
	m.mu.Unlock()

	for i, sp := range specs {
		if strings.TrimSpace(sp.brief) == "" {
			return nil, fmt.Errorf("worker %q: empty brief/task", sp.name)
		}
		if err := ValidateWorkerName(sp.name); err != nil {
			return nil, err
		}
		if seen[sp.name] {
			return nil, fmt.Errorf("duplicate worker name %q in request", sp.name)
		}
		if existing[sp.name] {
			return nil, fmt.Errorf("worker %q already exists (use send to message it or kill it first)", sp.name)
		}
		seen[sp.name] = true
		res, err := m.resolver.Resolve(sp.modelReq)
		if err != nil {
			return nil, fmt.Errorf("worker %q: %w", sp.name, err)
		}
		resolvedLLMs[i] = res
	}

	wait := req.Wait == nil || *req.Wait

	// Create isolated git worktrees before launching goroutines. Clean up any
	// already-created worktrees if a later creation fails.
	type createdWT struct{ dir, branch, baseSHA string }
	wts := make([]createdWT, len(specs))
	if wsMode == WorkspaceWorktree {
		for i, sp := range specs {
			dir, branch, baseSHA, err := CreateWorktree(ctx, m.repoRoot, m.swarmID, sp.name)
			if err != nil {
				for j := 0; j < i; j++ {
					_ = RemoveWorktree(context.Background(), m.repoRoot, wts[j].dir, wts[j].branch, true)
				}
				return nil, err
			}
			wts[i] = createdWT{dir: dir, branch: branch, baseSHA: baseSHA}
		}
	}

	spawned := make([]*worker, 0, len(specs))
	runCtxs := make([]context.Context, len(specs))
	cancels := make([]context.CancelFunc, len(specs))
	doneChs := make([]chan struct{}, len(specs))
	var emitParentCtx context.Context
	if wait {
		emitParentCtx = ctx
	}
	now := time.Now()
	m.mu.Lock()
	// Re-check for concurrent duplicate names under the insertion lock so two
	// parallel add calls can never overwrite each other's worker or worktree.
	for _, sp := range specs {
		if existingW, ok := m.workers[sp.name]; ok && existingW.state != WorkerKilled {
			m.mu.Unlock()
			if wsMode == WorkspaceWorktree {
				for j := range wts {
					_ = RemoveWorktree(context.Background(), m.repoRoot, wts[j].dir, wts[j].branch, true)
				}
			}
			return nil, fmt.Errorf("worker %q already exists (use send to message it or kill it first)", sp.name)
		}
	}
	for i, sp := range specs {
		workDir := m.repoRoot
		if wsMode == WorkspaceWorktree {
			workDir = wts[i].dir
		}
		parentCtx := m.lifeCtx
		if wait {
			parentCtx = ctx
		}
		runCtx, cancel := context.WithCancel(parentCtx)
		// For detached workers (wait=false), NEVER copy the parent's run-scoped
		// ProgressEmitter: when the parent turn settles it closes its EventStream,
		// and a later send would panic with "send on closed channel".
		if !wait {
			if tr := subagentstatus.TrackerFromContext(ctx); tr != nil {
				runCtx = subagentstatus.WithTracker(runCtx, tr)
			}
		}
		doneCh := make(chan struct{})
		w := &worker{
			name:      sp.name,
			brief:     sp.brief,
			llm:       resolvedLLMs[i],
			workspace: wsMode,
			workDir:   workDir,
			branch:    wts[i].branch,
			baseSHA:   wts[i].baseSHA,
			state:     WorkerWorking,
			activity:  "Starting",
			startedAt: now,
			cancel:    cancel,
			done:      doneCh,
		}
		w.agentCtx = &agentcore.AgentContext{
			SystemPrompt: workerSystemPrompt(w.name, w.workDir, w.workspace, w.branch),
			Messages: agentcore.MessageList{
				agentcore.UserMessage{
					RoleField: agentcore.RoleUser,
					Content:   agentcore.ContentList{agentcore.NewTextContent(sp.brief)},
				},
			},
		}
		if _, exists := m.workers[w.name]; !exists {
			m.order = append(m.order, w.name)
		}
		m.workers[w.name] = w
		m.postBoardLocked("coordinator", w.name, "brief", fmt.Sprintf("[%s] %s", w.llm.Display(), sp.brief))
		spawned = append(spawned, w)
		runCtxs[i] = runCtx
		cancels[i] = cancel
		doneChs[i] = doneCh
	}
	m.mu.Unlock()

	for i, w := range spawned {
		go m.runWorkerTurn(runCtxs[i], emitParentCtx, toolCallID, w, cancels[i], doneChs[i])
	}

	if !wait {
		results := make([]WorkerResult, len(spawned))
		for i, w := range spawned {
			results[i] = m.snapshotResult(w)
		}
		return results, nil
	}

	results := make([]WorkerResult, len(spawned))
	for i, w := range spawned {
		select {
		case <-doneChs[i]:
		case <-ctx.Done():
			cancels[i]()
			<-doneChs[i]
		}
		results[i] = m.snapshotResult(w)
	}
	return results, nil
}

// Send appends a follow-up message to an existing waiting/failed worker's
// conversation and executes another turn.
func (m *Manager) Send(ctx context.Context, toolCallID, name, message string, wait bool) (WorkerResult, error) {
	name = strings.TrimSpace(name)
	message = strings.TrimSpace(message)
	if name == "" {
		return WorkerResult{}, fmt.Errorf("swarm send requires a worker name")
	}
	if message == "" {
		return WorkerResult{}, fmt.Errorf("swarm send requires a message")
	}

	m.mu.Lock()
	w, ok := m.workers[name]
	if !ok {
		m.mu.Unlock()
		return WorkerResult{}, fmt.Errorf("unknown worker %q", name)
	}
	if w.state == WorkerKilled {
		m.mu.Unlock()
		return WorkerResult{}, fmt.Errorf("worker %q was killed", name)
	}
	if w.state == WorkerWorking {
		m.mu.Unlock()
		return WorkerResult{}, fmt.Errorf("worker %q is currently working (wait or kill first)", name)
	}
	if w.pendingNotice != "" {
		message = w.pendingNotice + "\n\n" + message
		w.pendingNotice = ""
	}
	w.agentCtx.Messages = append(w.agentCtx.Messages, agentcore.UserMessage{
		RoleField: agentcore.RoleUser,
		Content:   agentcore.ContentList{agentcore.NewTextContent(message)},
	})
	doneCh := make(chan struct{})
	w.state = WorkerWorking
	w.activity = "Starting"
	w.errMsg = ""
	w.startedAt = time.Now()
	w.finishedAt = time.Time{}
	w.done = doneCh
	m.postBoardLocked("coordinator", name, "note", message)
	parentCtx := m.lifeCtx
	var emitParentCtx context.Context
	if wait {
		parentCtx = ctx
		emitParentCtx = ctx
	}
	runCtx, cancel := context.WithCancel(parentCtx)
	if !wait {
		if tr := subagentstatus.TrackerFromContext(ctx); tr != nil {
			runCtx = subagentstatus.WithTracker(runCtx, tr)
		}
	}
	w.cancel = cancel
	m.mu.Unlock()

	go m.runWorkerTurn(runCtx, emitParentCtx, toolCallID, w, cancel, doneCh)

	if !wait {
		return m.snapshotResult(w), nil
	}
	select {
	case <-doneCh:
	case <-ctx.Done():
		cancel()
		<-doneCh
	}
	return m.snapshotResult(w), nil
}

// SwitchModel switches one worker, a "<base>-*" group, or "all" waiting/failed
// workers to a newly resolved LLM while preserving their conversation history.
func (m *Manager) SwitchModel(name string, req ModelRequest) ([]ModelSwitchResult, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("swarm model requires a target name (worker, group, or \"all\")")
	}
	resolved, err := m.resolver.Resolve(req)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	targets := m.matchTargetsLocked(name)
	if len(targets) == 0 {
		return nil, fmt.Errorf("no live workers match %q", name)
	}
	for _, w := range targets {
		if w.state == WorkerWorking {
			return nil, fmt.Errorf("worker %q is currently working; wait or kill before switching model", w.name)
		}
	}
	out := make([]ModelSwitchResult, 0, len(targets))
	for _, w := range targets {
		old := w.llm.Display()
		w.llm = resolved
		w.pendingNotice = fmt.Sprintf("[System note: your model has been switched from %s to %s. Continue from the existing conversation.]", old, resolved.Display())
		m.postBoardLocked("coordinator", w.name, "model", fmt.Sprintf("%s -> %s", old, resolved.Display()))
		out = append(out, ModelSwitchResult{
			Name:     w.name,
			OldModel: old,
			NewModel: resolved.Display(),
			Provider: resolved.ProviderName,
		})
	}
	return out, nil
}

// Wait blocks until the named worker (or "all" currently working workers)
// settle, returning their results.
func (m *Manager) Wait(ctx context.Context, name string) ([]WorkerResult, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "all"
	}
	m.mu.Lock()
	var targets []*worker
	if name == "all" {
		for _, n := range m.order {
			w := m.workers[n]
			if w != nil && w.state == WorkerWorking {
				targets = append(targets, w)
			}
		}
	} else {
		targets = m.matchTargetsLocked(name)
		if len(targets) == 0 {
			m.mu.Unlock()
			return nil, fmt.Errorf("unknown worker %q", name)
		}
	}
	chans := make([]chan struct{}, len(targets))
	for i, w := range targets {
		chans[i] = w.done
	}
	m.mu.Unlock()

	results := make([]WorkerResult, len(targets))
	for i, w := range targets {
		if chans[i] != nil {
			select {
			case <-chans[i]:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		results[i] = m.snapshotResult(w)
	}
	return results, nil
}

// Kill cancels the named worker (or group / "all"), cleans up isolated
// worktrees (retaining branches that have commits ahead of baseSHA so user work
// is never silently lost), and marks the workers killed.
func (m *Manager) Kill(name string) ([]string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "all"
	}
	m.mu.Lock()
	targets := m.matchTargetsLocked(name)
	if len(targets) == 0 {
		m.mu.Unlock()
		return nil, nil
	}
	type wtCleanup struct {
		name, dir, branch, baseSHA string
		cancel                     context.CancelFunc
		done                       chan struct{}
		workspace                  WorkspaceMode
	}
	cleanups := make([]wtCleanup, 0, len(targets))
	for _, w := range targets {
		w.state = WorkerKilled
		w.activity = ""
		w.finishedAt = time.Now()
		cleanups = append(cleanups, wtCleanup{
			name:      w.name,
			dir:       w.workDir,
			branch:    w.branch,
			baseSHA:   w.baseSHA,
			cancel:    w.cancel,
			done:      w.done,
			workspace: w.workspace,
		})
		m.postBoardLocked("coordinator", w.name, "kill", "killed")
	}
	m.mu.Unlock()

	notes := make([]string, 0, len(cleanups))
	for _, c := range cleanups {
		if c.cancel != nil {
			c.cancel()
		}
		if c.done != nil {
			select {
			case <-c.done:
			case <-time.After(3 * time.Second):
			}
		}
		note := c.name + ": killed"
		if c.workspace == WorkspaceWorktree && c.dir != "" {
			dirty, commits, _ := InspectWorktree(context.Background(), c.dir, c.baseSHA)
			switch {
			case dirty:
				// Never force-remove uncommitted changes; preserve both worktree and branch.
				note += fmt.Sprintf(" (kept dirty worktree %s on branch %s)", c.dir, c.branch)
			case commits > 0:
				_ = RemoveWorktree(context.Background(), m.repoRoot, c.dir, c.branch, false)
				note += fmt.Sprintf(" (retained branch %s with %d commit(s))", c.branch, commits)
			default:
				_ = RemoveWorktree(context.Background(), m.repoRoot, c.dir, c.branch, true)
			}
		}
		notes = append(notes, note)
	}
	return notes, nil
}

// Reset cancels all live workers and clears the roster and board.
func (m *Manager) Reset() {
	_, _ = m.Kill("all")
	m.mu.Lock()
	m.workers = make(map[string]*worker)
	m.order = nil
	m.board = nil
	m.title = ""
	m.nextSeq = 0
	m.mu.Unlock()
}

// Close cancels any background workers when the process exits.
func (m *Manager) Close() {
	m.lifeCancel()
	m.mu.Lock()
	var waits []chan struct{}
	for _, w := range m.workers {
		if w.cancel != nil {
			w.cancel()
		}
		if w.state == WorkerWorking && w.done != nil {
			waits = append(waits, w.done)
		}
	}
	m.mu.Unlock()
	for _, ch := range waits {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
		}
	}
}

// Status returns snapshots of all workers in insertion order.
func (m *Manager) Status() []WorkerSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]WorkerSnapshot, 0, len(m.order))
	now := time.Now()
	for _, name := range m.order {
		w := m.workers[name]
		if w == nil {
			continue
		}
		end := w.finishedAt
		if end.IsZero() && !w.startedAt.IsZero() {
			end = now
		}
		var elapsed time.Duration
		if !w.startedAt.IsZero() {
			elapsed = end.Sub(w.startedAt)
		}
		out = append(out, WorkerSnapshot{
			Name:          w.name,
			State:         w.state,
			Brief:         w.brief,
			Model:         w.llm.Model,
			Provider:      w.llm.ProviderName,
			Connection:    w.llm.Connection,
			ThinkingLevel: string(w.llm.ThinkingLevel),
			Workspace:     w.workspace,
			WorkDir:       w.workDir,
			Branch:        w.branch,
			Activity:      w.activity,
			Tokens:        w.tokens,
			Elapsed:       elapsed,
			LastOutput:    w.lastOutput,
			Error:         w.errMsg,
		})
	}
	return out
}

// FormatStatus renders the swarm roster as concise human-readable text.
func (m *Manager) FormatStatus() string {
	snaps := m.Status()
	title := m.Title()
	defModel := firstNonEmpty(m.DefaultModel(), "inherit")
	var b strings.Builder
	if title != "" {
		fmt.Fprintf(&b, "swarm: %s (default model: %s)\n", title, defModel)
	} else {
		fmt.Fprintf(&b, "swarm (default model: %s)\n", defModel)
	}
	if len(snaps) == 0 {
		b.WriteString("no workers yet")
		return b.String()
	}
	for _, s := range snaps {
		mod := s.Model
		if s.ThinkingLevel != "" && s.ThinkingLevel != string(agentcore.ThinkingOff) {
			mod += "@" + s.ThinkingLevel
		}
		extra := ""
		if s.Branch != "" {
			extra = " branch=" + s.Branch
		}
		act := ""
		if s.State == WorkerWorking && s.Activity != "" {
			act = " · " + s.Activity
		}
		errPart := ""
		if s.Error != "" {
			errPart = " err=" + s.Error
		}
		fmt.Fprintf(&b, "  %-16s %-8s [%s]%s (%s)%s%s\n",
			s.Name, s.State, mod, act, s.Elapsed.Round(time.Millisecond), extra, errPart)
	}
	return strings.TrimRight(b.String(), "\n")
}

// PostBoard appends a message to the shared board.
func (m *Manager) PostBoard(from, to, kind, content string) BoardEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.postBoardLocked(from, to, kind, content)
}

func (m *Manager) postBoardLocked(from, to, kind, content string) BoardEntry {
	m.nextSeq++
	entry := BoardEntry{
		Seq:     m.nextSeq,
		At:      time.Now().UTC(),
		From:    strings.TrimSpace(from),
		To:      strings.TrimSpace(to),
		Kind:    firstNonEmpty(kind, "note"),
		Content: strings.TrimSpace(content),
	}
	m.board = append(m.board, entry)
	return entry
}

// Board returns the latest limit entries (all entries when limit <= 0).
func (m *Manager) Board(limit int) []BoardEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	if limit <= 0 || limit >= len(m.board) {
		out := make([]BoardEntry, len(m.board))
		copy(out, m.board)
		return out
	}
	start := len(m.board) - limit
	out := make([]BoardEntry, limit)
	copy(out, m.board[start:])
	return out
}

// FilterBoard returns entries matching f (case-insensitive on From/To, Kind,
// and substring Query across From/To/Kind/Content), keeping the newest Limit
// entries when Limit > 0.
func (m *Manager) FilterBoard(f BoardFilter) []BoardEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, out := m.filterBoardLocked(f)
	return out
}

func (m *Manager) filterBoardLocked(f BoardFilter) (total int, out []BoardEntry) {
	from := strings.ToLower(strings.TrimSpace(f.From))
	kind := strings.ToLower(strings.TrimSpace(f.Kind))
	query := strings.ToLower(strings.TrimSpace(f.Query))
	total = len(m.board)
	out = make([]BoardEntry, 0, total)
	for _, e := range m.board {
		if from != "" && !strings.EqualFold(e.From, from) && !strings.EqualFold(e.To, from) {
			continue
		}
		if kind != "" && !strings.EqualFold(e.Kind, kind) {
			continue
		}
		if query != "" {
			if !strings.Contains(strings.ToLower(e.From), query) &&
				!strings.Contains(strings.ToLower(e.To), query) &&
				!strings.Contains(strings.ToLower(e.Kind), query) &&
				!strings.Contains(strings.ToLower(e.Content), query) {
				continue
			}
		}
		out = append(out, e)
	}
	if f.Limit > 0 && f.Limit < len(out) {
		out = out[len(out)-f.Limit:]
	}
	return total, out
}

// ClearBoard empties the shared message board while keeping the worker roster
// intact.
func (m *Manager) ClearBoard() {
	m.mu.Lock()
	m.board = nil
	m.nextSeq = 0
	m.mu.Unlock()
}

// FormatBoardFiltered renders board entries matching f with local HH:MM:SS
// timestamps.
func (m *Manager) FormatBoardFiltered(f BoardFilter) string {
	m.mu.Lock()
	total, entries := m.filterBoardLocked(f)
	m.mu.Unlock()
	if total == 0 {
		return "board is empty"
	}
	if len(entries) == 0 {
		return "no board entries match filter"
	}
	var b strings.Builder
	for i, e := range entries {
		if i > 0 {
			b.WriteByte('\n')
		}
		route := e.From
		if e.To != "" {
			route += " -> " + e.To
		}
		ts := e.At.Local().Format("15:04:05")
		fmt.Fprintf(&b, "#%d %s [%s] %s: %s", e.Seq, ts, e.Kind, route, e.Content)
	}
	return b.String()
}

// FormatBoard renders recent board entries concisely.
func (m *Manager) FormatBoard(limit int) string {
	entries := m.Board(limit)
	if len(entries) == 0 {
		return "board is empty"
	}
	var b strings.Builder
	for i, e := range entries {
		if i > 0 {
			b.WriteByte('\n')
		}
		route := e.From
		if e.To != "" {
			route += " -> " + e.To
		}
		fmt.Fprintf(&b, "#%d [%s] %s: %s", e.Seq, e.Kind, route, e.Content)
	}
	return b.String()
}

func (m *Manager) matchTargetsLocked(name string) []*worker {
	if name == "all" {
		out := make([]*worker, 0, len(m.order))
		for _, n := range m.order {
			if w := m.workers[n]; w != nil && w.state != WorkerKilled {
				out = append(out, w)
			}
		}
		return out
	}
	if w, ok := m.workers[name]; ok && w.state != WorkerKilled {
		return []*worker{w}
	}
	prefix := name + "-"
	var out []*worker
	for _, n := range m.order {
		if strings.HasPrefix(n, prefix) {
			if w := m.workers[n]; w != nil && w.state != WorkerKilled {
				out = append(out, w)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func (m *Manager) runWorkerTurn(ctx, emitParentCtx context.Context, toolCallID string, w *worker, cancel context.CancelFunc, doneCh chan struct{}) {
	defer cancel()

	progressID := w.name
	if toolCallID != "" {
		progressID = toolCallID + ":" + w.name
	}
	var parentEmit agentcore.EmitFunc
	if emitParentCtx != nil {
		parentEmit = agentcore.ProgressEmitterFromContext(emitParentCtx)
	}
	tracker := subagentstatus.TrackerFromContext(ctx)

	m.mu.Lock()
	llm := w.llm
	workDir := w.workDir
	agentCtx := w.agentCtx
	m.mu.Unlock()

	if tracker != nil {
		tracker.Start(progressID, "swarm", w.name+": "+w.brief)
		if llm.Model != "" {
			tracker.SetModel(progressID, llm.Model)
		}
	}
	emitProgress := func(emitCtx context.Context, activity string, tokens int, done bool) {
		if parentEmit != nil && emitCtx != nil {
			_ = parentEmit(emitCtx, agentcore.SubAgentProgressEvent{
				ToolCallID:  progressID,
				Description: w.name,
				Model:       llm.Model,
				Activity:    activity,
				Tokens:      tokens,
				Done:        done,
			})
		}
	}

	var (
		output   string
		errMsg   string
		failed   bool
		semHeld  bool
	)
	defer func() {
		if semHeld {
			<-m.sem
		}
		// Use emitParentCtx (not the cancelled worker ctx) so a Kill() still
		// delivers Done=true when the parent turn is alive.
		emitProgress(emitParentCtx, "", 0, true)
		if tracker != nil {
			tracker.Finish(progressID, failed)
		}
		// Publish terminal worker state strictly before closing doneCh so no
		// concurrent Send() can observe WorkerWaiting and overwrite w.done
		// while another caller is still waiting on this turn's channel.
		m.finishWorker(w, output, errMsg, failed)
		close(doneCh)
	}()

	emitProgress(ctx, "Starting", 0, false)

	// Acquire shared concurrency slot if configured.
	if m.sem != nil {
		select {
		case m.sem <- struct{}{}:
			semHeld = true
		case <-ctx.Done():
			failed = true
			errMsg = ctx.Err().Error()
			return
		}
	}

	var tools []agentcore.AgentTool
	if m.childTools != nil {
		tools = append(tools, m.childTools(workDir)...)
	}
	tools = append(tools, &BoardTool{mgr: m, self: w.name})

	m.mu.Lock()
	agentCtx.Tools = tools
	m.mu.Unlock()

	runCfg := BuildRunConfig(llm, tools)
	stream := runtime.StartRun(ctx, agentCtx, runCfg)

	chars := 0
	h := runtime.StreamHandler{
		OnText: func(delta string) { chars += len(delta) },
		OnEvent: func(ev agentcore.AgentEvent) {
			act := runtime.ActivityOf(ev)
			if act == "" {
				return
			}
			tokens := runtime.EstimateTokens(chars)
			m.mu.Lock()
			w.activity = act
			w.tokens = tokens
			m.mu.Unlock()
			if tracker != nil {
				tracker.Update(progressID, act, tokens)
			}
			emitProgress(ctx, act, tokens, false)
		},
	}

	final, err := runtime.DrainStream(ctx, stream, h)
	if err != nil {
		failed = true
		errMsg = err.Error()
		return
	}
	text := ""
	if final != nil {
		text = agentcore.ContentToText(final.Content)
	}
	if final != nil && (final.StopReason == agentcore.StopReasonError || final.StopReason == agentcore.StopReasonAborted) {
		msg := text
		if msg == "" {
			msg = final.ErrorMessage
		}
		if msg == "" {
			msg = string(final.StopReason)
		}
		failed = true
		output = text
		errMsg = msg
		return
	}
	if text == "" {
		text = fmt.Sprintf("(worker %q produced no text output)", w.name)
	}
	output = text
}

func (m *Manager) finishWorker(w *worker, output, errMsg string, failed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w.finishedAt = time.Now()
	w.activity = ""
	if output != "" {
		w.lastOutput = output
	}
	if w.state == WorkerKilled {
		return
	}
	if failed {
		w.state = WorkerFailed
		w.errMsg = errMsg
		m.postBoardLocked(w.name, "coordinator", "error", errMsg)
		return
	}
	w.state = WorkerWaiting
	w.errMsg = ""
	m.postBoardLocked(w.name, "coordinator", "result", output)
}

func (m *Manager) snapshotResult(w *worker) WorkerResult {
	m.mu.Lock()
	res := WorkerResult{
		Name:      w.name,
		State:     w.state,
		Model:     w.llm.Display(),
		Provider:  w.llm.ProviderName,
		Workspace: w.workspace,
		WorkDir:   w.workDir,
		Branch:    w.branch,
		Output:    w.lastOutput,
		Error:     w.errMsg,
	}
	baseSHA := w.baseSHA
	if !w.startedAt.IsZero() {
		end := w.finishedAt
		if end.IsZero() {
			end = time.Now()
		}
		res.Elapsed = end.Sub(w.startedAt)
	}
	m.mu.Unlock()

	if res.Workspace == WorkspaceWorktree && res.WorkDir != "" && res.State != WorkerKilled && res.State != WorkerWorking {
		_, _, summary := InspectWorktree(context.Background(), res.WorkDir, baseSHA)
		res.WorktreeSummary = summary
	}
	return res
}

func workerSystemPrompt(name, workDir string, ws WorkspaceMode, branch string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are swarm worker %q collaborating with a coordinator and peer workers.\n", name)
	fmt.Fprintf(&b, "Working directory: %s\n", workDir)
	if ws == WorkspaceWorktree && branch != "" {
		fmt.Fprintf(&b, "Isolation: dedicated git worktree on branch %s.\n", branch)
	}
	b.WriteString("You cannot spawn further sub-agents or swarm workers. ")
	b.WriteString("Use swarm_board to read peer updates or share key findings. ")
	b.WriteString("Complete your assigned brief thoroughly and return a concise, self-contained final report.")
	return b.String()
}
