package session

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
)

func oneUser(text string) agentcore.MessageList {
	return agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent(text)}},
	}
}

func TestProjectIDMatchesAbsoluteAndRelativePaths(t *testing.T) {
	dir := t.TempDir()
	// os.Getwd resolves symlinks (e.g. /var -> /private/var on macOS), while
	// t.TempDir returns the unresolved form; normalize before comparing.
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	want := ProjectID(dir)
	if want == "" || len(want) != 12 {
		t.Fatalf("ProjectID(%q) = %q, want 12 hex chars", dir, want)
	}
	orig, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Chdir: %v", err)
	}
	if got := ProjectID("."); got != want {
		t.Errorf("ProjectID(relative) = %q, want %q", got, want)
	}
	if ProjectID("") != "" {
		t.Errorf("ProjectID(empty) should be empty")
	}
}

func TestListForProjectAndResolve(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	projectA := t.TempDir()
	projectB := t.TempDir()
	save := func(id, name, cwd string, updated time.Time) {
		t.Helper()
		h := SessionHeader{ID: id, Name: name, Cwd: cwd, CreatedAt: now, UpdatedAt: updated}
		if err := s.Save(h, oneUser("hi")); err != nil {
			t.Fatalf("Save %s: %v", id, err)
		}
	}
	save("a1", "refactor", projectA, now)
	save("a2", "review", projectA, now.Add(time.Minute))
	save("b1", "refactor", projectB, now.Add(2*time.Minute))
	save("old", "", "", now)

	headers, err := s.ListForProject(projectA)
	if err != nil {
		t.Fatalf("ListForProject: %v", err)
	}
	if len(headers) != 2 || headers[0].ID != "a2" || headers[1].ID != "a1" {
		t.Fatalf("ListForProject = %+v, want [a2 a1]", headers)
	}

	// Exact id reaches any project.
	h, err := s.Resolve("b1", projectA)
	if err != nil || h.ID != "b1" {
		t.Fatalf("Resolve(id) = %+v, %v", h, err)
	}

	// A duplicated name prefers the current project.
	h, err = s.Resolve("refactor", projectA)
	if err != nil || h.ID != "a1" {
		t.Fatalf("Resolve(project name) = %+v, %v; want a1", h, err)
	}
	h, err = s.Resolve("REFACTOR", projectB)
	if err != nil || h.ID != "b1" {
		t.Fatalf("Resolve(case-folded project name) = %+v, %v; want b1", h, err)
	}

	// With no project match, a unique name anywhere resolves.
	h, err = s.Resolve("review", projectB)
	if err != nil || h.ID != "a2" {
		t.Fatalf("Resolve(cross-project name) = %+v, %v; want a2", h, err)
	}

	if _, err := s.Resolve("missing", projectA); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("Resolve(missing) err = %v, want ErrSessionNotFound", err)
	}

	// Two sessions with the same name in one scope are ambiguous.
	save("a3", "review", projectA, now.Add(3*time.Minute))
	_, err = s.Resolve("review", projectA)
	if !errors.Is(err, ErrSessionAmbiguous) {
		t.Fatalf("Resolve(ambiguous) err = %v, want ErrSessionAmbiguous", err)
	}
	var ambiguous *AmbiguousError
	if !errors.As(err, &ambiguous) || len(ambiguous.Candidates) != 2 {
		t.Errorf("ambiguous error = %#v, want 2 candidates", err)
	}
}

func TestResolveProjectScopeBeatsOtherProjectExact(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	projectA := t.TempDir()
	projectB := t.TempDir()
	for _, h := range []SessionHeader{
		{ID: "a1", Name: "Fix-Bug", Cwd: projectA, CreatedAt: now, UpdatedAt: now},
		{ID: "b1", Name: "fix-bug", Cwd: projectB, CreatedAt: now, UpdatedAt: now},
	} {
		if err := s.Save(h, oneUser("hi")); err != nil {
			t.Fatalf("Save %s: %v", h.ID, err)
		}
	}

	// Current-project case-insensitive match must win over another project's
	// exact match.
	h, err := s.Resolve("fix-bug", projectA)
	if err != nil || h.ID != "a1" {
		t.Fatalf("Resolve(project fold) = %+v, %v; want a1", h, err)
	}
	// From an unrelated project, the exact match wins.
	h, err = s.Resolve("fix-bug", t.TempDir())
	if err != nil || h.ID != "b1" {
		t.Fatalf("Resolve(other exact) = %+v, %v; want b1", h, err)
	}
}

