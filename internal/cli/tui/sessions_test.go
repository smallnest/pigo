package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/session"
)

func tuiMessagePair(question, answer string) agentcore.MessageList {
	return agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent(question)}},
		agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, Content: agentcore.ContentList{agentcore.NewTextContent(answer)}},
	}
}

// newSessionBoundModel builds a session-backed TUI model attributed to
// projectDir so project-scoped /resume listing and resolution are deterministic.
func newSessionBoundModel(t *testing.T, store *session.Store, projectDir string, opts Options) (Model, *runSession) {
	t.Helper()
	s, history, err := newRunSessionWithStore(store, opts)
	if err != nil {
		t.Fatalf("newRunSessionWithStore: %v", err)
	}
	s.cwd = projectDir
	s.header.Cwd = projectDir
	m := NewModel(opts).withSession(s, history)
	m.cwd = projectDir
	return m, s
}

func TestTUISessionRenameAndBranchPersist(t *testing.T) {
	store := newTestStore(t)
	projectDir := t.TempDir()
	opts := Options{Model: "claude-sonnet-4-5", ProviderName: "anthropic"}
	m, s := newSessionBoundModel(t, store, projectDir, opts)

	s.agentCtx.Messages = append(s.agentCtx.Messages, tuiMessagePair("branch question", "branch answer")...)
	if err := s.persist(); err != nil {
		t.Fatalf("persist: %v", err)
	}
	sourceID := s.header.ID

	m = typeCommand(t, m, "/rename feature-auth")
	if m.session.header.Name != "feature-auth" {
		t.Fatalf("rename header.Name = %q, want feature-auth", m.session.header.Name)
	}
	storedHeader, _, err := store.Load(sourceID)
	if err != nil {
		t.Fatalf("Load after rename: %v", err)
	}
	if storedHeader.Name != "feature-auth" {
		t.Errorf("persisted name = %q, want feature-auth", storedHeader.Name)
	}

	// Separate the microsecond-based ids so the branch gets a fresh one.
	time.Sleep(2 * time.Millisecond)
	m = typeCommand(t, m, "/branch feature-branch")

	branchID := m.session.header.ID
	if branchID == sourceID {
		t.Fatalf("branch reused source session id %s", sourceID)
	}
	if m.session.header.Name != "feature-branch" {
		t.Errorf("branch name = %q, want feature-branch", m.session.header.Name)
	}
	if len(m.session.agentCtx.Messages) != 2 {
		t.Errorf("branch messages = %d, want 2", len(m.session.agentCtx.Messages))
	}
	if m.session.persisted != 2 || m.session.curLeaf == "" {
		t.Errorf("branch cursor persisted=%d leaf=%q, want 2 and non-empty", m.session.persisted, m.session.curLeaf)
	}
	if m.session.hookDeps.SessionID != branchID {
		t.Errorf("hook session id = %q, want %q", m.session.hookDeps.SessionID, branchID)
	}
	if !strings.Contains(m.session.hookDeps.TranscriptPath, branchID) {
		t.Errorf("hook transcript path = %q, want it to contain %q", m.session.hookDeps.TranscriptPath, branchID)
	}

	// The original session must retain its own name and conversation.
	sourceHeader, sourceMsgs, err := store.Load(sourceID)
	if err != nil {
		t.Fatalf("Load source: %v", err)
	}
	if sourceHeader.Name != "feature-auth" {
		t.Errorf("source name = %q, want feature-auth (branch must not mutate it)", sourceHeader.Name)
	}
	if len(sourceMsgs) != 2 {
		t.Errorf("source messages = %d, want 2", len(sourceMsgs))
	}
	_, branchMsgs, err := store.Load(branchID)
	if err != nil {
		t.Fatalf("Load branch: %v", err)
	}
	if len(branchMsgs) != 2 {
		t.Errorf("branch messages on disk = %d, want 2", len(branchMsgs))
	}
}

