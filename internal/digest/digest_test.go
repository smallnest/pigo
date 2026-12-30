package digest

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/smallnest/pigo/internal/agentcore"
)

func textMsg(text string) agentcore.ContentList {
	return agentcore.ContentList{agentcore.NewTextContent(text)}
}

func TestTruncateRunes(t *testing.T) {
	if got := TruncateRunes("", 10); got != "" {
		t.Errorf("empty = %q, want empty", got)
	}
	if got := TruncateRunes("short", 10); got != "short" {
		t.Errorf("unclipped = %q", got)
	}
	if got := TruncateRunes("abcdef", 4); got != "abc…" {
		t.Errorf("clipped = %q, want abc…", got)
	}
	if got := TruncateRunes("abcdef", 1); got != "…" {
		t.Errorf("max 1 = %q, want …", got)
	}
	if got := TruncateRunes("abcdef", 0); got != "" {
		t.Errorf("max 0 = %q, want empty", got)
	}
	// Clipping counts runes, never bytes.
	if got := TruncateRunes(strings.Repeat("中", 5), 3); utf8.RuneCountInString(got) != 3 {
		t.Errorf("rune clip = %q (%d runes)", got, utf8.RuneCountInString(got))
	}
}

func TestBuildTranscriptEmpty(t *testing.T) {
	if got := BuildTranscript(nil); got != "" {
		t.Fatalf("nil transcript = %q, want empty", got)
	}
	// A message with no renderable text yields nothing.
	msgs := agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser},
		agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant},
	}
	if got := BuildTranscript(msgs); got != "" {
		t.Fatalf("textless transcript = %q, want empty", got)
	}
}

func TestBuildTranscriptRolesAndToolCalls(t *testing.T) {
	msgs := agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: textMsg("fix the failing tests")},
		agentcore.AssistantMessage{
			RoleField: agentcore.RoleAssistant,
			Content: agentcore.ContentList{
				agentcore.NewTextContent("Updated the parser; tests are running."),
				agentcore.ToolCallContent{
					ID:        "1",
					Name:      "bash",
					Arguments: json.RawMessage(`{"command":"go  test ./..."}`),
				},
			},
		},
		agentcore.ToolResultMessage{RoleField: agentcore.RoleToolResult, Content: textMsg("ok")},
	}
	got := BuildTranscript(msgs)
	for _, want := range []string{
		"[User]: fix the failing tests",
		"[Assistant]: Updated the parser",
		`[Assistant tool calls]: bash({"command":"go test ./..."})`,
		"[Tool result]: ok",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("transcript missing %q:\n%s", want, got)
		}
	}
	// Entries keep conversation order.
	if strings.Index(got, "[User]: ") > strings.Index(got, "[Assistant]: ") {
		t.Errorf("transcript order wrong:\n%s", got)
	}
}

func TestBuildTranscriptLeadsWithCompactionSummary(t *testing.T) {
	msgs := agentcore.MessageList{
		agentcore.CompactionMessage{RoleField: agentcore.RoleCompaction, Summary: "earlier work\non the parser"},
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: textMsg("now the tests")},
		agentcore.CompactionMessage{RoleField: agentcore.RoleCompaction, Summary: "second summary is ignored"},
	}
	got := BuildTranscript(msgs)
	if !strings.HasPrefix(got, "[Compaction summary]: earlier work on the parser\n\n") {
		t.Fatalf("compaction summary should lead and be collapsed, got:\n%s", got)
	}
	if strings.Contains(got, "second summary") {
		t.Fatalf("only the first compaction summary should be used, got:\n%s", got)
	}
	if !strings.Contains(got, "[User]: now the tests") {
		t.Fatalf("conversation tail missing:\n%s", got)
	}
}

func TestBuildTranscriptStaysBounded(t *testing.T) {
	msgs := make(agentcore.MessageList, 0, 200)
	for i := 0; i < 100; i++ {
		msgs = append(msgs,
			agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: textMsg(strings.Repeat("u", 3000))},
			agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, Content: textMsg(strings.Repeat("a", 3000))},
		)
	}
	got := BuildTranscript(msgs)
	if n := utf8.RuneCountInString(got); n > MaxPromptChars {
		t.Fatalf("transcript length = %d, want <= %d", n, MaxPromptChars)
	}
	if !strings.Contains(got, "[Assistant]: ") || !strings.Contains(got, "[User]: ") {
		t.Fatal("bounded transcript should retain recent conversation entries")
	}
	// The newest entry survives: clipping drops the oldest history first.
	msgs = append(msgs, agentcore.UserMessage{
		RoleField: agentcore.RoleUser,
		Content:   textMsg("the very latest question"),
	})
	got = BuildTranscript(msgs)
	if !strings.Contains(got, "the very latest question") {
		t.Fatalf("newest entry dropped:\n%s", got)
	}
}
