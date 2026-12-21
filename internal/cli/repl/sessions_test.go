package repl

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/cli"
	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/runtime"
	"github.com/smallnest/pigo/internal/session"
)

func newSessionDeps(t *testing.T) (replDeps, *session.Store, string) {
	t.Helper()
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	cwd := t.TempDir()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	header := session.SessionHeader{
		ID: session.NewID(now), CreatedAt: now, UpdatedAt: now,
		Model: "openrouter/free", Provider: "openrouter", Cwd: cwd,
	}
	deps := replDeps{
		store:     store,
		header:    header,
		agentCtx:  &agentcore.AgentContext{},
		live:      &cli.LiveConfig{Model: "openrouter/free", ProviderName: "openrouter", Provider: &replProvider{}},
		reg:       agenttool.NewToolRegistry(),
		slash:     runtime.NewSlashRegistry(),
		creds:     provider.NewCredentialStore(nil),
		cwd:       cwd,
		telemetry: cli.NewTelemetryHolder(),
		hookDeps:  run.HookDeps{SessionID: header.ID},
	}
	return deps, store, cwd
}

func seedStoredSession(t *testing.T, store *session.Store, h session.SessionHeader, msgs agentcore.MessageList) session.SessionHeader {
	t.Helper()
	if err := store.Save(h, msgs); err != nil {
		t.Fatalf("Save %s: %v", h.ID, err)
	}
	res, err := store.LoadResumed(h.ID)
	if err != nil {
		t.Fatalf("LoadResumed %s: %v", h.ID, err)
	}
	return res.Header
}

func seedMsgs(texts ...string) agentcore.MessageList {
	msgs := make(agentcore.MessageList, 0, len(texts))
	for i, text := range texts {
		if i%2 == 0 {
			msgs = append(msgs, agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent(text)}})
		} else {
			msgs = append(msgs, agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, Content: agentcore.ContentList{agentcore.NewTextContent(text)}})
		}
	}
	return msgs
}

func TestRunRenamePersistsName(t *testing.T) {
	deps, store, cwd := newSessionDeps(t)
	deps.header = seedStoredSession(t, store, deps.header, seedMsgs("hi"))
	var out bytes.Buffer
	runRename(&out, &deps, "/rename auth-refactor")
	if deps.header.Name != "auth-refactor" {
		t.Errorf("deps.header.Name = %q", deps.header.Name)
	}
	h, entries, err := store.LoadEntries(deps.header.ID)
	if err != nil {
		t.Fatalf("LoadEntries: %v", err)
	}
	if h.Name != "auth-refactor" || len(entries) != 1 {
		t.Errorf("stored name=%q entries=%d", h.Name, len(entries))
	}
	if h.Cwd != cwd {
		t.Errorf("rename lost cwd: %q", h.Cwd)
	}
}