func TestTUISessionResumeResetsSessionState(t *testing.T) {
	store := newTestStore(t)
	projectDir := t.TempDir()
	opts := Options{
		Model:         "claude-sonnet-4-5",
		ProviderName:  "anthropic",
		ThinkingLevel: agentcore.ThinkingLevel("low"),
	}
	m, s := newSessionBoundModel(t, store, projectDir, opts)
	s.header.Name = "current"
	s.agentCtx.Messages = append(s.agentCtx.Messages, tuiMessagePair("current question", "current answer")...)
	if err := s.persist(); err != nil {
		t.Fatalf("persist: %v", err)
	}

	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	targetID := session.NewID(now)
	targetHeader := session.SessionHeader{
		ID:            targetID,
		CreatedAt:     now,
		UpdatedAt:     now,
		Name:          "target",
		Cwd:           projectDir,
		Model:         "gpt-4o",
		Provider:      "openai",
		ThinkingLevel: "high",
	}
	if err := store.Save(targetHeader, tuiMessagePair("target question", "target answer")); err != nil {
		t.Fatalf("Save target: %v", err)
	}

	// Pollute per-session view state to prove the switch resets it.
	m.toolCards["t1"] = &toolCard{id: "t1"}
	m.subagents.add("sub1", "worker", now)
	m.recap.timerSeq = 7
	m.recap.requestSeq = 3
	m.recap.lastAutoRev = 4
	m.sel = selection{active: true}
	m.runInterrupted = true
	m.runTurnError = "boom"

	// Listing is project-scoped and shows both sessions.
	m = typeCommand(t, m, "/resume")
	listed := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(listed, "current") || !strings.Contains(listed, "target") {
		t.Fatalf("/resume listing missing project sessions:\n%s", listed)
	}

	m = typeCommand(t, m, "/resume target")
	if m.session.header.ID != targetID {
		t.Fatalf("active session = %s, want %s", m.session.header.ID, targetID)
	}
	if m.session.header.Name != "target" {
		t.Errorf("active name = %q, want target", m.session.header.Name)
	}
	if len(m.session.agentCtx.Messages) != 2 || m.session.persisted != 2 {
		t.Errorf("resumed messages=%d persisted=%d, want 2/2", len(m.session.agentCtx.Messages), m.session.persisted)
	}
	if m.session.curLeaf == "" {
		t.Error("resumed curLeaf should be non-empty")
	}
	if m.session.hookDeps.SessionID != targetID {
		t.Errorf("hook session id = %q, want %q", m.session.hookDeps.SessionID, targetID)
	}
	if !strings.Contains(m.session.hookDeps.TranscriptPath, targetID) {
		t.Errorf("hook transcript path = %q, want it to contain %q", m.session.hookDeps.TranscriptPath, targetID)
	}
	if m.session.live.Model != "gpt-4o" || m.session.live.ProviderName != "openai" || m.session.live.ThinkingLevel != agentcore.ThinkingLevel("high") {
		t.Errorf("restored live config = %+v", *m.session.live)
	}
	if m.statusBar.model != "gpt-4o" || m.statusBar.thinking != "high" {
		t.Errorf("status bar model=%q thinking=%q, want gpt-4o/high", m.statusBar.model, m.statusBar.thinking)
	}
	if m.opts.Model != "gpt-4o" || m.opts.ProviderName != "openai" || m.opts.ThinkingLevel != agentcore.ThinkingLevel("high") {
		t.Errorf("banner options not resynced: model=%q provider=%q thinking=%q", m.opts.Model, m.opts.ProviderName, m.opts.ThinkingLevel)
	}

	if len(m.toolCards) != 0 {
		t.Errorf("toolCards not cleared: %d entries", len(m.toolCards))
	}
	if len(m.subagents.order) != 0 {
		t.Errorf("subagents not cleared: %d rows", len(m.subagents.order))
	}
	if m.recap.timerSeq != 8 || m.recap.requestSeq != 4 || m.recap.lastAutoRev != -1 {
		t.Errorf("recap state = %+v, want invalidated sequences and lastAutoRev -1", m.recap)
	}
	if m.sel.active || m.runInterrupted || m.runTurnError != "" {
		t.Errorf("view flags not reset: sel=%v interrupted=%v err=%q", m.sel.active, m.runInterrupted, m.runTurnError)
	}

	transcript := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(transcript, "target question") || !strings.Contains(transcript, "target answer") {
		t.Errorf("resumed transcript missing target messages:\n%s", transcript)
	}
	if !strings.Contains(transcript, "resumed session target (2 messages)") {
		t.Errorf("resumed transcript missing confirmation:\n%s", transcript)
	}
	if strings.Contains(transcript, "current question") {
		t.Errorf("resumed transcript leaked previous session content:\n%s", transcript)
	}
}

func TestTUISessionClearSavesPreviousAndMovesName(t *testing.T) {
	store := newTestStore(t)
	projectDir := t.TempDir()
	opts := Options{Model: "claude-sonnet-4-5", ProviderName: "anthropic"}
	m, s := newSessionBoundModel(t, store, projectDir, opts)

	s.header.Name = "work"
	s.agentCtx.Messages = append(s.agentCtx.Messages, tuiMessagePair("clear question", "clear answer")...)
	if err := s.persist(); err != nil {
		t.Fatalf("persist: %v", err)
	}
	oldID := s.header.ID
	m.toolCards["t1"] = &toolCard{id: "t1"}

	m = typeCommand(t, m, "/clear")
	newID := m.session.header.ID
	if newID == oldID {
		t.Fatalf("/clear reused the old session id %s", oldID)
	}
	if m.session.header.Name != "work" {
		t.Errorf("new session name = %q, want work (moved from cleared session)", m.session.header.Name)
	}
	if len(m.session.agentCtx.Messages) != 0 || m.session.persisted != 0 {
		t.Errorf("new session messages=%d persisted=%d, want 0/0", len(m.session.agentCtx.Messages), m.session.persisted)
	}
	if len(m.toolCards) != 0 {
		t.Errorf("toolCards not cleared: %d entries", len(m.toolCards))
	}

	oldHeader, oldMsgs, err := store.Load(oldID)
	if err != nil {
		t.Fatalf("Load old: %v", err)
	}
	if oldHeader.Name != "" {
		t.Errorf("old session name = %q, want empty after moving it to the new session", oldHeader.Name)
	}
	if len(oldMsgs) != 2 {
		t.Errorf("old session messages = %d, want 2 (preserved)", len(oldMsgs))
	}
	_, newMsgs, err := store.Load(newID)
	if err != nil {
		t.Fatalf("Load new: %v", err)
	}
	if len(newMsgs) != 0 {
		t.Errorf("new session messages on disk = %d, want 0", len(newMsgs))
	}
	transcript := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(transcript, "cleared: previous session "+oldID+" saved; new session "+newID) {
		t.Errorf("/clear confirmation missing:\n%s", transcript)
	}

	// An explicit name stays on the previous session, and the new one is unnamed.
	time.Sleep(2 * time.Millisecond)
	m = typeCommand(t, m, "/clear archived")
	thirdID := m.session.header.ID
	if thirdID == newID {
		t.Fatalf("second /clear reused session id %s", newID)
	}
	archived, _, err := store.Load(newID)
	if err != nil {
		t.Fatalf("Load archived: %v", err)
	}
	if archived.Name != "archived" {
		t.Errorf("previous session name = %q, want archived", archived.Name)
	}
	if m.session.header.Name != "" {
		t.Errorf("new session name = %q, want empty with explicit /clear name", m.session.header.Name)
	}
}
