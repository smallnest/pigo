package headless

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/session"
)

func seedHeadlessStore(t *testing.T) (*session.Store, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("PIGO_HOME", home)
	store, err := session.NewStore(filepath.Join(home, "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return store, home
}

func TestMostRecentProjectSessionID(t *testing.T) {
	store, _ := seedHeadlessStore(t)
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	projectA := t.TempDir()
	projectB := t.TempDir()
	save := func(id, cwd string, updated time.Time) {
		t.Helper()
		h := session.SessionHeader{ID: id, Cwd: cwd, CreatedAt: now, UpdatedAt: updated}
		if err := store.Save(h, agentcore.MessageList{textUser("hi")}); err != nil {
			t.Fatalf("Save %s: %v", id, err)
		}
	}
	save("a-old", projectA, now)
	save("a-new", projectA, now.Add(time.Minute))
	save("b-newest", projectB, now.Add(2*time.Minute))

	got, err := MostRecentProjectSessionID(projectA)
	if err != nil {
		t.Fatalf("MostRecentProjectSessionID: %v", err)
	}
	if got != "a-new" {
		t.Errorf("most recent in project A = %q, want a-new", got)
	}
	got, err = MostRecentProjectSessionID(t.TempDir())
	if err != nil {
		t.Fatalf("empty project: %v", err)
	}
	if got != "" {
		t.Errorf("empty project result = %q, want empty", got)
	}
}

func TestFormatSessionListShowsNameModelProject(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 30, 0, 0, time.UTC)
	headers := []session.SessionHeader{{
		ID:        "20261221-103000-1",
		Name:      "auth-refactor",
		Model:     "claude-sonnet",
		Provider:  "anthropic",
		Cwd:       "/work/pigo",
		UpdatedAt: now,
	}}
	out := FormatSessionList(headers, true)
	for _, want := range []string{"  1. auth-refactor (20261221-103000-1)", "claude-sonnet (anthropic)", "/work/pigo"} {
		if !strings.Contains(out, want) {
			t.Errorf("listing missing %q:\n%s", want, out)
		}
	}
}

func TestResolveSessionRefInStorePathImportAndName(t *testing.T) {
	store, _ := seedHeadlessStore(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	cwd := t.TempDir()
	src := session.SessionHeader{
		ID:        "src",
		Name:      "named-session",
		Cwd:       cwd,
		Model:     "m",
		Provider:  "p",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.Save(src, agentcore.MessageList{textUser("hello")}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	got, err := ResolveSessionRefInStore(store, "named-session", cwd, now)
	if err != nil || got.ID != "src" {
		t.Fatalf("resolve by name = %+v, %v", got, err)
	}
	got, err = ResolveSessionRefInStore(store, "src", cwd, now)
	if err != nil || got.ID != "src" {
		t.Fatalf("resolve by id = %+v, %v", got, err)
	}

	// An external transcript path is imported as a new session and preserves
	// its runtime config and name.
	exportPath := filepath.Join(t.TempDir(), "transcript.jsonl")
	if _, err := store.Export("src", exportPath); err != nil {
		t.Fatalf("Export: %v", err)
	}
	imported, err := ResolveSessionRefInStore(store, exportPath, cwd, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("resolve path: %v", err)
	}
	if imported.ID == "src" || imported.ParentSession != "src" || imported.Name != "named-session" {
		t.Errorf("imported header = %+v", imported)
	}

	if _, err := ResolveSessionRefInStore(store, "no-such", cwd, now); !errors.Is(err, session.ErrSessionNotFound) {
		t.Errorf("missing ref err = %v, want ErrSessionNotFound", err)
	}
}

func TestPickSession(t *testing.T) {
	headers := []session.SessionHeader{
		{ID: "first", Name: "one"},
		{ID: "second", Name: "two"},
	}
	var out bytes.Buffer
	got, err := PickSession(strings.NewReader("2\n"), &out, headers)
	if err != nil {
		t.Fatalf("PickSession: %v", err)
	}
	if got.ID != "second" {
		t.Errorf("picked = %q, want second", got.ID)
	}
	if !strings.Contains(out.String(), "2. two (second)") {
		t.Errorf("picker listing missing numbered row:\n%s", out.String())
	}
	if _, err := PickSession(strings.NewReader("9\n"), &out, headers); err == nil {
		t.Error("out-of-range selection should error")
	}
	if _, err := PickSession(strings.NewReader("\n"), &out, headers); err == nil {
		t.Error("empty selection should error")
	}
}

func TestOpenHeadlessSessionResumedBranchAndConfig(t *testing.T) {
	store, _ := seedHeadlessStore(t)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	cwd := t.TempDir()
	h := session.SessionHeader{
		ID:        "branchy",
		Cwd:       cwd,
		Model:     "old-model",
		Provider:  "openrouter",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.Save(h, agentcore.MessageList{textUser("root")}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	_, entries, _ := store.LoadEntries("branchy")
	root := entries[0].ID
	if _, err := store.AppendBranch(h, root, agentcore.MessageList{textUser("left")}); err != nil {
		t.Fatalf("AppendBranch left: %v", err)
	}
	rightLeaf, err := store.AppendBranch(h, root, agentcore.MessageList{textUser("right")})
	if err != nil {
		t.Fatalf("AppendBranch right: %v", err)
	}
	if err := store.SetActiveLeaf("branchy", rightLeaf); err != nil {
		t.Fatalf("SetActiveLeaf: %v", err)
	}

	prior, hs, err := openHeadlessSessionWithConfig(sessionOpenConfig{
		ResumeID:      "branchy",
		Model:         "new-model",
		ProviderName:  "deepseek",
		Connection:    "work",
		BaseURL:       "https://example.test/v1",
		Protocol:      "openai",
		ThinkingLevel: "high",
		SystemPrompt:  "fallback",
	})
	if err != nil {
		t.Fatalf("openHeadlessSessionWithConfig: %v", err)
	}
	if len(prior) != 2 {
		t.Fatalf("prior messages = %d, want 2 (active branch only)", len(prior))
	}
	if got := agentcore.ContentToText(prior[1].(agentcore.UserMessage).Content); got != "right" {
		t.Errorf("resumed branch message = %q, want right", got)
	}
	if hs.curLeaf != rightLeaf || hs.persisted != 2 {
		t.Errorf("cursor leaf=%q persisted=%d, want %q/2", hs.curLeaf, hs.persisted, rightLeaf)
	}
	if hs.header.Model != "new-model" || hs.header.Provider != "deepseek" ||
		hs.header.Connection != "work" || hs.header.BaseURL != "https://example.test/v1" ||
		hs.header.Protocol != "openai" || hs.header.ThinkingLevel != "high" {
		t.Errorf("resumed header runtime = %+v", hs.header)
	}
}

func TestResolveSessionRefInStoreMissingPath(t *testing.T) {
	store, _ := seedHeadlessStore(t)
	missing := filepath.Join(t.TempDir(), "missing.jsonl")
	if _, err := os.Stat(missing); err == nil {
		t.Fatal("test precondition: file must not exist")
	}
	if _, err := ResolveSessionRefInStore(store, missing, t.TempDir(), time.Now()); !errors.Is(err, session.ErrSessionNotFound) {
		t.Errorf("missing path err = %v, want not found", err)
	}
}