func TestRenamePreservesEntriesAndUpdatedAt(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	h := SessionHeader{ID: "s1", CreatedAt: now, UpdatedAt: now}
	if err := s.Save(h, agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("hello")}},
		agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, Content: agentcore.ContentList{agentcore.NewTextContent("hi")}},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	before, entriesBefore, err := s.LoadEntries("s1")
	if err != nil {
		t.Fatalf("LoadEntries: %v", err)
	}
	renamed, err := s.Rename("s1", "  auth-refactor  ")
	if err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if renamed.Name != "auth-refactor" {
		t.Errorf("name = %q, want auth-refactor", renamed.Name)
	}
	if !renamed.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("UpdatedAt changed on rename: %v -> %v", before.UpdatedAt, renamed.UpdatedAt)
	}
	got, entriesAfter, err := s.LoadEntries("s1")
	if err != nil {
		t.Fatalf("LoadEntries after: %v", err)
	}
	if got.Name != "auth-refactor" || len(entriesAfter) != len(entriesBefore) {
		t.Fatalf("after rename header=%+v entries=%d", got, len(entriesAfter))
	}
	cleared, err := s.Rename("s1", "")
	if err != nil {
		t.Fatalf("Rename clear: %v", err)
	}
	if cleared.Name != "" {
		t.Errorf("cleared name = %q, want empty", cleared.Name)
	}
}