func TestRunResumeSwitchesContextAndHookBinding(t *testing.T) {
	deps, store, cwd := newSessionDeps(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	deps.header = seedStoredSession(t, store, deps.header, seedMsgs("current"))
	other := seedStoredSession(t, store, session.SessionHeader{
		ID: "other-id", Name: "other", Cwd: cwd, Model: "openrouter/free", Provider: "openrouter",
		CreatedAt: now, UpdatedAt: now.Add(time.Minute),
	}, seedMsgs("q1", "a1", "q2", "a2"))

	var out bytes.Buffer
	runResume(&out, &deps, "/resume other")
	if deps.header.ID != other.ID {
		t.Fatalf("resumed session = %q, want %q", deps.header.ID, other.ID)
	}
	if len(deps.agentCtx.Messages) != 4 {
		t.Fatalf("resumed messages = %d, want 4", len(deps.agentCtx.Messages))
	}
	if deps.persisted != 4 {
		t.Errorf("persisted = %d, want 4", deps.persisted)
	}
	if deps.curLeaf == "" {
		t.Error("curLeaf should point at the resumed active leaf")
	}
	if deps.hookDeps.SessionID != other.ID {
		t.Errorf("hook session = %q, want %q", deps.hookDeps.SessionID, other.ID)
	}
	wantPath, _ := store.Path(other.ID)
	if deps.hookDeps.TranscriptPath != wantPath {
		t.Errorf("transcript path = %q, want %q", deps.hookDeps.TranscriptPath, wantPath)
	}

	// Numbered selection uses the current project's most-recent list.
	out.Reset()
	runResume(&out, &deps, "/resume 1")
	if deps.header.ID != other.ID {
		t.Errorf("numbered resume picked %q, want most recent %q", deps.header.ID, other.ID)
	}

	// A name shared by two sessions in this project is ambiguous.
	seedStoredSession(t, store, session.SessionHeader{ID: "dup1", Name: "dup", Cwd: cwd, Model: "openrouter/free", Provider: "openrouter", CreatedAt: now, UpdatedAt: now}, seedMsgs("a"))
	seedStoredSession(t, store, session.SessionHeader{ID: "dup2", Name: "dup", Cwd: cwd, Model: "openrouter/free", Provider: "openrouter", CreatedAt: now, UpdatedAt: now}, seedMsgs("b"))
	out.Reset()
	runResume(&out, &deps, "/resume dup")
	if !strings.Contains(out.String(), "matches 2 sessions") {
		t.Errorf("ambiguous resume output = %q", out.String())
	}
	if deps.header.ID != other.ID {
		t.Errorf("ambiguous resume switched session to %q", deps.header.ID)
	}
}

func TestRunResumeListsProjectByDefaultAndAllOnFlag(t *testing.T) {
	deps, store, cwd := newSessionDeps(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	seedStoredSession(t, store, session.SessionHeader{ID: "mine", Name: "mine", Cwd: cwd, Model: "openrouter/free", Provider: "openrouter", CreatedAt: now, UpdatedAt: now}, seedMsgs("x"))
	otherProject := t.TempDir()
	seedStoredSession(t, store, session.SessionHeader{ID: "theirs", Name: "theirs", Cwd: otherProject, Model: "openrouter/free", Provider: "openrouter", CreatedAt: now, UpdatedAt: now}, seedMsgs("y"))

	var out bytes.Buffer
	runResume(&out, &deps, "/resume")
	if !strings.Contains(out.String(), "mine") || strings.Contains(out.String(), "theirs") {
		t.Errorf("default /resume should list only the current project:\n%s", out.String())
	}
	out.Reset()
	runResume(&out, &deps, "/resume --all")
	if !strings.Contains(out.String(), "mine") || !strings.Contains(out.String(), "theirs") {
		t.Errorf("/resume --all should list every project:\n%s", out.String())
	}
}

func TestRunBranchCreatesIndependentSession(t *testing.T) {
	deps, store, cwd := newSessionDeps(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	src := seedStoredSession(t, store, session.SessionHeader{
		ID: "src", Name: "original", Cwd: cwd, Model: "openrouter/free", Provider: "openrouter",
		CreatedAt: now, UpdatedAt: now,
	}, seedMsgs("hello there", "hi"))
	res, err := store.LoadResumed(src.ID)
	if err != nil {
		t.Fatalf("LoadResumed: %v", err)
	}
	deps.header = res.Header
	deps.agentCtx.Messages = res.Messages
	deps.curLeaf = res.LeafID
	deps.persisted = len(res.Messages)

	var out bytes.Buffer
	runBranch(&out, &deps, "/branch try-streaming")
	if deps.header.ID == src.ID || deps.header.ParentSession != src.ID {
		t.Fatalf("branch header = %+v", deps.header)
	}
	if deps.header.Name != "try-streaming" {
		t.Errorf("branch name = %q", deps.header.Name)
	}
	if len(deps.agentCtx.Messages) != 2 || deps.persisted != 2 {
		t.Errorf("branch context = %d persisted=%d", len(deps.agentCtx.Messages), deps.persisted)
	}
	origRes, err := store.LoadResumed(src.ID)
	if err != nil {
		t.Fatalf("original reload: %v", err)
	}
	if len(origRes.Messages) != 2 || origRes.Header.Name != "original" {
		t.Errorf("original session mutated: %+v", origRes.Header)
	}
	branchRes, err := store.LoadResumed(deps.header.ID)
	if err != nil {
		t.Fatalf("branch reload: %v", err)
	}
	if len(branchRes.Messages) != 2 || branchRes.Header.Name != "try-streaming" {
		t.Errorf("branch persisted state = %+v", branchRes.Header)
	}
}

func TestRunClearSavesPreviousAndMovesName(t *testing.T) {
	deps, store, cwd := newSessionDeps(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	old := seedStoredSession(t, store, session.SessionHeader{
		ID: "old", Name: "work", Cwd: cwd, Model: "openrouter/free", Provider: "openrouter",
		CreatedAt: now, UpdatedAt: now,
	}, seedMsgs("hello", "world"))
	res, _ := store.LoadResumed(old.ID)
	deps.header = res.Header
	deps.agentCtx.Messages = res.Messages
	deps.curLeaf = res.LeafID
	deps.persisted = len(res.Messages)

	var out bytes.Buffer
	runClear(&out, &deps, "/clear")
	if deps.header.ID == old.ID {
		t.Fatal("/clear must create a new session id")
	}
	if deps.header.Name != "work" {
		t.Errorf("new session name = %q, want moved name work", deps.header.Name)
	}
	if len(deps.agentCtx.Messages) != 0 || deps.persisted != 0 || deps.curLeaf != "" {
		t.Errorf("cleared context not empty: msgs=%d persisted=%d leaf=%q", len(deps.agentCtx.Messages), deps.persisted, deps.curLeaf)
	}
	oldRes, err := store.LoadResumed(old.ID)
	if err != nil {
		t.Fatalf("old session lost: %v", err)
	}
	if len(oldRes.Messages) != 2 || oldRes.Header.Name != "" {
		t.Errorf("old session after clear = len %d name %q", len(oldRes.Messages), oldRes.Header.Name)
	}
	newRes, err := store.LoadResumed(deps.header.ID)
	if err != nil {
		t.Fatalf("new session missing: %v", err)
	}
	if len(newRes.Messages) != 0 || newRes.Header.Name != "work" {
		t.Errorf("new persisted session = %+v", newRes.Header)
	}

	// With an explicit name, the old session gets it and the new one is unnamed.
	out.Reset()
	runClear(&out, &deps, "/clear archived-task")
	// The session just cleared is the one created above; find it by parent? It
	// was the current session before the second clear, now saved as archived-task.
	headers, err := store.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	foundArchived := false
	for _, h := range headers {
		if h.ID == newRes.Header.ID {
			if h.Name != "archived-task" || len(h.Cwd) == 0 {
				t.Errorf("previous session after named clear = %+v", h)
			}
			foundArchived = true
		}
		if h.ID == deps.header.ID && h.Name != "" {
			t.Errorf("new session after named clear should be unnamed, got %q", h.Name)
		}
	}
	if !foundArchived {
		t.Error("previous session not found after named clear")
	}
}

func TestRunTreePersistsActiveLeaf(t *testing.T) {
	deps, store, cwd := newSessionDeps(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	h := session.SessionHeader{
		ID: "branchy", Cwd: cwd, Model: "openrouter/free", Provider: "openrouter",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := store.Save(h, seedMsgs("root")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	_, entries, _ := store.LoadEntries("branchy")
	root := entries[0].ID
	leftLeaf, err := store.AppendBranch(h, root, seedMsgs("left-q", "left-a"))
	if err != nil {
		t.Fatalf("AppendBranch left: %v", err)
	}
	rightLeaf, err := store.AppendBranch(h, root, seedMsgs("right-q"))
	if err != nil {
		t.Fatalf("AppendBranch right: %v", err)
	}
	if err := store.SetActiveLeaf("branchy", leftLeaf); err != nil {
		t.Fatalf("SetActiveLeaf: %v", err)
	}
	res, err := store.LoadResumed("branchy")
	if err != nil {
		t.Fatalf("LoadResumed: %v", err)
	}
	deps.header = res.Header
	deps.agentCtx.Messages = res.Messages
	deps.curLeaf = res.LeafID
	deps.persisted = len(res.Messages)

	_, entries, _ = store.LoadEntries("branchy")
	lines := session.RenderTreeLines(entries, deps.curLeaf)
	target := 0
	for i, l := range lines {
		if l.Entry.ID == rightLeaf {
			target = i + 1
		}
	}
	if target == 0 {
		t.Fatal("right branch not found in rendered tree")
	}
	var out bytes.Buffer
	runTree(&out, &deps, fmt.Sprintf("/tree %d", target))
	if deps.curLeaf != rightLeaf {
		t.Fatalf("curLeaf = %q, want %q", deps.curLeaf, rightLeaf)
	}
	stored, err := store.LoadResumed("branchy")
	if err != nil {
		t.Fatalf("LoadResumed: %v", err)
	}
	if stored.LeafID != rightLeaf {
		t.Errorf("persisted active leaf = %q, want %q", stored.LeafID, rightLeaf)
	}
	if len(stored.Messages) != 2 || agentcore.ContentToText(stored.Messages[1].(agentcore.UserMessage).Content) != "right-q" {
		t.Errorf("persisted branch messages = %d", len(stored.Messages))
	}
}
