package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
)

func TestFormatSteeringPrompt(t *testing.T) {
	if got := FormatSteeringPrompt(""); got != "" {
		t.Errorf("empty = %q, want empty", got)
	}
	if got := FormatSteeringPrompt("   \t\n "); got != "" {
		t.Errorf("whitespace = %q, want empty", got)
	}

	single := FormatSteeringPrompt("  handle nil inputs  ")
	for _, want := range []string{
		"Mid-task steering guidance",
		"handle nil inputs",
		"Do NOT cancel, restart, or discard",
		"active amendment",
	} {
		if !strings.Contains(single, want) {
			t.Errorf("single formatted prompt missing %q:\n%s", want, single)
		}
	}
	if strings.Contains(single, "\n1. ") {
		t.Errorf("single steering item should not be numbered:\n%s", single)
	}

	multi := FormatSteeringPrompts([]string{"first rule", "   ", "second rule"})
	if !strings.Contains(multi, "1. first rule\n2. second rule") {
		t.Errorf("multi formatted prompt missing numbered order:\n%s", multi)
	}
}

func TestSteeringQueueLifecycle(t *testing.T) {
	var nilQ *SteeringQueue
	if n, ok := nilQ.Enqueue("x"); n != 0 || ok {
		t.Errorf("nil Enqueue = (%d, %v), want (0, false)", n, ok)
	}
	if nilQ.Len() != 0 || nilQ.Clear() != 0 || nilQ.Pending() != nil || nilQ.DrainMessages(context.Background()) != nil {
		t.Errorf("nil receiver methods should be safe no-ops")
	}

	q := NewSteeringQueue()
	if n, ok := q.Enqueue("   "); n != 0 || ok {
		t.Errorf("blank Enqueue = (%d, %v), want (0, false)", n, ok)
	}
	if n, ok := q.Enqueue("first"); n != 1 || !ok {
		t.Fatalf("Enqueue first = (%d, %v), want (1, true)", n, ok)
	}
	if n, ok := q.Enqueue("second"); n != 2 || !ok {
		t.Fatalf("Enqueue second = (%d, %v), want (2, true)", n, ok)
	}

	pending := q.Pending()
	if len(pending) != 2 || pending[0] != "first" || pending[1] != "second" {
		t.Fatalf("Pending = %v, want [first second]", pending)
	}
	// Mutating the returned copy must not affect the queue.
	pending[0] = "mutated"
	if got := q.Pending()[0]; got != "first" {
		t.Fatalf("Pending leaked internal slice: got %q, want %q", got, "first")
	}

	// Cancelled context must not consume items.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if msgs := q.DrainMessages(cancelled); msgs != nil {
		t.Fatalf("DrainMessages with cancelled ctx = %v, want nil", msgs)
	}
	if q.Len() != 2 {
		t.Fatalf("cancelled DrainMessages consumed items: Len = %d, want 2", q.Len())
	}

	msgs := q.DrainMessages(context.Background())
	if len(msgs) != 1 {
		t.Fatalf("DrainMessages len = %d, want 1 coalesced user message", len(msgs))
	}
	um, ok := msgs[0].(agentcore.UserMessage)
	if !ok {
		t.Fatalf("DrainMessages[0] type = %T, want UserMessage", msgs[0])
	}
	text := agentcore.ContentToText(um.Content)
	if !strings.Contains(text, "1. first\n2. second") {
		t.Errorf("coalesced text missing ordered directives:\n%s", text)
	}
	if q.Len() != 0 {
		t.Fatalf("Len after drain = %d, want 0", q.Len())
	}

	_, _ = q.Enqueue("drop me")
	if dropped := q.Clear(); dropped != 1 {
		t.Fatalf("Clear = %d, want 1", dropped)
	}
	if q.Len() != 0 || q.Clear() != 0 {
		t.Fatalf("queue should be empty after Clear")
	}
}

