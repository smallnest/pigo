package tui

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/review"
)

func newPlanGoalTestModel(t *testing.T, prov provider.Provider, tools ...agentcore.AgentTool) (Model, *runSession) {
	t.Helper()
	t.Setenv("PIGO_HOME", t.TempDir())
	store := newTestStore(t)
	s, _, err := newRunSessionWithStore(store, Options{
		Model:        "pg-model",
		ProviderName: "pg-fake",
		Provider:     prov,
		Tools:        tools,
	})
	if err != nil {
		t.Fatalf("newRunSessionWithStore: %v", err)
	}
	s.trust.SetSessionTrust(s.cwd)
	m := NewModel(Options{Model: "pg-model", ProviderName: "pg-fake", Provider: prov, Tools: tools}).withSession(s, nil)
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 24})
	return m, s
}

func TestTUIPlanToggleShiftTabAndStatusBar(t *testing.T) {
	m, s := newPlanGoalTestModel(t, nil)

	// Shift+Tab toggles plan mode on.
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if !s.plan.Active() {
		t.Fatal("Shift+Tab should enable plan mode")
	}
	if got := m.statusBar.mode; got != "plan" {
		t.Errorf("statusBar.mode = %q, want plan", got)
	}

	// /plan status reports active plan mode.
	next, _ := m.runSlash("/plan status")
	m = next.(Model)
	if !hasSystemBlockContaining(m.transcript, "plan mode: on (read-only)") {
		t.Errorf("missing /plan status notice: %v", blockTexts(m.transcript))
	}

	// Bare /plan toggles off.
	next, _ = m.runSlash("/plan")
	m = next.(Model)
	if s.plan.Active() {
		t.Fatal("bare /plan should toggle plan mode off")
	}
	if got := m.statusBar.mode; got != "" {
		t.Errorf("statusBar.mode = %q, want empty", got)
	}

	// /plan on enables, /plan off exits.
	next, _ = m.runSlash("/plan on")
	m = next.(Model)
	if !s.plan.Active() {
		t.Fatal("/plan on should enable plan mode")
	}
	next, _ = m.runSlash("/plan off")
	m = next.(Model)
	if s.plan.Active() {
		t.Fatal("/plan off should exit plan mode")
	}
}

func TestTUIPlanProceedAndGoalHandoff(t *testing.T) {
	m, s := newPlanGoalTestModel(t, nil)
	var ranPrompt, ranGoal string
	m.startRunFn = func(prompt string) (chan tea.Msg, tea.Cmd) {
		ranPrompt = prompt
		return make(chan tea.Msg, 1), func() tea.Msg { return nil }
	}
	m.startGoalRunFn = func(prompt string) (chan tea.Msg, tea.Cmd) {
		ranGoal = prompt
		return make(chan tea.Msg, 1), func() tea.Msg { return nil }
	}

	// /plan <task> enters plan mode and starts a read-only planning turn.
	next, _ := m.runSlash("/plan split auth package")
	m = next.(Model)
	if !s.plan.Active() {
		t.Fatal("/plan <task> should activate plan mode")
	}
	if !strings.Contains(ranPrompt, "Plan the following task in read-only mode") || !strings.Contains(ranPrompt, "split auth package") {
		t.Errorf("unexpected /plan prompt:\n%s", ranPrompt)
	}
	// Simulate draft capture on turn end and completion.
	m = apply(t, m, turnEndMsg{msg: agentcore.AssistantMessage{
		RoleField:  agentcore.RoleAssistant,
		StopReason: agentcore.StopReasonEndTurn,
		Content:    agentcore.ContentList{agentcore.NewTextContent("## Plan\n1. Split auth")},
	}})
	m = apply(t, m, runEndMsg{})
	if !hasSystemBlockContaining(m.transcript, "/plan proceed") {
		t.Errorf("plan mode run end missing proceed hint: %v", blockTexts(m.transcript))
	}

	// /plan proceed exits plan mode and runs the proceed prompt.
	next, _ = m.runSlash("/plan proceed keep tests fast")
	m = next.(Model)
	if s.plan.Active() {
		t.Fatal("/plan proceed should exit plan mode")
	}
	if !strings.Contains(ranPrompt, "approved") || !strings.Contains(ranPrompt, "keep tests fast") {
		t.Errorf("unexpected proceed prompt:\n%s", ranPrompt)
	}
	m = apply(t, m, runEndMsg{})

	// /plan goal exits plan mode and starts autonomous goal mode.
	s.plan.Enter("ship auth")
	next, _ = m.runSlash("/plan goal --tokens 50k verify race")
	m = next.(Model)
	if s.plan.Active() {
		t.Fatal("/plan goal should exit plan mode")
	}
	if !m.goalRunning || m.statusBar.mode != "goal" {
		t.Fatalf("expected goalRunning=true mode=goal, got %v %q", m.goalRunning, m.statusBar.mode)
	}
	if s.goal.Snapshot().TokenBudget != 50000 {
		t.Errorf("token budget = %d, want 50000", s.goal.Snapshot().TokenBudget)
	}
	if !strings.Contains(ranGoal, "approved implementation plan") || !strings.Contains(ranGoal, "ship auth") || !strings.Contains(ranGoal, "verify race") {
		t.Errorf("unexpected /plan goal prompt:\n%s", ranGoal)
	}
}