func TestLoadResumedUsesActiveLeafAndSetActiveLeafPersists(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	h := SessionHeader{ID: "branchy", CreatedAt: now, UpdatedAt: now}
	if err := s.Save(h, oneUser("root")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	_, entries, err := s.LoadEntries("branchy")
	if err != nil {
		t.Fatalf("LoadEntries: %v", err)
	}
	root := entries[0].ID
	if _, err := s.AppendBranch(h, root, oneUser("left")); err != nil {
		t.Fatalf("AppendBranch left: %v", err)
	}
	leftLeaf, err := s.AppendBranch(h, root, oneUser("right"))
	if err != nil {
		t.Fatalf("AppendBranch right: %v", err)
	}
	res, err := s.LoadResumed("branchy")
	if err != nil {
		t.Fatalf("LoadResumed: %v", err)
	}
	if res.LeafID != leftLeaf || len(res.Messages) != 2 {
		t.Fatalf("resumed leaf=%q len=%d, want %q/2", res.LeafID, len(res.Messages), leftLeaf)
	}

	// Switch the active leaf to the other branch and confirm resume follows it.
	_, entries, _ = s.LoadEntries("branchy")
	var leftEntry string
	for _, e := range entries {
		if e.ParentID == root && e.ID != leftLeaf {
			leftEntry = e.ID
		}
	}
	if err := s.SetActiveLeaf("branchy", leftEntry); err != nil {
		t.Fatalf("SetActiveLeaf: %v", err)
	}
	res, err = s.LoadResumed("branchy")
	if err != nil {
		t.Fatalf("LoadResumed after switch: %v", err)
	}
	if res.LeafID != leftEntry || len(res.Messages) != 2 {
		t.Fatalf("after switch leaf=%q len=%d, want %q/2", res.LeafID, len(res.Messages), leftEntry)
	}
	if text := agentcore.ContentToText(res.Messages[1].(agentcore.UserMessage).Content); text != "left" {
		t.Errorf("resumed branch text = %q, want left", text)
	}

	// Explicit empty leaf persists an empty conversation.
	if err := s.SetActiveLeaf("branchy", ""); err != nil {
		t.Fatalf("SetActiveLeaf empty: %v", err)
	}
	res, err = s.LoadResumed("branchy")
	if err != nil {
		t.Fatalf("LoadResumed empty: %v", err)
	}
	if res.LeafID != "" || len(res.Messages) != 0 {
		t.Errorf("empty leaf resume = leaf %q len %d, want empty", res.LeafID, len(res.Messages))
	}
	if err := s.SetActiveLeaf("branchy", "no-such-entry"); err == nil {
		t.Error("SetActiveLeaf accepted an unknown entry id")
	}
}

func TestForkWithOptionsInheritsConfigAndName(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	cwd := t.TempDir()
	h := SessionHeader{
		ID:            "src",
		CreatedAt:     now,
		UpdatedAt:     now,
		Model:         "claude-sonnet",
		Provider:      "anthropic",
		Connection:    "work",
		BaseURL:       "https://api.anthropic.com",
		Protocol:      "anthropic",
		ThinkingLevel: "high",
		SystemPrompt:  "sys",
		Cwd:           cwd,
	}
	if err := s.Save(h, oneUser("first prompt")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	_, entries, _ := s.LoadEntries("src")
	forked, path, err := s.ForkWithOptions("src", ForkOptions{
		LeafID: entries[len(entries)-1].ID,
		Name:   "try-streaming",
		Now:    now.Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("ForkWithOptions: %v", err)
	}
	if forked.ID == "src" || forked.ParentSession != "src" || forked.Name != "try-streaming" {
		t.Errorf("forked header = %+v", forked)
	}
	if forked.Model != h.Model || forked.Provider != h.Provider || forked.Connection != h.Connection ||
		forked.BaseURL != h.BaseURL || forked.Protocol != h.Protocol || forked.ThinkingLevel != h.ThinkingLevel ||
		forked.Cwd != cwd || forked.SystemPrompt != h.SystemPrompt {
		t.Errorf("forked header lost runtime config: %+v", forked)
	}
	if len(path) != 1 || forked.ActiveLeaf == nil || *forked.ActiveLeaf != entries[0].ID {
		t.Errorf("forked path=%d activeLeaf=%v", len(path), forked.ActiveLeaf)
	}
}

func TestImportPreservesConfigNameAndActiveLeaf(t *testing.T) {
	s := newStore(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	cwd := t.TempDir()
	h := SessionHeader{
		ID:            "orig",
		CreatedAt:     now,
		UpdatedAt:     now,
		Model:         "m",
		Provider:      "p",
		Name:          "named",
		Connection:    "conn",
		BaseURL:       "https://example.test",
		Protocol:      "openai",
		ThinkingLevel: "low",
		Cwd:           cwd,
	}
	if err := s.Save(h, oneUser("hello")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	_, entries, _ := s.LoadEntries("orig")
	root := entries[0].ID
	branchLeaf, err := s.AppendBranch(h, root, oneUser("branch"))
	if err != nil {
		t.Fatalf("AppendBranch: %v", err)
	}
	out := filepath.Join(t.TempDir(), "export.jsonl")
	if _, err := s.Export("orig", out); err != nil {
		t.Fatalf("Export: %v", err)
	}
	imported, importedEntries, err := s.Import(out, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if imported.ID == "orig" || imported.ParentSession != "orig" {
		t.Errorf("imported id/parent = %q/%q", imported.ID, imported.ParentSession)
	}
	if imported.Model != h.Model || imported.Provider != h.Provider || imported.Name != h.Name ||
		imported.Connection != h.Connection || imported.BaseURL != h.BaseURL || imported.Protocol != h.Protocol ||
		imported.ThinkingLevel != h.ThinkingLevel || imported.Cwd != cwd {
		t.Errorf("imported header lost config: %+v", imported)
	}
	if imported.ActiveLeaf == nil || *imported.ActiveLeaf != branchLeaf {
		t.Errorf("imported active leaf = %v, want %q", imported.ActiveLeaf, branchLeaf)
	}
	res, err := s.LoadResumed(imported.ID)
	if err != nil {
		t.Fatalf("LoadResumed imported: %v", err)
	}
	if len(res.Messages) != 2 || len(importedEntries) != 2 {
		t.Errorf("imported messages=%d entries=%d, want 2/2", len(res.Messages), len(importedEntries))
	}
}

func TestDefaultBranchName(t *testing.T) {
	entries := []Entry{
		{ID: "a", Message: agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("  refactor\n the   parser  ")}}},
	}
	if got := DefaultBranchName(entries); got != "refactor the parser" {
		t.Errorf("DefaultBranchName = %q", got)
	}
	long := make([]rune, 80)
	for i := range long {
		long[i] = 'a'
	}
	entries = []Entry{{ID: "a", Message: agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent(string(long))}}}}
	if got := []rune(DefaultBranchName(entries)); len(got) != 48 {
		t.Errorf("long branch name rune len = %d, want 48", len(got))
	}
	if DefaultBranchName(nil) != "" {
		t.Error("DefaultBranchName(nil) should be empty")
	}
}
