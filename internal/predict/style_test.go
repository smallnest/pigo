package predict

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/digest"
	"github.com/smallnest/pigo/internal/memory"
	"github.com/smallnest/pigo/internal/session"
)

// fakeSearcher is a stub predict.MemorySearcher that records the options it was
// asked for and returns canned hits (or a canned error).
type fakeSearcher struct {
	results []memory.SearchResult
	err     error
	queries []string
	opts    []memory.SearchOptions
}

func (s *fakeSearcher) Search(query string, opts memory.SearchOptions) ([]memory.SearchResult, error) {
	s.queries = append(s.queries, query)
	s.opts = append(s.opts, opts)
	if s.err != nil {
		return nil, s.err
	}
	var out []memory.SearchResult
	for _, r := range s.results {
		if opts.Type != "" && string(r.Type) != opts.Type {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// fakeSessions is a stub predict.SessionSource backed by in-memory headers and
// transcripts.
type fakeSessions struct {
	headers map[string]session.SessionHeader
	msgs    map[string]agentcore.MessageList
	order   []string
	listErr error
	loadErr error
}

func (s *fakeSessions) List() ([]session.SessionHeader, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	out := make([]session.SessionHeader, 0, len(s.order))
	for _, id := range s.order {
		if h, ok := s.headers[id]; ok {
			out = append(out, h)
		}
	}
	return out, nil
}

func (s *fakeSessions) Load(id string) (session.SessionHeader, agentcore.MessageList, error) {
	if s.loadErr != nil {
		return session.SessionHeader{}, nil, s.loadErr
	}
	return s.headers[id], s.msgs[id], nil
}

func userMsg(text string) agentcore.UserMessage {
	return agentcore.UserMessage{
		RoleField: agentcore.RoleUser,
		Content:   agentcore.ContentList{agentcore.NewTextContent(text)},
	}
}

func TestCollectStyleFromMemoryAndSessions(t *testing.T) {
	mem := &fakeSearcher{results: []memory.SearchResult{
		{Type: memory.TypeUser, Snippet: "prefers <<concise>> Chinese replies ..."},
		{Type: memory.TypeFeedback, Snippet: "always run <<go test ./...>> before committing"},
		{Type: memory.TypeProject, Snippet: "project layout: internal/..."},
	}}
	sessions := &fakeSessions{
		headers: map[string]session.SessionHeader{
			"current": {ID: "current", Cwd: "/work/proj"},
			"other":   {ID: "other", Cwd: "/work/elsewhere"},
			"past1":   {ID: "past1", Cwd: "/work/proj"},
		},
		order: []string{"current", "past1", "other"},
		msgs: map[string]agentcore.MessageList{
			"current": {userMsg("in the live conversation")},
			"past1": {
				userMsg("修一下 build 报错"),
				agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, Content: agentcore.ContentList{agentcore.NewTextContent("done")}},
				userMsg("再加个测试"),
			},
			"other": {userMsg("other project prompt")},
		},
	}
	msgs := agentcore.MessageList{userMsg("帮我看看 predict 功能")}

	got := CollectStyle(context.Background(), StyleSources{
		Memory:           mem,
		Sessions:         sessions,
		ProjectDir:       "/work/proj",
		CurrentSessionID: "current",
	}, msgs)

	want := []string{
		"prefers concise Chinese replies", // << >> markers stripped, trailing ... dropped
		"always run go test ./... before committing",
		"再加个测试", // most recent past prompt first
		"修一下 build 报错",
	}
	if len(got) != len(want) {
		t.Fatalf("CollectStyle = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("sample[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if len(mem.queries) != 2 {
		t.Fatalf("memory searches = %d, want 2 (user + feedback)", len(mem.queries))
	}
	for _, q := range mem.queries {
		if q != "帮我看看 predict 功能" {
			t.Errorf("search query = %q, want latest user text", q)
		}
	}
	for _, o := range mem.opts {
		if !o.ReconcileFirst || !o.NoRecordRecall {
			t.Errorf("search opts = %+v, want ReconcileFirst and NoRecordRecall", o)
		}
	}
	if mem.opts[0].Type != string(memory.TypeUser) || mem.opts[1].Type != string(memory.TypeFeedback) {
		t.Errorf("searched types = %q, %q", mem.opts[0].Type, mem.opts[1].Type)
	}
}

func TestCollectStyleSkipsSystemReminderAndAssistant(t *testing.T) {
	sessions := &fakeSessions{
		headers: map[string]session.SessionHeader{"past": {ID: "past", Cwd: "/work/proj"}},
		order:   []string{"past"},
		msgs: map[string]agentcore.MessageList{
			"past": {
				userMsg("<system-reminder>injected</system-reminder>"),
				userMsg("real question"),
				agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, Content: agentcore.ContentList{agentcore.NewTextContent("answer")}},
			},
		},
	}
	got := CollectStyle(context.Background(), StyleSources{Sessions: sessions, ProjectDir: "/work/proj"}, nil)
	if len(got) != 1 || got[0] != "real question" {
		t.Fatalf("CollectStyle = %#v, want only the real user prompt", got)
	}
}

func TestCollectStyleFailOpen(t *testing.T) {
	msgs := agentcore.MessageList{userMsg("hi")}

	if got := CollectStyle(context.Background(), StyleSources{}, msgs); len(got) != 0 {
		t.Errorf("nil sources = %#v, want no samples", got)
	}

	failing := StyleSources{
		Memory:           &fakeSearcher{err: errors.New("fts unavailable")},
		Sessions:         &fakeSessions{listErr: errors.New("store unreadable")},
		ProjectDir:       "/work/proj",
		CurrentSessionID: "x",
	}
	if got := CollectStyle(context.Background(), failing, msgs); len(got) != 0 {
		t.Errorf("erroring sources = %#v, want no samples", got)
	}

	loadFail := StyleSources{
		Sessions: &fakeSessions{
			headers: map[string]session.SessionHeader{"past": {ID: "past", Cwd: "/work/proj"}},
			order:   []string{"past"},
			loadErr: errors.New("corrupt session"),
		},
		ProjectDir: "/work/proj",
	}
	if got := CollectStyle(context.Background(), loadFail, msgs); len(got) != 0 {
		t.Errorf("unreadable session = %#v, want no samples", got)
	}

	// A partial failure on memory must not suppress the session samples.
	partial := StyleSources{
		Memory: &fakeSearcher{err: errors.New("boom")},
		Sessions: &fakeSessions{
			headers: map[string]session.SessionHeader{"past": {ID: "past", Cwd: "/work/proj"}},
			order:   []string{"past"},
			msgs:    map[string]agentcore.MessageList{"past": {userMsg("still here")}},
		},
		ProjectDir: "/work/proj",
	}
	if got := CollectStyle(context.Background(), partial, msgs); len(got) != 1 || got[0] != "still here" {
		t.Errorf("partial failure = %#v, want the session sample", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := CollectStyle(ctx, partial, msgs); len(got) != 0 {
		t.Errorf("cancelled context = %#v, want no samples", got)
	}
}

func TestBuildStyleBlockDedupesAndBudgets(t *testing.T) {
	if got := buildStyleBlock(nil); got != "" {
		t.Fatalf("empty samples = %q, want empty block", got)
	}
	if got := buildStyleBlock([]string{"  ", "\n"}); got != "" {
		t.Fatalf("blank samples = %q, want empty block", got)
	}

	// Duplicates collapse, and multi-line samples flatten to one line.
	got := buildStyleBlock([]string{"短句", "短句", "line one\nline two"})
	if got != "- 短句\n- line one line two" {
		t.Errorf("block = %q", got)
	}

	// A single over-long sample is truncated to the per-sample cap.
	long := strings.Repeat("中", maxStyleSampleChars+50)
	got = buildStyleBlock([]string{long})
	if n := utf8.RuneCountInString(strings.TrimPrefix(got, "- ")); n > maxStyleSampleChars {
		t.Errorf("sample length = %d, want <= %d", n, maxStyleSampleChars)
	}

	// Many samples are capped both in count and in total characters.
	many := make([]string, 0, 40)
	for i := 0; i < 40; i++ {
		many = append(many, strings.Repeat("x", maxStyleSampleChars)+string(rune('a'+i%26))+strings.Repeat("y", i))
	}
	got = buildStyleBlock(many)
	if n := utf8.RuneCountInString(got); n > maxStyleChars {
		t.Errorf("block length = %d, want <= %d", n, maxStyleChars)
	}
	if lines := strings.Count(got, "\n- ") + 1; lines > maxStyleSamples {
		t.Errorf("lines = %d, want <= %d", lines, maxStyleSamples)
	}
}

func TestGenerateIncludesStyleBlock(t *testing.T) {
	msgs := agentcore.MessageList{userMsg("fix parser")}

	// No style: the prompt is exactly the memory-less prompt (no style section,
	// no <user_style> block).
	plain := &fakeProvider{reply: "run tests"}
	if _, err := Generate(context.Background(), Config{Provider: plain, Model: "m"}, msgs); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	plainUser := digest.TextOf(plain.req.Context.Messages[0].(agentcore.UserMessage).Content)
	if strings.Contains(plainUser, "<user_style>") {
		t.Errorf("no-style prompt unexpectedly contains <user_style>:\n%s", plainUser)
	}
	if plain.req.Context.SystemPrompt != systemPrompt {
		t.Errorf("no-style system prompt changed:\n%s", plain.req.Context.SystemPrompt)
	}
	if !strings.HasPrefix(plainUser, "<conversation>\n") {
		t.Errorf("no-style user content should start with <conversation>:\n%s", plainUser)
	}

	// With style: the block leads the user message and the system prompt
	// instructs the model to mirror it.
	styled := &fakeProvider{reply: "跑一下测试"}
	if _, err := Generate(context.Background(), Config{
		Provider: styled,
		Model:    "m",
		Style:    []string{"修 bug 的时候直接说结论", "别啰嗦"},
	}, msgs); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	styledUser := digest.TextOf(styled.req.Context.Messages[0].(agentcore.UserMessage).Content)
	if !strings.HasPrefix(styledUser, "<user_style>\n") {
		t.Errorf("styled prompt should start with <user_style>:\n%s", styledUser)
	}
	for _, want := range []string{"- 修 bug 的时候直接说结论", "- 别啰嗦", "<conversation>\n[User]: fix parser", "Predict the user's next message"} {
		if !strings.Contains(styledUser, want) {
			t.Errorf("styled prompt missing %q:\n%s", want, styledUser)
		}
	}
	if !strings.Contains(styled.req.Context.SystemPrompt, stylePromptSection) {
		t.Errorf("styled system prompt missing style section:\n%s", styled.req.Context.SystemPrompt)
	}
	if strings.Contains(plain.req.Context.SystemPrompt, stylePromptSection) {
		t.Error("no-style system prompt must not carry the style section")
	}
}