func TestTUIPlanModeBuildConfigFiltersAndBlocks(t *testing.T) {
	readTool := &planTestTool{name: "read"}
	writeTool := &planTestTool{name: "write"}
	_, s := newPlanGoalTestModel(t, nil, readTool, writeTool)

	s.plan.Enter("audit only")
	cfg := s.buildConfig()
	if cfg.TransformTools == nil {
		t.Fatal("buildConfig should wire TransformTools in plan mode")
	}
	filtered := cfg.TransformTools(s.agentCtx.Tools)
	if len(filtered) != 1 || filtered[0].Name() != "read" {
		t.Fatalf("TransformTools kept %d tools, want only [read]", len(filtered))
	}
	if dec := cfg.Batch.ToolExecutorConfig.BeforeToolCall(context.Background(), agentcore.AgentToolCall{Name: "write"}); dec == nil || !dec.Block {
		t.Fatalf("BeforeToolCall should block write in plan mode, got %+v", dec)
	}
	if cfg.Reminders.Empty() {
		t.Fatal("plan mode should register PlanReminderProvider on cloned Reminders")
	}

	s.plan.Exit()
	after := s.buildConfig()
	if after.TransformTools != nil {
		t.Fatal("TransformTools should be nil after exiting plan mode")
	}
}

func TestTUIGoalControlsWhileRunningAndIdle(t *testing.T) {
	m, s := newPlanGoalTestModel(t, nil)
	interrupted := false
	m.interruptFn = func() { interrupted = true }
	m.startGoalRunFn = func(prompt string) (chan tea.Msg, tea.Cmd) {
		return make(chan tea.Msg, 1), func() tea.Msg { return nil }
	}

	next, _ := m.runSlash("/goal build feature")
	m = next.(Model)
	if !m.goalRunning || !m.running {
		t.Fatal("/goal <obj> should start running in goal mode")
	}

	// While running, "/" autocomplete includes both /steer and /goal.
	m = typeInto(t, m, "/").(Model)
	names := menuNames(m)
	if !containsAll(names, "/goal", "/steer") {
		t.Errorf("mid-goal slash candidates = %v, want /goal and /steer", names)
	}
	m.menu.close()
	m.input.Clear()

	// Bare /goal shows live status without interrupting.
	next, _ = m.runGoalCommand("/goal", true)
	m = next.(Model)
	if interrupted {
		t.Fatal("bare /goal while running must not interrupt")
	}
	if !hasSystemBlockContaining(m.transcript, "build feature") {
		t.Errorf("live /goal status missing objective: %v", blockTexts(m.transcript))
	}

	// /goal pause pauses and interrupts.
	next, _ = m.runGoalCommand("/goal pause", true)
	m = next.(Model)
	if !interrupted || s.goal.Snapshot().Status != agenttool.GoalPaused {
		t.Fatalf("pause expected interrupted=true status=paused, got %v %q", interrupted, s.goal.Snapshot().Status)
	}
	m = apply(t, m, runEndMsg{})
	if m.goalRunning || m.statusBar.mode != "" {
		t.Fatalf("after runEndMsg goalRunning=%v mode=%q, want false/empty", m.goalRunning, m.statusBar.mode)
	}

	// /goal resume restarts the paused goal.
	interrupted = false
	next, _ = m.runSlash("/goal resume")
	m = next.(Model)
	if !m.goalRunning || s.goal.Snapshot().Status != agenttool.GoalActive {
		t.Fatalf("resume expected goalRunning=true status=active, got %v %q", m.goalRunning, s.goal.Snapshot().Status)
	}

	// /goal cancel marks cancelled and interrupts.
	next, _ = m.runGoalCommand("/goal cancel", true)
	m = next.(Model)
	if !interrupted || s.goal.Snapshot().Status != agenttool.GoalCancelled {
		t.Fatalf("cancel expected interrupted=true status=cancelled, got %v %q", interrupted, s.goal.Snapshot().Status)
	}
	m = apply(t, m, runEndMsg{})
	if !hasSystemBlockContaining(m.transcript, "goal cancelled") {
		t.Errorf("missing goal cancelled banner: %v", blockTexts(m.transcript))
	}
}