func TestSteeringQueueConcurrent(t *testing.T) {
	q := NewSteeringQueue()
	const producers = 8
	const perProducer = 50
	var wg sync.WaitGroup
	var drained []string
	var mu sync.Mutex

	for p := 0; p < producers; p++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perProducer; i++ {
				q.Enqueue("item")
				if items := q.DrainItems(context.Background()); len(items) > 0 {
					mu.Lock()
					drained = append(drained, items...)
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	if rest := q.DrainItems(context.Background()); len(rest) > 0 {
		drained = append(drained, rest...)
	}
	if want := producers * perProducer; len(drained) != want {
		t.Fatalf("total drained = %d, want %d", len(drained), want)
	}
}

func TestAgentLoopSteeringQueueToolTurn(t *testing.T) {
	q := NewSteeringQueue()
	steerer := execTool{
		name: "work",
		run: func(ctx context.Context, id string, args json.RawMessage, onUpdate agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
			q.Enqueue("switch to table-driven tests")
			return agentcore.AgentToolResult{Content: agentcore.ContentList{agentcore.NewTextContent("ok")}}, nil
		},
	}
	cfg := newRunCfg(scriptedStream([]agentcore.AssistantMessage{
		oneToolAssistant("c1", "work"),
		{RoleField: agentcore.RoleAssistant, StopReason: agentcore.StopReasonEndTurn, Content: agentcore.ContentList{agentcore.NewTextContent("updated")}},
	}), steerer)
	cfg.GetSteeringMessages = q.DrainMessages
	cfg.GetFollowUpMessages = func(ctx context.Context, _ *agentcore.AgentContext) []agentcore.AgentMessage {
		return q.DrainMessages(ctx)
	}
	agentCtx := &agentcore.AgentContext{Messages: agentcore.MessageList{agentcore.UserMessage{RoleField: agentcore.RoleUser}}}

	kinds, _ := collectStream(t, agentLoop(context.Background(), agentCtx, cfg))
	if countKind(kinds, agentcore.EventTurnStart) != 2 {
		t.Fatalf("expected 2 turns, got %v", kinds)
	}
	found := false
	for _, m := range agentCtx.Messages {
		if um, ok := m.(agentcore.UserMessage); ok {
			if strings.Contains(agentcore.ContentToText(um.Content), "switch to table-driven tests") {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("steering queued during tool execution was not injected into context")
	}
	if q.Len() != 0 {
		t.Errorf("queue should be drained after run, len = %d", q.Len())
	}
}

func TestAgentLoopSteeringQueueToolFreeTurnViaFollowUp(t *testing.T) {
	q := NewSteeringQueue()
	// Enqueue steering during the first (tool-free) turn.
	q.Enqueue("also document edge cases")
	cfg := newRunCfg(scriptedStream([]agentcore.AssistantMessage{
		{RoleField: agentcore.RoleAssistant, StopReason: agentcore.StopReasonEndTurn, Content: agentcore.ContentList{agentcore.NewTextContent("first")}},
		{RoleField: agentcore.RoleAssistant, StopReason: agentcore.StopReasonEndTurn, Content: agentcore.ContentList{agentcore.NewTextContent("second")}},
	}))
	cfg.GetSteeringMessages = q.DrainMessages
	cfg.GetFollowUpMessages = func(ctx context.Context, _ *agentcore.AgentContext) []agentcore.AgentMessage {
		return q.DrainMessages(ctx)
	}
	agentCtx := &agentcore.AgentContext{Messages: agentcore.MessageList{agentcore.UserMessage{RoleField: agentcore.RoleUser}}}

	kinds, _ := collectStream(t, agentLoop(context.Background(), agentCtx, cfg))
	if countKind(kinds, agentcore.EventTurnStart) != 2 {
		t.Fatalf("steering queued on tool-free turn should trigger a follow-up turn, got %v", kinds)
	}
	found := false
	for _, m := range agentCtx.Messages {
		if um, ok := m.(agentcore.UserMessage); ok {
			if strings.Contains(agentcore.ContentToText(um.Content), "also document edge cases") {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("steering queued on tool-free turn was not injected via follow-up seam")
	}
}