type planTestTool struct{ name string }

func (pt *planTestTool) Name() string        { return pt.name }
func (pt *planTestTool) Description() string { return pt.name }
func (pt *planTestTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (pt *planTestTool) ExecutionMode() agentcore.ToolExecutionMode {
	return agentcore.ToolExecutionParallel
}
func (pt *planTestTool) Execute(ctx context.Context, callID string, args json.RawMessage, onUpdate agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
	return agentcore.AgentToolResult{Content: agentcore.ContentList{agentcore.NewTextContent("ok")}}, nil
}

type goalRecordingProvider struct {
	calls int
	reqs  []provider.CompletionRequest
}

func (p *goalRecordingProvider) Name() string { return "goal-fake" }
func (p *goalRecordingProvider) Models() []provider.Model {
	return []provider.Model{{Provider: "goal-fake", ID: "fake"}}
}
func (p *goalRecordingProvider) StreamCompletion(ctx context.Context, req provider.CompletionRequest) (*provider.AssistantMessageEventStream, error) {
	p.calls++
	p.reqs = append(p.reqs, req)
	var final agentcore.AssistantMessage
	if p.calls == 1 {
		final = agentcore.AssistantMessage{
			RoleField:  agentcore.RoleAssistant,
			StopReason: agentcore.StopReasonEndTurn,
			Content:    agentcore.ContentList{agentcore.NewTextContent("step 1 done")},
		}
	} else {
		final = agentcore.AssistantMessage{
			RoleField:  agentcore.RoleAssistant,
			StopReason: agentcore.StopReasonToolUse,
			Content: agentcore.ContentList{agentcore.NewToolCallContent(
				"g1", "goal_complete", json.RawMessage(`{"summary":"verified green"}`),
			)},
		}
	}
	s := provider.NewAssistantMessageEventStream(0)
	go func() {
		_ = s.Emit(ctx, provider.StreamDoneEvent{Message: final})
		s.Close()
	}()
	return s, nil
}

func TestRunSessionStartGoalRunEndToEnd(t *testing.T) {
	prov := &goalRecordingProvider{}
	_, s := newPlanGoalTestModel(t, prov, &planTestTool{name: "read"})
	s.goal.Start(goalIDForTest(), "ship verified change", 0)

	ch, _ := s.startGoalRun("Autonomous goal: ship verified change")
	timeout := time.After(5 * time.Second)
loop:
	for {
		select {
		case msg := <-ch:
			if _, ok := msg.(runEndMsg); ok {
				break loop
			}
		case <-timeout:
			t.Fatal("timed out waiting for goal runEndMsg")
		}
	}
	if prov.calls != 2 {
		t.Fatalf("provider calls = %d, want 2 (initial + continuation)", prov.calls)
	}
	hasComplete := false
	for _, tl := range prov.reqs[0].Context.Tools {
		if tl.Name() == "goal_complete" {
			hasComplete = true
		}
	}
	if !hasComplete {
		t.Fatal("goal_complete schema missing from first goal LLM request")
	}
	// Continuation prompt should contain Antigravity-style evidence audit wording.
	sawCont := false
	for _, m := range prov.reqs[1].Context.Messages {
		if um, ok := m.(agentcore.UserMessage); ok {
			if strings.Contains(agentcore.ContentToText(um.Content), "Goal continuation #1") {
				sawCont = true
			}
		}
	}
	if !sawCont {
		t.Fatal("second goal turn missing continuation audit reminder")
	}
	if snap := s.goal.Snapshot(); snap.Status != agenttool.GoalComplete || snap.Summary != "verified green" {
		t.Fatalf("unexpected final goal snapshot: %+v", snap)
	}
}

func goalIDForTest() string { return "goal-test-1" }

// Verify mid-goal /steer drains ahead of goal continuation.
func TestRunSessionStartGoalRunRespectsSteer(t *testing.T) {
	prov := &goalRecordingProvider{}
	_, s := newPlanGoalTestModel(t, prov, &planTestTool{name: "read"})
	s.goal.Start(goalIDForTest(), "ship verified change", 0)
	s.steer.Enqueue("prioritize error handling")

	ch, _ := s.startGoalRun("Autonomous goal: ship verified change")
	sawSteer := false
	timeout := time.After(5 * time.Second)
loop:
	for {
		select {
		case msg := <-ch:
			if _, ok := msg.(steerAppliedMsg); ok {
				sawSteer = true
			}
			if _, ok := msg.(runEndMsg); ok {
				break loop
			}
		case <-timeout:
			t.Fatal("timed out waiting for goal runEndMsg")
		}
	}
	if !sawSteer {
		t.Fatal("expected steerAppliedMsg during goal run")
	}
	found := false
	for _, m := range prov.reqs[1].Context.Messages {
		if um, ok := m.(agentcore.UserMessage); ok {
			if strings.Contains(agentcore.ContentToText(um.Content), "prioritize error handling") {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("queued steering guidance did not reach second turn of goal run")
	}
}

func TestTUIVerifyLast(t *testing.T) {
	m, s := newPlanGoalTestModel(t, nil)
	s.plan.Enter("read only")
	for _, tc := range []struct{ cmd, want string }{{"/verify --last", "No verification report"}, {"/verify --deep", "Read-only"}, {"/verify --deep --diff", "usage: /verify"}} {
		next, cmd := m.runSlash(tc.cmd)
		m = next.(Model)
		if !m.running || cmd == nil {
			t.Fatal("expected background verification")
		}
		for _, run := range cmd().(tea.BatchMsg) {
			if result, ok := run().(verifyDoneMsg); ok {
				m = apply(t, m, result)
				break
			}
		}
		if m.running || m.verifyCancel != nil || !hasSystemBlockContaining(m.transcript, tc.want) {
			t.Fatalf("%s: %v", tc.cmd, blockTexts(m.transcript))
		}
	}
	if len(s.agentCtx.Messages) != 0 {
		t.Fatal("verification entered model context")
	}
}

// The provider changes the fixture between BeginTask and a terminating
// goal_complete call. The third request must be a remediation, not a normal
// goal continuation, and must still use the original task baseline.
type repairProvider struct{ goalRecordingProvider }

func (p *repairProvider) StreamCompletion(ctx context.Context, req provider.CompletionRequest) (*provider.AssistantMessageEventStream, error) {
	value := "0"
	if p.calls == 2 {
		value = "2"
	}
	if err := os.WriteFile("value.go", []byte("package verify\nconst Value="+value+"\n"), 0644); err != nil {
		return nil, err
	}
	return p.goalRecordingProvider.StreamCompletion(ctx, req)
}
func TestGoalCompleteRunsDeliveryGate(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for name, src := range map[string]string{"go.mod": "module example.org/verify\n\ngo 1.24\n", "value.go": "package verify\nconst Value=1\n", "value_test.go": "package verify\nimport \"testing\"\nfunc TestValue(t *testing.T){if Value!=2{t.Fatal(Value)}}\n"} {
		if err := os.WriteFile(name, []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "-qm", "base"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	prov := &repairProvider{}
	_, s := newPlanGoalTestModel(t, prov, &agenttool.BashTool{Dir: dir})
	s.gate = review.NewDeliveryGate(review.GateConfig{Cwd: dir})
	s.goal.Start(goalIDForTest(), "fix TestValue", 0)
	ch, _ := s.startGoalRun("fix TestValue")
	timeout := time.After(60 * time.Second)
	for {
		select {
		case msg := <-ch:
			if end, ok := msg.(runEndMsg); ok {
				if end.err != nil || prov.calls != 3 || s.goal.Snapshot().Status != agenttool.GoalComplete {
					t.Fatalf("end=%v calls=%d goal=%+v", end.err, prov.calls, s.goal.Snapshot())
				}
				if outcome := s.gate.LastOutcome(); outcome == nil || !outcome.Passed || outcome.Retries != 1 {
					t.Fatalf("outcome=%+v", outcome)
				}
				return
			}
		case <-timeout:
			s.interrupt()
			t.Fatal("goal did not settle")
		}
	}
}

func TestTUIReviewCommands(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	m, s := newPlanGoalTestModel(t, nil, &agenttool.BashTool{})
	s.cwd = t.TempDir()
	s.trust.SetSessionTrust(s.cwd)
	s.plan.Enter("read only")
	for _, tc := range []struct{ cmd, want string }{{"/auto history", "0 project outcomes"}, {"/auto run 'fix price'", "Read-only"}, {"/behavior diff a b", "Read-only"}, {"/cause minimize", "Read-only"}, {"/bench --count 1", "Read-only"}} {
		next, cmd := m.runSlash(tc.cmd)
		m = next.(Model)
		if !m.running || cmd == nil {
			t.Fatalf("%s did not start", tc.cmd)
		}
		for _, run := range cmd().(tea.BatchMsg) {
			if result, ok := run().(verifyDoneMsg); ok {
				if !strings.Contains(string(result), tc.want) {
					t.Fatalf("%s: %s", tc.cmd, result)
				}
				m = apply(t, m, result)
				break
			}
		}
		if m.running || m.verifyCancel != nil || len(s.agentCtx.Messages) != 0 {
			t.Fatalf("%s did not finish locally", tc.cmd)
		}
	}
}

func TestTUINaturalReview(t *testing.T) {
	m, s := newPlanGoalTestModel(t, nil, &agenttool.BashTool{})
	m.input.SetValue("帮我查看上次验收报告")
	next, cmd := m.submit()
	m = next.(Model)
	if !m.running || cmd == nil {
		t.Fatal("local command not started")
	}
	for _, run := range cmd().(tea.BatchMsg) {
		if result, ok := run().(verifyDoneMsg); ok {
			m = apply(t, m, result)
			break
		}
	}
	if m.running || !hasSystemBlockContaining(m.transcript, "/verify --last") || len(s.agentCtx.Messages) != 0 {
		t.Fatal(blockTexts(m.transcript))
	}
}

func TestTUIReviewPromptsRespectPlanMode(t *testing.T) {
	for _, line := range []string{"把 base 到 fix 的改动精简成 small.patch，用 cases.json 验收", "回放最近 30 组历史改动", "从检查点 price 继续修复负数价格，文件是 price.go", "验收助手，把最近的 12 组历史改动再跑一遍"} {
		m, s := newPlanGoalTestModel(t, nil, &agenttool.BashTool{})
		m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
		m.input.SetValue(line)
		next, cmd := m.submit()
		m = next.(Model)
		if !m.running || cmd == nil {
			t.Fatal(line)
		}
		for _, run := range cmd().(tea.BatchMsg) {
			if result, ok := run().(verifyDoneMsg); ok {
				m = apply(t, m, result)
				break
			}
		}
		if m.running || len(s.agentCtx.Messages) != 0 || !(hasSystemBlockContaining(m.transcript, "Read-only plan mode") || hasSystemBlockContaining(m.transcript, "非只读会话")) {
			t.Fatal(line, blockTexts(m.transcript))
		}
	}
}
