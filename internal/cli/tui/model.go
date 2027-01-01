package tui

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/cli"
	"github.com/smallnest/pigo/internal/cli/goal"
	"github.com/smallnest/pigo/internal/cli/memstatus"
	"github.com/smallnest/pigo/internal/cli/shellexec"
	"github.com/smallnest/pigo/internal/cli/status"
	"github.com/smallnest/pigo/internal/cli/ui"
	"github.com/smallnest/pigo/internal/clipboard"
	"github.com/smallnest/pigo/internal/memory"
	"github.com/smallnest/pigo/internal/plugin"
	"github.com/smallnest/pigo/internal/programstatus"
	"github.com/smallnest/pigo/internal/runtime"
)

// Model is the root Bubble Tea model for the full-screen TUI. It composes a
// scrolling transcript (US-005) with the persistent status bar (#386) and a
// minimal input line, and owns the run lifecycle: on prompt submit it starts an
// agent run through the event bridge (bridge.go) and pumps the resulting tea.Msg
// stream into the transcript one message at a time. Downstream nodes grow the
// input into a full textarea (#390), render tool cards (#389), and wire the real
// session/run assembly (#392); the Init/Update/View contract and the alt-screen
// + quit-key handling stay stable.
type Model struct {
	opts  Options
	theme Theme
	// configPath is the user config.toml path used by /theme and /config to
	// persist choices. Captured at construction so tests can point it at a temp
	// file.
	configPath string
	// terminalDark records the terminal background reported by bubbletea, used
	// to resolve the "auto" theme.
	terminalDark bool
	// awaitingBackground is true while the "auto" theme has not yet heard back
	// from the terminal-background probe (OSC 11, requested in Init). Until it
	// resolves, the banner is pinned in the live region (see
	// transcript.bannerPinned) so a dark→light flip repaints it in place instead
	// of printing a second copy into scrollback.
	awaitingBackground bool
	// picker is the interactive /theme chooser modal.
	picker themePicker
	// ask is the modal a plugin tool opens through the host ui/ask request.
	ask askDialog
	// configPicker is the interactive /config boolean-settings modal.
	configPicker configPicker
	// swarmBoard is the interactive /swarm board modal.
	swarmBoard swarmBoard
	// btw is the bottom /btw overlay panel (isolated from the transcript and
	// dismissed only on Esc, matching Claude Code).
	btw    btwPanel
	btwSeq uint64
	// btwCopyFn overrides clipboard copy for /btw tests when non-nil.
	btwCopyFn func(string) tea.Cmd

	// width and height track the terminal size reported by tea.WindowSizeMsg.
	// They are zero until the first size message arrives; View degrades to a
	// minimal render in that window.
	width  int
	height int

	// transcript is the scrolling message log (user / assistant / system turns).
	transcript transcript

	// input is the multi-line prompt editor (#390). It wraps a bubbles textarea
	// so CJK / emoji are edited by rune (no dropped-byte bug), Enter submits and
	// Shift+Enter inserts a newline. It is blurred while a run is in flight.
	input input

	// history holds previously submitted inputs (prompts and slash commands, in
	// order), and histIdx is the browse cursor into it: len(history) means "not
	// browsing — on the live draft", any smaller index points at a recalled entry.
	// histDraft stashes the in-progress buffer when browsing begins so ↓ past the
	// newest entry restores it. ↑/↓ walk history when the caret is on the first /
	// last line of the composer, so multi-line editing is unaffected.
	history   []string
	histIdx   int
	histDraft string

	// running is true while an agent run is draining through runCh. Input submit
	// is gated on it so a new run cannot start mid-run.
	running bool
	// runCh is the bridge channel for the in-flight run, or nil when idle. Update
	// re-issues waitForEvent(runCh) after every bridged msg except runEndMsg.
	runCh chan tea.Msg
	// shellRunning is true while a "!cmd" shell escape is executing off the tea
	// goroutine. A second shell escape is refused while it runs so their outputs
	// do not interleave in the transcript.
	shellRunning bool

	// startRunFn launches an agent run for the submitted prompt, returning the
	// bridge channel and the first waitForEvent Cmd (see bridge.startRun). It is
	// bound to runSession.startRun by withSession (#392): the real binding
	// constructs an AgentContext + RunConfig from opts and the live session. It is
	// nil for a session-less model (the pure constructor / tests), in which case a
	// submit records the prompt but starts no run.
	startRunFn func(prompt string) (chan tea.Msg, tea.Cmd)
	// startGoalRunFn launches an autonomous /goal run bound to runSession.startGoalRun.
	startGoalRunFn func(prompt string) (chan tea.Msg, tea.Cmd)
	// goalRunning is true when the active run was started by /goal.
	goalRunning bool
	// startRecapFn launches an isolated background recap request. It is bound to
	// runSession.recapCmd by withSession; nil for a session-less model.
	startRecapFn func(turns int, auto bool, reqSeq int) tea.Cmd
	// startPredictFn launches an isolated next-prompt prediction request. It is
	// bound to runSession.predictPromptCmd by withSession; nil when session-less.
	startPredictFn func(seq int) tea.Cmd
	// prediction owns next-prompt prediction state (enabled flag, request
	// generation, and the currently prefilled prediction).
	prediction predictionState

	// recap owns the auto-recap timer/request generations and the monotonic
	// conversation revision that was last recapped.
	recap recapState

	// session is the assembled run/persistence state (store, header, growing
	// context, live config). It is nil for a session-less model; when set, the
	// model persists the conversation to ~/.pigo/sessions after each turn ends.
	session *runSession

	// interruptFn cancels the in-flight run (the first stage of the two-stage
	// interrupt, FR-14): pressing Esc / Ctrl+C while running signals the run to
	// stop rather than quitting the program. It is a seam wired alongside
	// startRunFn by session assembly (#392) — typically the run ctx's cancel
	// func. Until then it may be nil, in which case an interrupt while running is
	// a safe no-op (the pump keeps draining until it ends on its own).
	interruptFn func()
	// dreamCancel cancels an in-flight manual /dream subprocess.
	dreamCancel  context.CancelFunc
	verifyCancel context.CancelFunc
	// dreamMemoryRoot overrides dream root resolution in tests.
	dreamMemoryRoot string

	// quitting is set when a quit key (Ctrl+C / Ctrl+D) is seen, so View can be a
	// no-op on the final frame while the program tears down and restores the
	// terminal.
	quitting bool

	// statusBar renders the persistent bottom line (#386, US-003). It is fed the
	// terminal width, telemetry-derived context usage, and the async git probe
	// result; View renders it just above the input line.
	statusBar statusBar
	// statusLine optionally runs an external statusline command and its rendered
	// output replaces statusBar when configured.
	statusLine statusLineState

	// cwd is the launch directory, captured once at construction and reused for
	// the git probe and the status bar's path display.
	cwd string

	// slash is the shared slash-command registry (#383) the TUI consults exactly
	// as the REPL does: /model, /help, user templates, plugin commands and skills.
	// It is bound to live so a /model switch mutates the same config the run loop
	// reads. Built in NewModel (built-ins + disk templates) and rebuilt in
	// withSession against the session's live config.
	slash *runtime.SlashRegistry
	// live is the mutable run configuration the /model command switches. In a
	// session-bound model it is the SAME pointer the run loop reads (set by
	// withSession), so a switch takes effect on the next turn.
	live *cli.LiveConfig
	// menu is the autocomplete popup shown while a "/name" is being typed (#391).
	// It filters slash by the typed prefix; the model intercepts arrow/Tab/Enter
	// keys to drive it before delegating to the textarea.
	menu slashMenu

	// toolCards indexes the rich tool-call cards (#389, US-006) by tool-call id so
	// a toolEndMsg can locate the card started earlier and flip its state / attach
	// the parsed response. Each card is also appended to the transcript as an
	// ordered block (by pointer), so mutating one here re-renders it inline on the
	// next reflow.
	toolCards map[string]*toolCard
	// lastToolCard points at the most recently started card (used by tests to
	// observe card state transitions; Ctrl+O toggles the latest prompt's
	// collapsible blocks).
	lastToolCard *toolCard

	// pendingClearScreen requests a primary-screen clear before flushing the next
	// session's banner and history after /clear, /resume, or /branch.
	pendingClearScreen bool
	// pendingPrint buffers committed scrollback chunks until Bubble Tea has
	// flushed the erased live inline frame.
	pendingPrint []string
	// printDeferred is true while a flushScrollbackMsg timer is in flight.
	printDeferred bool
	// liveWasVisible tracks whether the previous inline frame rendered live
	// unflushed transcript content.
	liveWasVisible bool
	// lastFrameHeight records the previous inline frame row count so shrinking
	// transitions (slash menu close, multi-line submit, spinner stop) defer
	// tea.Println until Bubble Tea's flush ticker erases the taller frame.
	lastFrameHeight int

	// spinner is the animated "working" indicator (verb + elapsed/token/effort
	// stats) shown on the row above the input while a run is in flight.
	spinner spinner

	// subagents is the ordered set of live sub-agents dispatched by the `task`
	// tool (SPEC 4.4, US-006). A toolStartMsg with name=="task" adds a row (and
	// records its start time), subagentProgressMsg refreshes activity/tokens, and
	// the task's toolEndMsg removes it. View renders it as a multi-line panel just
	// above the spinner; it contributes zero rows when empty.
	subagents subagentPanel

	// pastes stores the full text of collapsed multi-line pastes, keyed by the id
	// shown in the "[Pasted text #N +M lines]" placeholder left in the composer.
	// submit expands the placeholders back to their content before sending, so a
	// large paste never floods the editor (mirroring Claude Code).
	pastes map[int]string
	// pasteSeq is the monotonic counter behind the paste placeholder ids. It keeps
	// climbing across submits so ids stay unique for the session.
	pasteSeq int

	// images maps the id shown in an "[Image #N]" placeholder to the temp PNG a
	// Ctrl+V / Cmd+V image paste was saved to. submit expands the placeholder to an
	// "@image:<path>" reference so BuildUserContent attaches the image as
	// multimodal content (mirroring Claude Code's image paste).
	images map[int]string
	// imageSeq is the monotonic counter behind the image placeholder ids.
	imageSeq int

	// statusEnabled gates OSC 7501 emission to a real terminal. When false,
	// status commands are omitted rather than expanded to a no-op batch.
	statusEnabled bool
	// runInterrupted records that the user interrupted the active run, so the
	// run-end report is idle rather than error/done.
	runInterrupted bool
	// runTurnError records a terminal provider error from TurnEndEvent, which
	// arrives separately from runEndMsg's result error.
	runTurnError string
	// runTools counts the tool calls started during the active run so the
	// run-end summary can report how much work happened (e.g. "3 tools").
	runTools int
}

// NewModel builds the root model from the assembled Options. It reads the
// current working directory (for the status bar's path display and git probe)
// and assembles the shared slash-command registry (#391), which reads the user
// prompt-template dirs (~/.pigo/{commands,prompts}) and the pre-loaded skills;
// missing dirs are not an error. The registry is bound here to a live config
// derived from Options; withSession rebinds it to the session's live config so a
// /model switch reaches the run loop.
func NewModel(opts Options) Model {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = ""
	}
	theme := ResolveTheme(opts.Theme, true)
	SetMarkdownDark(theme.Dark)
	live := &cli.LiveConfig{
		Model:         opts.Model,
		ProviderName:  opts.ProviderName,
		Provider:      opts.Provider,
		BaseURL:       opts.BaseURL,
		Protocol:      opts.Protocol,
		ThinkingLevel: opts.ThinkingLevel,
		ConfigPath:    defaultConfigPath(),
		ContextWindow: func() int {
			if opts.ContextWindow > 0 {
				return opts.ContextWindow
			}
			return cli.DefaultContextWindow
		}(),
		MaxOutputTokens: opts.MaxOutputTokens,
		ServiceTier:     opts.ServiceTier,
	}
	transcript := newTranscript(theme)
	transcript.showThinking = !opts.HideThinking
	transcript.showTools = !opts.HideToolCalls
	// The "auto" theme assumes a dark terminal until the OSC 11 reply lands, so
	// keep the banner in the live region until then: it can repaint in place,
	// whereas a banner already printed into scrollback cannot be erased.
	awaitingBackground := theme.Name == "auto"
	transcript.bannerPinned = awaitingBackground
	return Model{
		opts:               opts,
		theme:              theme,
		configPath:         defaultConfigPath(),
		terminalDark:       true,
		awaitingBackground: awaitingBackground,
		transcript:         transcript,
		input:              newInputWithTheme(theme),
		cwd:                cwd,
		statusBar:          newStatusBar(theme, opts, cwd),
		statusLine:         newStatusLineState(opts),
		toolCards:          make(map[string]*toolCard),
		slash:              newSlashRegistry(opts, live),
		live:               live,
		menu:               newSlashMenu(theme),
		spinner:            newSpinner(theme),
		pastes:             make(map[int]string),
		images:             make(map[int]string),
		statusEnabled:      programstatus.IsTerminal(os.Stdout),
		recap:              newRecapState(opts.AutoRecap, opts.AutoRecapIdle),
		prediction:         newPredictionState(opts.PredictPrompt),
	}
}

// withSession binds the assembled run session to the model: it wires the real
// run seam (startRunFn) and, for a resumed session, replays the prior history
// into the transcript so the user sees the conversation so far before entering
// interactive mode. Run calls it right after NewModel; the session-less
// constructor path (tests, pure construction) leaves startRunFn nil.
func (m Model) withSession(s *runSession, history []agentcore.Message) Model {
	m.session = s
	m.startRunFn = s.startRun
	m.startGoalRunFn = s.startGoalRun
	m.startRecapFn = s.recapCmd
	m.startPredictFn = s.predictPromptCmd
	m.interruptFn = s.interrupt
	// Rebind the registry to the session's own one (assembled against s.live, the
	// very config the run loop reads via buildConfig) so /model mutates the live
	// config, /trust reaches the session's trust manager (registered in
	// newRunSessionWithStore), and /status can list skill/plugin/user commands.
	m.live = s.live
	m.slash = s.slash
	m.statusLine.resetSessionMetrics(s.header.CreatedAt, history)
	m.transcript.addBanner(renderBanner(m.theme, m.opts, m.cwd))
	seedTranscript(&m.transcript, history)
	return m
}

// Init implements tea.Model. It kicks off the async git probe so the status bar
// can show the branch/dirty state as soon as it resolves; the alt-screen is
// requested declaratively via the AltScreen field on the View returned by View.
func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{fetchGitCmd(m.cwd), m.input.Focus(), func() tea.Msg {
		return tea.RequestBackgroundColor()
	}, m.statusCmd(programstatus.Root(programstatus.StateIdle, "Ready"))}
	if cmd := m.statusLineCmd(m.statusLine.seq); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if tick := m.statusLineTick(); tick != nil {
		cmds = append(cmds, tick)
	}
	if m.awaitingBackground {
		// Safety valve: terminals that never answer the OSC 11 probe must not
		// keep the banner pinned in the live region forever.
		cmds = append(cmds, tea.Tick(backgroundProbeTimeout, func(time.Time) tea.Msg {
			return backgroundProbeTimeoutMsg{}
		}))
	}
	if cmd := m.maybeStartBackgroundDreamCmd(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	return tea.Batch(cmds...)
}

// modalActive reports whether a full-screen interactive modal is currently open
// (those temporarily switch to AltScreen while inline mode is the default).
func (m Model) modalActive() bool {
	return m.picker.active || m.configPicker.active || m.swarmBoard.active || m.ask.active
}

func batchCmds(a, b tea.Cmd) tea.Cmd {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	default:
		return tea.Batch(a, b)
	}
}

const scrollbackDeferDelay = 35 * time.Millisecond

// backgroundProbeTimeout bounds how long the startup banner waits for the OSC 11
// reply before it is allowed into scrollback anyway. Terminals that never answer
// the probe (some tmux / CI setups) would otherwise keep the banner pinned in the
// live region forever.
const backgroundProbeTimeout = 500 * time.Millisecond

// backgroundProbeTimeoutMsg reports that the terminal-background probe went
// unanswered, so startup stops waiting for it.
type backgroundProbeTimeoutMsg struct{}

// releaseBanner ends the wait for the terminal background probe, unpinning the
// startup banner so the next Update flushes it into scrollback exactly once (in
// whichever palette is current). Safe to call after it already ran.
func (m *Model) releaseBanner() {
	m.awaitingBackground = false
	m.transcript.bannerPinned = false
}

func deferScrollbackCmd() tea.Cmd {
	return tea.Tick(scrollbackDeferDelay, func(time.Time) tea.Msg {
		return flushScrollbackMsg{}
	})
}

func splitScrollbackChunks(chunk string, maxLines int) []string {
	lines := strings.Split(chunk, "\n")
	if maxLines <= 0 || len(lines) <= maxLines {
		return []string{chunk}
	}
	var out []string
	for i := 0; i < len(lines); {
		end := i + maxLines
		if end > len(lines) {
			end = len(lines)
		}
		if len(lines)-end == 1 && lines[end] == "" && end-i > 1 {
			end--
		}
		part := strings.Join(lines[i:end], "\n")
		if part == "" {
			part = " "
		}
		out = append(out, part)
		i = end
	}
	return out
}

func (m Model) maxScrollbackChunkLines() int {
	if m.height <= 0 {
		return 0
	}
	frameH := strings.Count(m.renderContent(), "\n") + 1
	if m.lastFrameHeight > frameH {
		frameH = m.lastFrameHeight
	}
	avail := m.height - frameH - 1
	if avail < 1 {
		return 1
	}
	return avail
}

func (m *Model) flushScrollbackCmd() tea.Cmd {
	var seq []tea.Cmd
	if m.pendingClearScreen {
		m.pendingClearScreen = false
		seq = append(seq, func() tea.Msg { return tea.ClearScreen() })
	}
	if len(m.pendingPrint) > 0 {
		chunks := m.pendingPrint
		m.pendingPrint = nil
		maxLines := m.maxScrollbackChunkLines()
		for _, chunk := range chunks {
			for _, part := range splitScrollbackChunks(chunk, maxLines) {
				seq = append(seq, tea.Println(part))
			}
		}
	}
	switch len(seq) {
	case 0:
		return nil
	case 1:
		return seq[0]
	default:
		return tea.Sequence(seq...)
	}
}

// Update implements tea.Model. It delegates message handling to update and, in
// inline mode, buffers finalized transcript blocks and flushes them into native
// terminal scrollback via tea.Println after any prior live region or taller
// inline frame is erased.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	wasModal := m.modalActive()
	hadLive := m.liveWasVisible
	prevFrameH := m.lastFrameHeight
	_, isFlush := msg.(flushScrollbackMsg)
	next, cmd := m.update(msg)
	nm, ok := next.(Model)
	if !ok || nm.width <= 0 || nm.modalActive() {
		return next, cmd
	}
	if nm.quitting {
		if chunk := nm.transcript.drainCommitted(); chunk != "" {
			nm.pendingPrint = append(nm.pendingPrint, chunk)
		}
		if len(nm.pendingPrint) > 0 {
			return nm, tea.Sequence(nm.flushScrollbackCmd(), cmd)
		}
		return nm, cmd
	}
	if wasModal && (nm.transcript.hasCommitted() || len(nm.pendingPrint) > 0 || nm.pendingClearScreen) {
		nm.printDeferred = true
		nm.lastFrameHeight = 0
		return nm, batchCmds(cmd, deferScrollbackCmd())
	}
	if chunk := nm.transcript.drainCommitted(); chunk != "" {
		nm.pendingPrint = append(nm.pendingPrint, chunk)
	}
	// A live activity group taller than the inline frame is clipped at the top by
	// liveView, which would hide its summary line and all but the last few cards.
	// Print the group's finished prefix into scrollback instead so nothing is
	// hidden (an expanded group of many tool calls no longer collapses to a
	// handful of visible cards).
	if nm.transcript.hasUnflushedActivity() {
		if chunk := nm.transcript.spillLiveOverflow(nm.liveRowBudget()); chunk != "" {
			nm.pendingPrint = append(nm.pendingPrint, chunk)
		}
	}
	nm.liveWasVisible = nm.transcript.hasLiveContent()
	newFrameH := strings.Count(nm.renderContent(), "\n") + 1
	nm.lastFrameHeight = newFrameH
	if len(nm.pendingPrint) == 0 && !nm.pendingClearScreen {
		return nm, cmd
	}
	shrank := prevFrameH > 0 && newFrameH < prevFrameH
	if (hadLive || shrank) && !isFlush && !nm.printDeferred {
		nm.printDeferred = true
		return nm, batchCmds(cmd, deferScrollbackCmd())
	}
	if nm.printDeferred {
		return nm, cmd
	}
	return nm, batchCmds(nm.flushScrollbackCmd(), cmd)
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case flushScrollbackMsg:
		m.printDeferred = false
		return m, nil

	case gateNoticeMsg:
		m.transcript.addSystem(msg.text)
		m.relayout()
		return m, m.pumpNext()

	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.relayout()
		cmd := m.requestStatusLine()
		return m, cmd

	case statusLineTickMsg:
		if !m.statusLine.enabled() {
			return m, nil
		}
		cmd := m.requestStatusLine()
		return m, tea.Batch(cmd, m.statusLineTick())

	case swarmBoardTickMsg:
		if !m.swarmBoard.active || msg.seq != m.swarmBoard.seq {
			return m, nil
		}
		m.swarmBoard.refresh()
		return m, m.tickSwarmBoard(msg.seq)

	case swarmBoardKillDoneMsg:
		if msg.err != nil {
			m.swarmBoard.notice = "kill failed: " + msg.err.Error()
		} else if msg.notice != "" {
			m.swarmBoard.notice = msg.notice
		}
		m.swarmBoard.refresh()
		return m, nil

	case statusLineMsg:
		if msg.seq != m.statusLine.seq {
			return m, nil
		}
		if msg.err == nil && len(msg.lines) > 0 {
			m.statusLine.lines = msg.lines
			m.statusLine.hasText = true
			m.relayout()
		}
		return m, nil

	case gitInfoMsg:
		m.statusBar.SetGit(msg)
		return m, nil

	case tea.BackgroundColorMsg:
		// Record the terminal background for the "auto" theme, then keep the
		// Markdown palette aligned with the active theme. The reply is consumed by
		// bubbletea, avoiding glamour's own OSC query leak.
		m.terminalDark = msg.IsDark()
		if m.theme.Name == "auto" {
			m.applyTheme(ResolveTheme("auto", m.terminalDark))
			// The probe has answered, so release the banner pin: the banner was
			// held in the live region precisely so this flip repaints it in place
			// instead of printing a second copy into scrollback (an inline-mode
			// ClearScreen only clears the live frame, never scrollback).
			m.releaseBanner()
			return m, nil
		}
		SetMarkdownDark(m.theme.Dark)
		m.transcript.reflow()
		return m, nil

	case backgroundProbeTimeoutMsg:
		m.releaseBanner()
		return m, nil

	case recapTimerMsg:
		return m.handleRecapTimer(msg)

	case recapDoneMsg:
		return m.handleRecapDone(msg)

	case predictionDoneMsg:
		return m.handlePredictionDone(msg)

	case pluginAskMsg:
		if m.ask.active {
			// One dialog at a time: a concurrent request (a parallel tool or a
			// background agent) is cancelled instead of silently replacing the
			// open question and stranding its waiter.
			select {
			case msg.reply <- plugin.AskResponse{Cancelled: true}:
			default:
			}
			return m, m.pumpNext()
		}
		m.ask.open(msg.req, msg.reply)
		m.relayout()
		return m, m.pumpNext()

	case btwDoneMsg:
		if m.session != nil && msg.side != nil {
			m.session.lastBtw = msg.side
			m.session.lastBtwBase = msg.base
		}
		m.btw.applyDone(msg)
		m.relayout()
		return m, nil

	case tea.PasteMsg:
		if m.ask.active {
			m.ask.text = append(m.ask.text, []rune(msg.Content)...)
			return m, nil
		}
		if m.swarmBoard.active {
			m.swarmBoard.pasteText(msg.Content)
			return m, nil
		}
		// Bracketed paste (e.g. Cmd+V / right-click paste): the terminal delivers
		// the whole clipboard payload as one message. A multi-line paste is
		// collapsed to a compact placeholder (expanded at submit); a single-line
		// paste is inserted verbatim. See handlePaste.
		return m.handlePaste(msg.Content)

	case tea.ClipboardMsg:
		if m.ask.active {
			m.ask.text = append(m.ask.text, []rune(msg.Content)...)
			return m, nil
		}
		if m.swarmBoard.active {
			m.swarmBoard.pasteText(msg.Content)
			return m, nil
		}
		// OSC52 clipboard read reply (from tea.ReadClipboard on Ctrl+V / Cmd+V).
		// Route through the same collapse-or-insert path as bracketed paste.
		return m.handlePaste(msg.Content)

	case clipboardImageMsg:
		if m.ask.active {
			return m, nil
		}
		// Reply to a Ctrl+V / Cmd+V image-read attempt. With an image, drop an
		// "[Image #N]" placeholder (expanded to an @image reference at submit); with
		// none, fall back to a normal OSC52 text read so plain-text paste still works.
		if msg.ok {
			return m.handleImagePaste(msg.path)
		}
		return m, tea.ReadClipboard

	case tea.KeyPressMsg:
		return m.handleKey(msg)

	case spinnerTickMsg:
		// Advance the working animation and schedule the next frame, but only while
		// a run is in flight; once idle the tick is not re-issued so the spinner
		// stops without a lingering goroutine.
		if !m.running {
			return m, nil
		}
		m.spinner.advance()
		return m, m.tickSpinner()

	case textDeltaMsg:
		m.spinner.addTokens(msg.delta)
		m.transcript.appendDelta(msg.delta)
		m.remoteEcho(msg.delta)
		return m, m.pumpNext()

	case turnStartMsg:
		m.statusLine.turnStarted = time.Now()
		m.transcript.startActivity()
		return m, m.pumpNext()

	case statusSequenceMsg:
		if !m.statusEnabled || msg.sequence == "" {
			return m, m.pumpNext()
		}
		return m, tea.Batch(m.pumpNext(), tea.Raw(msg.sequence))

	case turnEndMsg:
		if !m.statusLine.turnStarted.IsZero() {
			d := time.Since(m.statusLine.turnStarted)
			m.statusLine.apiDuration += d
			m.statusLine.lastResponse = d
			m.statusLine.turnStarted = time.Time{}
		}
		m.transcript.finalizeActivity(msg.thoughtDuration, thinkingFromContent(msg.msg.Content))
		m.transcript.finalizeTurn(msg.msg)
		// Surface a failed or empty turn so a provider/API error is never silent.
		// The loop delivers request failures (e.g. a 4xx from the endpoint) as a
		// terminal assistant message with stopReason error/aborted via TurnEndEvent
		// — not as the run's result error (runEndMsg.err) — so without this check
		// the TUI would finalize an empty turn and return to the prompt with no
		// output at all. Mirrors the headless driver and the line-based REPL.
		switch msg.msg.StopReason {
		case agentcore.StopReasonError:
			reason := strings.TrimSpace(msg.msg.ErrorMessage)
			if reason == "" {
				reason = "the provider returned an error with no message"
			}
			m.runTurnError = reason
			m.transcript.addSystem("error: " + reason)
		case agentcore.StopReasonAborted:
			if !m.runInterrupted {
				m.runTurnError = "aborted"
			}
			m.transcript.addSystem("error: aborted")
		default:
			if m.session != nil && m.session.plan != nil && m.session.plan.Active() {
				if text := strings.TrimSpace(agentcore.ContentToText(msg.msg.Content)); text != "" {
					m.session.plan.RecordPlan(text)
				}
			}
			// A turn that ends cleanly (end_turn) but produced no text, no thinking,
			// and no tool calls means the endpoint accepted the request but sent back
			// nothing usable (e.g. a 200 whose body was not in the wire format this
			// protocol expects). Note it instead of showing nothing.
			if len(msg.msg.Content) == 0 && len(msg.results) == 0 {
				m.transcript.addSystem("note: empty response from the model (no content). " +
					"Check that --model, --base-url and --protocol match the same provider.")
			}
		}
		return m, m.pumpNext()

	case toolStartMsg:
		// Create a rich tool-call card, index it by id for the later end event, and
		// append it as an ordered transcript block so it renders inline (#389).
		if m.running {
			m.runTools++
		}
		card := &toolCard{
			id: msg.id, name: msg.name, input: msg.input, state: cardRunning,
			batch: msg.batchID, batchSize: msg.batchSize, index: msg.index,
		}
		m.toolCards[msg.id] = card
		m.lastToolCard = card
		m.transcript.addToolCard(card)
		m.remoteEcho("\n· " + msg.name + "\n")
		// A `task` tool call dispatches a sub-agent: open a status-panel row keyed by
		// the tool-call id (matching the later progress/end events) and record its
		// start so elapsed can be shown live (SPEC 4.4).
		if msg.name == "task" {
			m.subagents.add(msg.id, taskDescription(msg.input), time.Now())
			m.relayout() // the new panel row shrinks the transcript to fit
		}
		return m, tea.Batch(m.pumpNext(), m.workingStatus("Running "+msg.name))

	case toolUpdateMsg:
		// A `task` sub-agent forwards its text as incremental tool-update deltas;
		// accumulate them onto the matching panel row so the expanded view can show
		// the running output. appendOutput is a no-op for non-task ids (nothing to
		// attach to), so ordinary tool updates are unaffected. Relayout only when the
		// delta lands on the currently expanded row, whose growing output changes the
		// panel height; other rows' output is buffered without touching the layout.
		m.subagents.appendOutput(msg.id, msg.partial)
		if m.subagents.expandedID() == msg.id {
			m.relayout()
		}
		return m, m.pumpNext()

	case subagentProgressMsg:
		// A running sub-agent or swarm worker reported structured progress. Done
		// retires an individual worker row (used when one swarm call spawns multiple
		// workers with distinct progress IDs).
		if msg.done {
			m.subagents.remove(msg.id)
			m.relayout()
			return m, m.pumpNext()
		}
		m.subagents.updateWithModel(msg.id, msg.desc, msg.model, msg.activity, msg.tokens, time.Now())
		m.relayout() // a first-seen id adds a row; keep the transcript sized to it
		return m, m.pumpNext()

	case toolEndMsg:
		// Flip the card's state and attach the parsed response tree. The card is
		// held by pointer in the transcript, so a reflow re-renders it in place.
		if card, ok := m.toolCards[msg.id]; ok {
			if msg.ok {
				card.state = cardSuccess
			} else {
				card.state = cardWarn
			}
			// A tool that reported a diff (edit) gets a colored Diff section; the
			// diff is also embedded in the result text, so strip it there to keep
			// the card from showing the change twice (#560).
			result := msg.result
			if diff, ok := ui.DiffFromDetails(msg.details); ok {
				card.diff = diff
				result = stripDiffTail(result)
				added, removed := countDiffLines(diff)
				m.statusLine.linesAdded += added
				m.statusLine.linesRemoved += removed
			}
			card.response = parseToolResultFor(card.name, result)
			m.transcript.reflow()
		}
		// Retire the sub-agent's status-panel row (and any child swarm worker rows
		// keyed as "<id>:<worker>"), reclaiming reserved height.
		removedSub := false
		if _, wasSub := m.subagents.byID[msg.id]; wasSub {
			m.subagents.remove(msg.id)
			removedSub = true
		}
		if m.subagents.removePrefix(msg.id + ":") {
			removedSub = true
		}
		if removedSub {
			m.relayout()
		}
		return m, m.pumpNext()

	case telemetryMsg:
		// Feed the status bar's context-usage readout, and retain the event on the
		// session's telemetry holder so /status can render the cumulative + last-run
		// telemetry report (US-002, #292). Then keep the pump running.
		m.statusBar.SetTelemetry(telemetryEventView{
			util:             msg.ev.ContextUtilization,
			window:           msg.ev.ContextWindow,
			tokens:           msg.ev.ContextTokens,
			inputTokens:      msg.ev.InputTokens,
			cacheReadTokens:  msg.ev.CacheReadTokens,
			cacheWriteTokens: msg.ev.CacheWriteTokens,
		})
		if m.session != nil && m.session.telemetry != nil {
			m.session.telemetry.Fold(msg.ev)
		}
		lineCmd := m.requestStatusLine()
		return m, tea.Batch(m.pumpNext(), lineCmd)

	case compactionStartMsg:
		m.spinner.pin("Compacting conversation")
		return m, tea.Batch(m.pumpNext(), m.workingStatus("Compacting conversation"))

	case compactionMsg:
		m.spinner.unpin()
		if m.session != nil {
			m.session.compacted = true
		}
		m.transcript.addSystem("(context compacted)")
		return m, tea.Batch(m.pumpNext(), m.workingStatus("Thinking"))

	case steerAppliedMsg:
		if m.session != nil && m.session.steer != nil {
			m.spinner.setSteers(m.session.steer.Len())
		} else {
			m.spinner.setSteers(0)
		}
		if msg.count > 1 {
			m.transcript.addSystem(fmt.Sprintf("(applied %d steering instructions)", msg.count))
		} else {
			m.transcript.addSystem("(steering guidance applied)")
		}
		m.relayout()
		return m, m.pumpNext()

	case dreamDoneMsg:
		return m.handleDreamDone(msg)

	case compactDoneMsg:
		// A manual /compact finished: clear the pinned "Compacting conversation…"
		// spinner (no run is pumping, so stop it and drop out of the running
		// state) and report the outcome. compact() already applied the compacted
		// messages and set session.compacted on success.
		m.spinner.unpin()
		m.spinner.stop()
		m.spinner.setSteers(0)
		if m.session != nil && m.session.steer != nil {
			m.session.steer.Clear()
		}
		m.running = false
		var status, autoRecap tea.Cmd
		if msg.err != nil {
			m.transcript.addSystem("compaction failed: " + msg.err.Error() + " (context left unchanged)")
			status = m.statusCmd(programstatus.Root(programstatus.StateError, msg.err.Error()))
		} else {
			m.recap.conversationRev++
			m.transcript.addSystem(msg.summary)
			status = m.statusCmd(programstatus.Root(programstatus.StateDone, "Conversation compacted"))
			autoRecap = m.scheduleAutoRecap()
		}
		m.relayout()
		return m, tea.Batch(status, autoRecap)

	case rebuildDoneMsg:
		// A manual /rebuild finished: clear the pinned "Preparing conversation
		// context…" spinner (no run is pumping, so stop it and drop out of the
		// running state) and report the outcome. rebuild() already applied the
		// rebuilt messages and set session.compacted on success.
		m.spinner.unpin()
		m.spinner.stop()
		m.spinner.setSteers(0)
		if m.session != nil && m.session.steer != nil {
			m.session.steer.Clear()
		}
		m.running = false
		var status, autoRecap tea.Cmd
		if msg.err != nil {
			m.transcript.addSystem("rebuild failed: " + msg.err.Error() + " (context left unchanged)")
			status = m.statusCmd(programstatus.Root(programstatus.StateError, msg.err.Error()))
		} else {
			m.recap.conversationRev++
			m.transcript.addSystem(msg.summary)
			status = m.statusCmd(programstatus.Root(programstatus.StateDone, "Context rebuilt"))
			autoRecap = m.scheduleAutoRecap()
		}
		m.relayout()
		return m, tea.Batch(status, autoRecap)

	case verifyDoneMsg:
		if m.verifyCancel != nil {
			m.verifyCancel()
			m.verifyCancel = nil
		}
		m.running = false
		m.spinner.unpin()
		m.spinner.stop()
		m.transcript.addSystem(string(msg))
		m.relayout()
		return m, tea.Batch(m.input.Focus(), m.statusCmd(programstatus.Root(programstatus.StateIdle, "Verification finished")))
	case shellEscapeMsg:
		// A "!cmd" shell escape finished. Render its output as a system block and
		// surface a non-zero exit or a launch failure; no run was started, so the
		// transcript is the only place the result lands.
		m.shellRunning = false
		if out := strings.TrimRight(msg.output, "\n"); out != "" {
			m.transcript.addSystem(out)
		} else if msg.err == nil && msg.exit == 0 {
			m.transcript.addSystem("(no output)")
		}
		if msg.err != nil {
			m.transcript.addSystem("error: " + msg.err.Error())
		} else if msg.exit != 0 {
			m.transcript.addSystem(fmt.Sprintf("(exit %d)", msg.exit))
		}
		m.relayout()
		return m, m.input.Focus()

	case runEndMsg:
		m.running = false
		m.runCh = nil
		if m.ask.active {
			m.ask.finish(plugin.AskResponse{Cancelled: true})
		}
		if m.session != nil && m.session.plugins != nil {
			m.session.plugins.SetAsker(nil)
		}
		m.transcript.closeActivity()
		if m.session != nil && m.session.steer != nil {
			if dropped := m.session.steer.Clear(); dropped > 0 {
				m.transcript.addSystem(fmt.Sprintf("(cleared %d unapplied steering instruction(s))", dropped))
			}
		}
		m.spinner.setSteers(0)
		runElapsed := time.Since(m.spinner.start)
		wasRunning := m.spinner.running && !m.spinner.start.IsZero()
		m.spinner.stop()
		// The run is over: any still-open sub-agent rows are stale (their tasks ended
		// with the run), so clear the panel to reclaim its height.
		m.subagents = subagentPanel{}
		m.relayout()
		if msg.err != nil {
			m.transcript.addSystem("Run ended: " + msg.err.Error())
		}
		// Persist the turn's new messages as a branch so the conversation survives
		// exit and can be resumed (FR-16). This is race-free: the pump goroutine
		// owns agentCtx.Messages during the run and only sends runEndMsg after
		// DrainStream returns (loop done), so no goroutine is still writing the
		// context when persist reads it here on the tea goroutine. A save failure
		// is surfaced but non-fatal.
		if m.session != nil {
			if err := m.session.persist(); err != nil {
				m.transcript.addSystem("Session save failed: " + err.Error())
			}
			m.session.syncIdleMessages()
		}
		succeeded := msg.err == nil && !m.runInterrupted && m.runTurnError == ""
		if succeeded && wasRunning {
			summary := "Finished in " + formatElapsed(runElapsed)
			if m.transcript.showTools && m.runTools > 0 {
				summary += fmt.Sprintf(" · %d tool", m.runTools)
				if m.runTools != 1 {
					summary += "s"
				}
			}
			summary += " · done " + time.Now().Format("3:04 PM")
			m.transcript.addSystem(summary)
		}
		if m.session != nil && m.session.gate != nil && !m.runInterrupted && (m.session.plan == nil || !m.session.plan.Active()) {
			if gateSummary := m.session.gate.LastSummary(); gateSummary != "" {
				m.transcript.addSystem(gateSummary)
			}
		}
		if m.goalRunning {
			m.goalRunning = false
			if m.session != nil && m.session.goal != nil {
				if m.runInterrupted && m.session.goal.Snapshot().Status == agenttool.GoalActive {
					m.session.goal.SetStatus(agenttool.GoalPaused)
				}
				if out := goal.FormatOutcome(m.session.goal.Snapshot()); out != "" {
					m.transcript.addSystem(out)
				}
			}
		} else if succeeded && m.session != nil && m.session.plan != nil && m.session.plan.Active() {
			m.transcript.addSystem("Plan mode (read-only) — review/refine, /plan proceed to execute, /plan goal for autonomous execution, or /plan off to exit")
		}
		m.statusBar.SetMode(m.activeMode())
		m.runTools = 0
		rep := m.runEndReport(msg.err)
		m.runInterrupted = false
		m.runTurnError = ""
		// The editor was blurred at submit; re-enable it so the next prompt can be
		// typed (unless the /btw overlay is open, in which case Esc refocuses it),
		// and re-probe git since a run may have changed the working tree.
		var focus tea.Cmd
		if !m.btw.active {
			focus = m.input.Focus()
		}
		var autoRecap, predictionCmd tea.Cmd
		if succeeded {
			m.recap.conversationRev++
			autoRecap = m.scheduleAutoRecap()
			predictionCmd = m.schedulePromptPrediction()
		}
		lineCmd := m.requestStatusLine()
		return m, tea.Batch(focus, fetchGitCmd(m.cwd), m.statusCmd(rep), autoRecap, lineCmd, predictionCmd)

	case remoteInputMsg:
		// A prompt arrived from the paired browser (remote-control). Always re-issue
		// the listener so successive remote prompts keep arriving. While a run is in
		// flight, /steer enqueues guidance without clearing the local composer draft;
		// any other prompt is refused with a note (mirroring the local gate).
		text := strings.TrimSpace(msg.text)
		if text == "" {
			return m, m.waitRemoteInput()
		}
		if m.running {
			if text == "/steer" || strings.HasPrefix(text, "/steer ") {
				next, cmd := m.runSteerCommand(text, false)
				return next, tea.Batch(cmd, m.waitRemoteInput())
			}
			m.transcript.addSystem("(remote input ignored: a run is in progress)")
			m.relayout()
			return m, m.waitRemoteInput()
		}
		var cmd tea.Cmd
		var next tea.Model = m
		if strings.HasPrefix(text, "!") {
			next, cmd = m.runShellEscape(text)
		} else if strings.HasPrefix(text, "/") || cli.ReviewCommand(text) != "" {
			next, cmd = m.runSlash(text)
		} else {
			m.transcript.addUser(text)
			m.remoteEcho("\n> " + text + "\n")
			m.relayout()
			next, cmd = m.startPrompt(text)
		}
		m = next.(Model)
		return m, tea.Batch(cmd, m.waitRemoteInput())
	}
	return m, nil
}

// handleKey processes a key press. It resolves the keys the shell owns —
// two-stage interrupt/quit, prompt submit, transcript scrolling — and delegates
// everything else (character entry, in-buffer cursor movement, Shift+Enter
// newline) to the input editor while idle. Keys are matched via KeyPressMsg
// .String() so the mapping is terminal-independent.
func (m Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.ask.active {
		return m.handleAskKey(msg)
	}
	if m.picker.active {
		return m.handleThemePickerKey(msg)
	}
	if m.configPicker.active {
		return m.handleConfigPickerKey(msg)
	}
	if m.swarmBoard.active {
		return m.handleSwarmBoardKey(msg)
	}
	if m.btw.active {
		return m.handleBtwPanelKey(msg)
	}
	if !m.running {
		m.invalidatePrediction()
	}
	// With the autocomplete popup open, arrow / Tab / Esc / Enter keys drive the
	// menu instead of the transcript or textarea (FR-15). While running, the menu
	// is filtered to /steer so guidance can be completed mid-run. Esc closes the
	// menu without interrupting the run; a second Esc interrupts as usual.
	if m.menu.active {
		switch msg.String() {
		case "up":
			m.menu.moveUp()
			return m, nil
		case "down":
			m.menu.moveDown()
			return m, nil
		case "tab":
			m = m.completeSlash()
			m.relayout()
			return m, nil
		case "esc":
			m.menu.close()
			m.relayout()
			return m, nil
		case "enter":
			return m.submitSlashSelected()
		}
	}

	// While a sub-agent run is streaming, the composer is disabled (no typing until
	// the run ends), so ↑/↓ drive a selection cursor over the live sub-agent status
	// rows and Enter expands the selected row to show its accumulated output inline.
	// Esc is the one-key escape back to the composer: with a row selected it drops
	// the selection AND re-focuses the input box in a single press, so arrowing into
	// the panel is never a trap. With no selection Esc falls through to its
	// two-stage interrupt role below. The Value()=="" guard is a safety net for the
	// rare case where text reached the buffer (e.g. a paste): then arrows edit the
	// buffer rather than the panel.
	if m.running && m.subagents.active() > 0 && m.input.Value() == "" {
		switch msg.String() {
		case "up":
			m.subagents.selectUp()
			m.relayout()
			return m, nil
		case "down":
			m.subagents.selectDown()
			m.relayout()
			return m, nil
		case "enter":
			m.subagents.toggleExpand()
			m.relayout()
			return m, nil
		case "esc":
			if m.subagents.hasSelection() {
				m.subagents.clearSelection()
				focus := m.input.Focus()
				m.relayout()
				return m, focus
			}
		}
	}

	switch msg.String() {
	case "ctrl+c":
		return m.interruptOrQuit()
	case "super+c":
		// Cmd+C on macOS copies the composer buffer when non-empty; terminal text
		// selection is handled natively in inline mode.
		if v := m.input.Value(); v != "" {
			return m, tea.SetClipboard(v)
		}
		return m, nil
	case "esc":
		return m.interruptOrQuit()
	case "ctrl+o":
		// Expand or collapse the current prompt's tool-card output and
		// thoughts; activity groups stay expanded and earlier prompts stay as
		// they are.
		if m.transcript.toggleCollapsibles() {
			m.relayout()
			// Any content already in scrollback is stale now (cards changed their
			// expanded state), including a live group's spilled prefix, so wipe the
			// screen and replay the whole transcript from the top.
			if m.transcript.hasPrinted() {
				m.pendingClearScreen = true
				m.transcript.resetFlush()
				m.pendingPrint = nil
				m.printDeferred = false
			}
		}
		return m, nil
	case "ctrl+d":
		// Ctrl+D quits only when idle; mid-run it is ignored so a run is never
		// dropped by a stray EOF key.
		if !m.running {
			m.shutdownRemote()
			m.quitting = true
			return m, tea.Quit
		}
		return m, nil
	case "enter":
		// Enter submits the composed buffer (FR-13). While running, only /steer
		// is accepted so guidance can be queued without interrupting the run.
		if !m.running {
			return m.submit()
		}
		return m.submitWhileRunning()
	case "pgup", "pgdown":
		// In inline mode, scrolling through history is handled natively by the
		// terminal emulator's scrollback buffer.
		return m, nil
	case "ctrl+v":
		// Explicit paste key: first try to pull an image off the clipboard (Claude
		// Code-style image paste); the reply arrives as clipboardImageMsg and, when
		// no image is present, falls back to an OSC52 text read (tea.ClipboardMsg).
		// This is intercepted before textarea so its own Ctrl+V binding — which reads
		// via an external process and returns an unexported message the model can't
		// route — is bypassed. The common Cmd+V path does not reach here; it arrives
		// as a bracketed tea.PasteMsg handled in Update.
		return m, readClipboardImage
	case "super+v":
		// Cmd+V on macOS is the platform-standard paste. Most terminals turn it
		// into a bracketed paste (tea.PasteMsg, handled in Update); this branch
		// covers terminals that instead forward the Super modifier as a key. Try an
		// image read first, falling back to an OSC52 text read when none is present.
		return m, readClipboardImage
	case "ctrl+y":
		// Copy: the editor has no text selection, so this copies the whole buffer
		// to the system clipboard over OSC52. A no-op on an empty buffer.
		if v := m.input.Value(); v != "" {
			return m, tea.SetClipboard(v)
		}
		return m, nil
	case "shift+tab":
		if !m.running {
			return m.togglePlanMode()
		}
		return m, nil
	}

	// Everything else is editing input. The composer stays active while a run
	// streams so users can draft or type /steer guidance mid-run. textarea
	// handles CJK / emoji by rune and Shift+Enter as a newline. After the buffer
	// changes, refresh the autocomplete popup (filtered to /steer while running).
	// ↑/↓ walk the submitted-prompt history when the caret is at the top / bottom
	// edge of the composer; otherwise they move the caret within a multi-line
	// draft (handled by the textarea below).
	switch msg.String() {
	case "up":
		return m.historyPrev(msg)
	case "down":
		return m.historyNext(msg)
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.refreshSlashMenu()
	m.relayout()
	return m, cmd
}

// submit starts a run for the current buffer: it appends the user block, clears
// and blurs the editor, flips to running, and — when a run starter is wired —
// returns the first pump Cmd. With no starter (pre-#392) it records the prompt
// and a system note without launching anything, and leaves the editor ready for
// the next line.
func (m Model) submit() (tea.Model, tea.Cmd) {
	raw := strings.TrimSpace(m.input.Value())
	prompt := strings.TrimSpace(m.expandImages(m.expandPastes(m.input.Value())))
	if prompt == "" {
		return m, nil
	}
	// A shell escape runs on its own; refuse a new submit until it finishes so a
	// run and a shell command never write over each other in the transcript.
	if m.shellRunning {
		m.menu.close()
		m.transcript.addSystem("a shell command is already running")
		m.relayout()
		return m, nil
	}
	// Record the input (as typed) into the browse history, then exit browse mode.
	m.recordHistory(raw)
	// The placeholders have been expanded into the prompt, so the stored paste
	// bodies and image paths are consumed; drop them (the id counters keep climbing).
	m.pastes = make(map[int]string)
	m.images = make(map[int]string)
	// A "/name ..." line is a slash-command invocation, not a prompt: resolve it
	// against the shared registry (same as the REPL) rather than sending it to the
	// agent verbatim.
	if strings.HasPrefix(prompt, "/") || cli.ReviewCommand(prompt) != "" {
		return m.runSlash(prompt)
	}
	// A "!cmd" line is a shell escape (mirroring Claude Code / Codex): run it
	// locally with no LLM round-trip instead of sending it to the agent.
	if strings.HasPrefix(prompt, "!") {
		return m.runShellEscape(prompt)
	}
	m.transcript.addUser(prompt)
	m.remoteEcho("\n> " + prompt + "\n")
	m.input.Clear()
	m.menu.close()
	m.relayout()
	return m.startPrompt(prompt)
}

// runShellEscape executes a "!cmd" shell escape (mirroring Claude Code / Codex):
// the leading "!" is stripped and the remainder runs directly in the user's
// shell in the session working directory, with no LLM round-trip. The command's
// combined output is appended to the transcript when it finishes and never
// enters the conversation model or the persisted session. It is refused while
// another shell escape is already running so their outputs do not interleave.
func (m Model) runShellEscape(line string) (tea.Model, tea.Cmd) {
	command := strings.TrimSpace(strings.TrimPrefix(line, "!"))
	m.input.Clear()
	m.menu.close()
	if command == "" {
		m.transcript.addSystem("usage: !<shell command>")
		m.relayout()
		return m, nil
	}
	if m.shellRunning {
		m.transcript.addSystem("a shell command is already running")
		m.relayout()
		return m, nil
	}
	m.transcript.addUser("! " + command)
	m.remoteEcho("\n! " + command + "\n")
	m.shellRunning = true
	m.relayout()
	return m, runShellEscapeCmd(m.cwd, command)
}

// shellEscapeOutputCap bounds how many bytes of a "!cmd" shell escape the TUI
// buffers before folding it into the transcript. A runaway command (e.g. "!yes")
// would otherwise grow the buffer and the transcript without bound; the cap
// keeps a head and a rolling tail so both the start and the end of the output
// survive.
const shellEscapeOutputCap = 256 * 1024

// runShellEscapeCmd runs the shell command off the tea goroutine and reports its
// combined output through a shellEscapeMsg, so a slow command never blocks the
// update loop.
func runShellEscapeCmd(dir, command string) tea.Cmd {
	return func() tea.Msg {
		buf := shellexec.NewLimitBuffer(shellEscapeOutputCap)
		res := shellexec.Run(context.Background(), dir, command, buf)
		return shellEscapeMsg{command: command, output: buf.String(), exit: res.ExitCode, err: res.Err}
	}
}

// submitWhileRunning accepts /steer and safe /goal control subcommands while
// an agent run is in flight without interrupting it. Other drafts are kept in
// the composer with a hint.
func (m Model) submitWhileRunning() (tea.Model, tea.Cmd) {
	raw := strings.TrimSpace(m.input.Value())
	prompt := strings.TrimSpace(m.expandImages(m.expandPastes(m.input.Value())))
	if prompt == "" {
		return m, nil
	}
	if prompt == "/steer" || strings.HasPrefix(prompt, "/steer ") {
		m.recordHistory(raw)
		m.pastes = make(map[int]string)
		m.images = make(map[int]string)
		return m.runSteerCommand(prompt, true)
	}
	if prompt == "/goal" || strings.HasPrefix(prompt, "/goal ") {
		m.recordHistory(raw)
		m.pastes = make(map[int]string)
		m.images = make(map[int]string)
		return m.runGoalCommand(prompt, true)
	}
	if prompt == "/btw" || strings.HasPrefix(prompt, "/btw ") {
		m.recordHistory(raw)
		m.pastes = make(map[int]string)
		m.images = make(map[int]string)
		return m.runBtwCommand(prompt)
	}
	m.menu.close()
	m.transcript.addSystem("run in progress: use /steer <instructions> or /btw <question>, or Esc to interrupt")
	m.relayout()
	return m, nil
}

// refreshSlashMenu updates the autocomplete popup, restricting candidates to
// /steer (and /goal when a goal is active) while a run is active.
func (m *Model) refreshSlashMenu() {
	if m.running {
		m.menu.refreshFiltered(m.input.Value(), m.slash, func(c runtime.SlashCommand) bool {
			return c.Name == "steer" || c.Name == "btw" || (m.goalRunning && c.Name == "goal")
		})
		return
	}
	m.menu.refresh(m.input.Value(), m.slash)
}

// completeSlash fills the buffer with the highlighted candidate's "/name " so the
// user can go on to type arguments; the trailing space ends name-completion, so
// the refresh closes the popup. It is the Tab action while the menu is open.
func (m Model) completeSlash() Model {
	if c, ok := m.menu.current(); ok {
		m.input.SetValue("/" + c.Name + " ")
		m.refreshSlashMenu()
	}
	return m
}

// submitSlashSelected runs the command the popup highlights (Enter while the
// menu is open). Navigating with the arrows then pressing Enter runs the
// selected command even if the typed prefix is shorter; with no selection it
// falls back to the raw buffer so a fully-typed "/name" still runs.
func (m Model) submitSlashSelected() (tea.Model, tea.Cmd) {
	line := strings.TrimSpace(m.input.Value())
	if c, ok := m.menu.current(); ok {
		line = "/" + c.Name
	}
	m.recordHistory(line)
	return m.runSlash(line)
}

// runSlash resolves a slash-command line against the shared registry and folds
// its outcome into the transcript, mirroring the REPL's dispatch: the invocation
// is echoed as a user block; an action command's status (e.g. /help, /model)
// renders as a system block; a prompt/skill command's expanded text starts a
// run; a hybrid (plugin) command shows its notifications then runs its prompt.
// An unknown command surfaces the resolver error as a system block.
func (m Model) runSlash(line string) (tea.Model, tea.Cmd) {
	m.invalidatePrediction()
	m.prediction.prefill = ""
	// /exit and /quit terminate the TUI, mirroring the REPL loop which intercepts
	// them before slash resolution. They register only as no-op /help builtins, so
	// without this the registry would resolve them to an empty action.
	if line == "/exit" || line == "/quit" {
		m.shutdownRemote()
		m.quitting = true
		return m, tea.Quit
	}
	// /theme is intercepted before registry resolution: it mutates the model's
	// palette, propagates it to every rendered component, and persists the choice
	// to config.toml — state a pure string→string Action closure cannot reach.
	if line == "/theme" || strings.HasPrefix(line, "/theme ") {
		return m.runThemeCommand(line)
	}
	// /config is intercepted before registry resolution: it reads/writes the
	// user config.toml and applies live settings to the model.
	if line == "/config" || strings.HasPrefix(line, "/config ") {
		return m.runConfigCommand(line)
	}
	// Bare /swarm board opens the interactive full-screen Swarm Board modal.
	// Subcommands (/swarm board post|clear|N|--from|--kind) fall through to
	// slash resolution so they execute directly and print status in transcript.
	if strings.TrimSpace(line) == "/swarm board" {
		return m.runSwarmBoardCommand(line)
	}
	if name := cli.ReviewCommand(line); name != "" {
		m.transcript.addUser(line)
		m.input.Clear()
		m.menu.close()
		if m.session == nil || m.running || m.shellRunning {
			m.transcript.addSystem(name + " requires an idle session")
			m.relayout()
			return m, nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		m.verifyCancel = cancel
		m.running = true
		m.spinner.begin(time.Now(), m.thinkingLabel())
		m.spinner.pin("Verifying project changes")
		m.relayout()
		session := m.session

		return m, tea.Batch(func() tea.Msg { return verifyDoneMsg(cli.RunReview(ctx, session, line)) }, m.tickSpinner(), m.workingStatus("Verifying project changes"))
	}
	// /memory is intercepted before registry resolution (like /rebuild): it
	// prints the persistent-memory + infinite-context report, reading the live
	// memory store, memory root, session id, and messages that a slash Action
	// closure (string→string) cannot reach.
	if line == "/memory" || strings.HasPrefix(line, "/memory ") {
		m.transcript.addUser(line)
		m.input.Clear()
		m.menu.close()
		var buf bytes.Buffer
		var store *memory.Store
		var memoryRoot, sessionID string
		var msgs agentcore.MessageList
		window := m.live.ContextWindow
		if m.session != nil {
			store = m.session.memstore
			memoryRoot = m.session.memoryRoot
			sessionID = m.session.header.ID
			msgs = m.session.agentCtx.Messages
		}
		memstatus.RunMemory(&buf, store, memoryRoot, sessionID, msgs, window, m.opts.Dream)
		m.transcript.addSystem(strings.TrimRight(buf.String(), "\n"))
		m.relayout()
		return m, nil
	}
	if line == "/dream" || strings.HasPrefix(line, "/dream ") {
		return m.runDreamCommand(line)
	}
	// /status is intercepted before registry resolution (like /memory): it prints
	// the shared runtime/context/project/credentials/telemetry report, which reads
	// the session's live collaborators (live config, trust manager, telemetry
	// holder, slash registry) that a slash Action closure (string→string) cannot
	// reach. The rendering lives in the shared status package so the TUI and the
	// REPL produce byte-identical output.
	if line == "/status" || strings.HasPrefix(line, "/status ") {
		m.transcript.addUser(line)
		m.input.Clear()
		m.menu.close()
		if m.session == nil {
			m.transcript.addSystem("(status unavailable: no active session)")
			m.relayout()
			return m, nil
		}
		var buf bytes.Buffer
		status.RunStatus(&buf, m.session)
		m.transcript.addSystem(strings.TrimRight(buf.String(), "\n"))
		m.relayout()
		return m, nil
	}
	// /session is intercepted before registry resolution (like /memory): it prints
	// the conversation summary (session id, message count, estimated tokens, model/
	// provider, created time, compaction count) from the live context — state a
	// slash Action closure cannot reach. The rendering is shared with the REPL.
	if line == "/session" {
		m.transcript.addUser(line)
		m.input.Clear()
		m.menu.close()
		if m.session == nil {
			m.transcript.addSystem("(session unavailable: no active session)")
			m.relayout()
			return m, nil
		}
		var buf bytes.Buffer
		m.session.renderSession(&buf)
		m.transcript.addSystem(strings.TrimRight(buf.String(), "\n"))
		m.relayout()
		return m, nil
	}
	// /resume, /rename, /branch, and /clear switch or mutate the active session
	// and reset per-session view state — operations a string→string Action
	// closure cannot perform.
	if line == "/resume" || strings.HasPrefix(line, "/resume ") {
		return m.runResumeCommand(line)
	}
	if line == "/rename" || strings.HasPrefix(line, "/rename ") {
		return m.runRenameCommand(line)
	}
	if line == "/branch" || strings.HasPrefix(line, "/branch ") {
		return m.runBranchCommand(line)
	}
	if line == "/clear" || strings.HasPrefix(line, "/clear ") {
		return m.runClearCommand(line)
	}
	// /recap is intercepted before registry resolution (like /session): it reads
	// the live conversation and runs an isolated request without mutating or
	// persisting the session. The space-prefix guard routes "/recap <args>" to
	// the same handler (which answers with a usage note) instead of letting it
	// fall through to the registry's no-op placeholder.
	if line == "/recap" || strings.HasPrefix(line, "/recap ") {
		return m.runRecapCommand(line)
	}
	// /compact is intercepted before registry resolution (like /rebuild): it runs
	// the summarization stream and replaces the message list in place — work a
	// slash Action closure cannot do. It reuses the compacting indicator: the
	// spinner is pinned to "Compacting conversation…" while the summarization
	// runs off the tea loop, and compactDoneMsg clears it and reports the result.
	if line == "/compact" {
		m.transcript.addUser(line)
		m.input.Clear()
		m.menu.close()
		m.invalidateRecap()
		if m.session == nil {
			m.transcript.addSystem("(compact unavailable: no active session)")
			m.relayout()
			return m, nil
		}
		m.spinner.begin(time.Now(), m.thinkingLabel())
		m.spinner.pin("Compacting conversation")
		m.running = true
		m.relayout()
		return m, tea.Batch(m.session.compactCmd(), m.tickSpinner(), m.workingStatus("Compacting conversation"))
	}
	// /rebuild is intercepted before registry resolution (like /exit): it
	// reconstructs the shared context from a persisted checkpoint (or falls back
	// to compaction) and replaces the message list in place — work a slash Action
	// closure cannot do. It reuses the compacting-indicator: the spinner is armed
	// and pinned to "Preparing conversation context…" while the rebuild runs off
	// the tea loop, and rebuildDoneMsg clears it and reports the result.
	if line == "/rebuild" {
		m.transcript.addUser(line)
		m.input.Clear()
		m.menu.close()
		m.invalidateRecap()
		if m.session == nil {
			m.transcript.addSystem("(rebuild unavailable: no active session)")
			m.relayout()
			return m, nil
		}
		m.spinner.begin(time.Now(), m.thinkingLabel())
		m.spinner.pin("Preparing conversation context")
		m.running = true
		m.relayout()
		return m, tea.Batch(m.session.rebuildCmd(), m.tickSpinner(), m.workingStatus("Preparing conversation context"))
	}
	// /remote-control is intercepted before registry resolution (like /rebuild):
	// it starts/stops the LAN mirror server, which owns state (server, bridge,
	// listener Cmd) a string→string slash Action cannot hold.
	if line == "/remote-control" || strings.HasPrefix(line, "/remote-control ") {
		return m.runRemoteControl(line)
	}
	// /steer is intercepted before registry resolution because while a run is in
	// flight it enqueues non-interrupting guidance onto m.session.steer and
	// updates the spinner badge rather than starting a new run.
	if line == "/steer" || strings.HasPrefix(line, "/steer ") {
		return m.runSteerCommand(line, true)
	}
	// /plan and /goal are intercepted before registry resolution because they
	// mutate per-session mode state and launch read-only or autonomous runs.
	if line == "/plan" || strings.HasPrefix(line, "/plan ") {
		return m.runPlanCommand(line)
	}
	if line == "/goal" || strings.HasPrefix(line, "/goal ") {
		return m.runGoalCommand(line, true)
	}
	if line == "/btw" || strings.HasPrefix(line, "/btw ") {
		return m.runBtwCommand(line)
	}
	m.transcript.addUser(line)
	m.input.Clear()
	m.menu.close()
	m.relayout()
	if m.slash == nil {
		m.transcript.addSystem("Slash commands unavailable")
		return m, nil
	}
	outcome, err := m.slash.ResolveOutcome(line)
	if err != nil {
		m.transcript.addSystem(err.Error())
		return m, nil
	}
	if outcome.Message != "" {
		m.transcript.addSystem(outcome.Message)
	}
	// A live-state command (/model, /think) may have mutated m.live; sync the
	// status bar so the model/thinking segments reflect the switch immediately.
	var lineCmd tea.Cmd
	if m.live != nil {
		prevModel, prevThinking := m.statusBar.model, m.statusBar.thinking
		m.statusBar.SetModel(m.live.Model)
		m.statusBar.SetThinking(string(m.live.ThinkingLevel))
		if m.statusBar.model != prevModel || m.statusBar.thinking != prevThinking {
			lineCmd = m.requestStatusLine()
		}
	}
	// An action command is complete once its status is shown; a hybrid with no
	// prompt (notifications only) likewise starts no run.
	if outcome.Kind == runtime.SlashAction || outcome.Prompt == "" {
		return m, lineCmd
	}
	if trimmed := strings.TrimSpace(line); trimmed == "/swarm" || strings.HasPrefix(trimmed, "/swarm ") {
		m.session.ensureSwarmTool()
	}
	next, cmd := m.startPrompt(outcome.Prompt)
	return next, tea.Batch(cmd, lineCmd)
}

// runBtwCommand handles /btw in both idle and running states as a bottom
// overlay panel without mutating the main transcript, conversation, or session.
func (m Model) runBtwCommand(line string) (tea.Model, tea.Cmd) {
	question := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "/btw"))
	m.input.Clear()
	m.menu.close()
	m.input.Blur()
	if m.session == nil {
		m.btw.openStatic(question, "", "", "(btw unavailable: no active session)")
		m.relayout()
		return m, nil
	}
	if question == "" {
		if m.session.lastBtw == nil {
			m.btw.openStatic("", "Usage: /btw <question> — ask a quick side question without touching the main conversation.", "", "")
			m.relayout()
			return m, nil
		}
		base := m.session.lastBtwBase
		if base > len(m.session.lastBtw.Messages) {
			base = len(m.session.lastBtw.Messages)
		}
		var prevQ string
		var answerParts []string
		for _, msg := range m.session.lastBtw.Messages[base:] {
			switch item := msg.(type) {
			case agentcore.UserMessage:
				if q := strings.TrimSpace(agentcore.ContentToText(item.Content)); q != "" {
					prevQ = q
				}
			case agentcore.AssistantMessage:
				if body := strings.TrimSpace(agentcore.ContentToText(item.Content)); body != "" {
					answerParts = append(answerParts, body)
				}
			}
		}
		m.btw.openStatic(prevQ, strings.Join(answerParts, "\n\n"), "", "")
		m.relayout()
		return m, nil
	}
	m.btwSeq++
	m.btw.openLoading(question, m.btwSeq)
	m.relayout()
	return m, m.session.btwCmd(question, m.running, m.btwSeq)
}

func (m Model) handleBtwPanelKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		m.btw.close()
		focus := m.input.Focus()
		m.relayout()
		return m, focus
	case "c":
		if text := m.btw.copyableText(); text != "" {
			m.btw.copied = true
			return m, m.copyBtwText(text)
		}
		return m, nil
	case "up", "k":
		m.btw.scrollBy(-1, m.theme, m.width, m.btwMaxHeight())
		return m, nil
	case "down", "j":
		m.btw.scrollBy(1, m.theme, m.width, m.btwMaxHeight())
		return m, nil
	case "pgup":
		m.btw.scrollBy(-5, m.theme, m.width, m.btwMaxHeight())
		return m, nil
	case "pgdown":
		m.btw.scrollBy(5, m.theme, m.width, m.btwMaxHeight())
		return m, nil
	case "ctrl+c":
		return m, nil
	default:
		return m, nil
	}
}

func (m Model) copyBtwText(text string) tea.Cmd {
	if m.btwCopyFn != nil {
		return m.btwCopyFn(text)
	}
	return tea.Batch(tea.SetClipboard(text), func() tea.Msg {
		_ = clipboard.Copy(text)
		return nil
	})
}

func (m Model) btwMaxHeight() int {
	return m.btwMaxHeightFor(m.width, m.height)
}

func (m Model) btwMaxHeightFor(width, height int) int {
	if height <= 0 {
		height = 24
	}
	avail := height - m.statusLineHeight()
	if m.running {
		avail -= 3 + m.subagents.lineCount(width)
	}
	if avail < 1 {
		return 1
	}
	maxH := height * 45 / 100
	if maxH < 8 {
		maxH = 8
	}
	if avail >= 9 && avail-3 < maxH {
		maxH = avail - 3
	}
	if maxH > avail {
		maxH = avail
	}
	minH := 6
	if minH > avail {
		minH = avail
	}
	if maxH < minH {
		maxH = minH
	}
	return maxH
}

// runSteerCommand handles /steer in both running and idle states. While a run
// is active it enqueues non-interrupting guidance on m.session.steer so the
// loop applies it at the next turn boundary. When clearInput is false (e.g.
// steering sent from remote-control), the local composer draft is untouched.
func (m Model) runSteerCommand(line string, clearInput bool) (tea.Model, tea.Cmd) {
	arg := strings.TrimSpace(strings.TrimPrefix(line, "/steer"))
	if m.running {
		m.transcript.addUserMidRun(line)
	} else {
		m.transcript.addUser(line)
	}
	if clearInput {
		m.input.Clear()
		m.menu.close()
	}
	if m.running {
		m.remoteEcho("\n> " + line + "\n")
		switch arg {
		case "":
			if m.session == nil || m.session.steer == nil || m.session.steer.Len() == 0 {
				m.transcript.addSystem("usage: /steer <instructions> | clear (no steering queued)")
			} else {
				pending := m.session.steer.Pending()
				var b strings.Builder
				fmt.Fprintf(&b, "queued steering (%d):", len(pending))
				for i, item := range pending {
					fmt.Fprintf(&b, "\n  %d. %s", i+1, item)
				}
				m.transcript.addSystem(b.String())
			}
		case "clear":
			if m.session == nil || m.session.steer == nil {
				m.transcript.addSystem("steer: no queued steering instructions")
			} else {
				n := m.session.steer.Clear()
				m.spinner.setSteers(0)
				if n == 0 {
					m.transcript.addSystem("steer: no queued steering instructions")
				} else {
					m.transcript.addSystem(fmt.Sprintf("cleared %d queued steering instruction(s)", n))
				}
			}
		default:
			if m.session == nil || m.session.steer == nil {
				m.transcript.addSystem("(steer unavailable: no active session)")
			} else {
				n, _ := m.session.steer.Enqueue(arg)
				m.spinner.setSteers(n)
				m.transcript.addSystem(fmt.Sprintf("queued steering guidance (%d pending; will apply at next turn without interrupting)", n))
			}
		}
		m.relayout()
		return m, nil
	}
	switch arg {
	case "":
		m.transcript.addSystem("usage: /steer <instructions> (or /steer clear while running)")
		m.relayout()
		return m, nil
	case "clear":
		if m.session != nil && m.session.steer != nil {
			n := m.session.steer.Clear()
			m.spinner.setSteers(0)
			if n == 0 {
				m.transcript.addSystem("steer: no queued steering instructions")
			} else {
				m.transcript.addSystem(fmt.Sprintf("cleared %d queued steering instruction(s)", n))
			}
		} else {
			m.spinner.setSteers(0)
			m.transcript.addSystem("steer: no queued steering instructions")
		}
		m.relayout()
		return m, nil
	default:
		m.remoteEcho("\n> " + line + "\n")
		m.relayout()
		return m.startPrompt(runtime.FormatSteeringPrompt(arg))
	}
}

// recordHistory appends an submitted input to the browse history (skipping a
// consecutive duplicate, like a shell) and resets the browse cursor to the live
// draft, so the next ↑ starts from the most recent entry and any stashed draft is
// dropped. A blank entry is never stored.
func (m *Model) recordHistory(entry string) {
	entry = strings.TrimSpace(entry)
	if entry != "" && (len(m.history) == 0 || m.history[len(m.history)-1] != entry) {
		m.history = append(m.history, entry)
	}
	m.histIdx = len(m.history)
	m.histDraft = ""
}

// historyPrev recalls the previous submitted input into the composer, but only
// when the caret is on the first line — otherwise ↑ moves the caret within a
// multi-line draft. The first recall stashes the live draft so historyNext can
// restore it, and the cursor lands past the newest entry (len(history)) initially.
func (m Model) historyPrev(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if len(m.history) == 0 || m.input.Line() != 0 {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		m.refreshSlashMenu()
		m.relayout()
		return m, cmd
	}
	if m.histIdx == len(m.history) {
		m.histDraft = m.input.Value()
	}
	if m.histIdx > 0 {
		m.histIdx--
	}
	m.input.SetValue(m.history[m.histIdx])
	m.refreshSlashMenu()
	m.relayout()
	return m, nil
}

// historyNext walks forward toward more recent inputs — restoring the stashed
// draft once it steps past the newest entry — but only while browsing and with
// the caret on the last line; otherwise ↓ moves the caret within a multi-line
// draft.
func (m Model) historyNext(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.histIdx >= len(m.history) || m.input.Line() != m.input.LineCount()-1 {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		m.refreshSlashMenu()
		m.relayout()
		return m, cmd
	}
	m.histIdx++
	if m.histIdx == len(m.history) {
		m.input.SetValue(m.histDraft)
	} else {
		m.input.SetValue(m.history[m.histIdx])
	}
	m.refreshSlashMenu()
	m.relayout()
	return m, nil
}

// startPrompt launches an agent run for prompt, blurring the editor and flipping
// to running when a run starter is wired. With no starter (pre-session model /
// tests) it records the pre-#392 system note and stays idle. It is shared by a
// plain submit and by a slash prompt/skill command.
func (m Model) startPrompt(prompt string) (tea.Model, tea.Cmd) {
	m.invalidatePrediction()
	m.prediction.prefill = ""
	if m.startRunFn == nil {
		m.transcript.addSystem("(run not wired up: see session assembly in #392)")
		return m, nil
	}
	m.invalidateRecap()
	m.statusLine.messages++
	ch, cmd := m.startRunFn(prompt)
	m.runCh = ch
	m.running = true
	m.runInterrupted = false
	m.runTurnError = ""
	m.runTools = 0
	m.spinner.begin(time.Now(), m.thinkingLabel())
	m.relayout()
	return m, tea.Batch(cmd, m.tickSpinner(), m.workingStatus("Thinking"))
}

// statusCmd encodes an OSC 7501 report as a Bubble Tea raw-output command. It
// is nil when status reporting is disabled (tests or non-terminal output).
func (m Model) statusCmd(rep programstatus.Report) tea.Cmd {
	if !m.statusEnabled {
		return nil
	}
	seq := programstatus.Sequence(rep)
	if seq == "" {
		return nil
	}
	return tea.Raw(seq)
}

// workingStatus is statusCmd shorthand for a working root report.
func (m Model) workingStatus(msg string) tea.Cmd {
	return m.statusCmd(programstatus.Root(programstatus.StateWorking, msg))
}

// runEndReport picks the terminal Program Status state for a finished run.
func (m Model) runEndReport(err error) programstatus.Report {
	switch {
	case m.runInterrupted:
		return programstatus.Root(programstatus.StateIdle, "Interrupted")
	case err != nil:
		return programstatus.Root(programstatus.StateError, err.Error())
	case m.runTurnError != "":
		return programstatus.Root(programstatus.StateError, m.runTurnError)
	default:
		return programstatus.Root(programstatus.StateDone, "Response ready")
	}
}

// thinkingLabel returns the current thinking-effort label for the spinner stats
// (e.g. "medium"), or "" when no thinking level is configured so the stat is
// omitted. It reads the live config the /model command mutates, falling back to
// the launch Options.
func (m Model) thinkingLabel() string {
	if m.live != nil && m.live.ThinkingLevel != "" {
		return string(m.live.ThinkingLevel)
	}
	return string(m.opts.ThinkingLevel)
}

// taskDescription pulls the human-readable "description" out of a `task` tool
// call's decoded arguments for the sub-agent panel's row label. It returns ""
// when absent or non-string (the description field is optional in the schema),
// in which case the panel row leads with the activity instead.
func taskDescription(input map[string]any) string {
	if s, ok := input["description"].(string); ok {
		return s
	}
	return ""
}

// tickSpinner schedules the next spinner animation frame. The model re-issues it
// on each spinnerTickMsg while running, so the animation self-sustains until the
// run ends (the tick is simply not re-issued once idle).
func (m Model) tickSpinner() tea.Cmd {
	return tea.Tick(spinnerInterval, func(t time.Time) tea.Msg {
		return spinnerTickMsg(t)
	})
}

// interruptOrQuit is the shared Esc / bare-Ctrl+C action: a two-stage interrupt
// (FR-14) that stops an in-flight run on the first press and stays in the
// program, or quits when idle.
func (m Model) interruptOrQuit() (tea.Model, tea.Cmd) {
	if m.running {
		if m.verifyCancel != nil {
			m.verifyCancel()
			return m, nil
		}
		if m.dreamCancel != nil {
			m.dreamCancel()
			m.transcript.addSystem("(interrupting dream consolidation…)")
			return m, m.statusCmd(programstatus.Root(programstatus.StateIdle, "Interrupted"))
		}
		m.runInterrupted = true
		if m.goalRunning && m.session != nil && m.session.goal != nil && m.session.goal.Snapshot().Status == agenttool.GoalActive {
			m.session.goal.SetStatus(agenttool.GoalPaused)
			if m.interruptFn != nil {
				m.interruptFn()
			}
			m.transcript.addSystem("(interrupting goal — run /goal resume to continue)")
			return m, m.statusCmd(programstatus.Root(programstatus.StateIdle, "Goal paused"))
		}
		if m.interruptFn != nil {
			m.interruptFn()
		}
		m.transcript.addSystem("(interrupting the current run…)")
		return m, m.statusCmd(programstatus.Root(programstatus.StateIdle, "Interrupted"))
	}
	m.shutdownRemote()
	m.quitting = true
	return m, tea.Quit
}

// shutdownRemote stops the remote-control server on quit so the listener and
// WebSocket are released cleanly. A no-op when remote control is off or no
// session is bound.
func (m Model) shutdownRemote() {
	if m.session != nil {
		m.session.stopRemote()
	}
}

// feedInput forwards a message (a paste payload) to the editor, then refreshes
// the slash menu and re-lays out because inserted text can add lines (growing
// the editor) or begin a "/name". It is the shared tail of the paste handlers.
func (m Model) feedInput(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.refreshSlashMenu()
	m.relayout()
	return m, cmd
}

// pastePlaceholderRe matches the "[Pasted text #N +M lines]" tokens handlePaste
// leaves in the composer, capturing the id so expandPastes can swap the stored
// body back in at submit.
var pastePlaceholderRe = regexp.MustCompile(`\[Pasted text #(\d+) \+\d+ lines\]`)

// handlePaste inserts a pasted payload into the editor. A multi-line paste is
// collapsed to a compact "[Pasted text #N +M lines]" placeholder (the full body
// stashed in m.pastes for expansion at submit), so a large paste does not flood
// the composer — mirroring Claude Code. A single-line paste is inserted verbatim.
func (m Model) handlePaste(content string) (tea.Model, tea.Cmd) {
	if content == "" {
		return m, nil
	}
	if strings.Contains(content, "\n") {
		if m.pastes == nil {
			m.pastes = make(map[int]string)
		}
		m.pasteSeq++
		id := m.pasteSeq
		m.pastes[id] = content
		lines := strings.Count(content, "\n") + 1
		placeholder := fmt.Sprintf("[Pasted text #%d +%d lines]", id, lines)
		return m.feedInput(tea.PasteMsg{Content: placeholder})
	}
	return m.feedInput(tea.PasteMsg{Content: content})
}

// expandPastes replaces every paste placeholder in s with its stored body, so
// the submitted prompt carries the real pasted text rather than the compact
// token the user saw in the composer. An unknown id (e.g. the user edited the
// token) is left as-is. It returns s unchanged when no pastes are stashed.
func (m Model) expandPastes(s string) string {
	if len(m.pastes) == 0 {
		return s
	}
	return pastePlaceholderRe.ReplaceAllStringFunc(s, func(tok string) string {
		sm := pastePlaceholderRe.FindStringSubmatch(tok)
		id, err := strconv.Atoi(sm[1])
		if err != nil {
			return tok
		}
		if body, ok := m.pastes[id]; ok {
			return body
		}
		return tok
	})
}

// handleImagePaste stashes a pasted image (already saved to a temp PNG at path)
// and drops a compact "[Image #N]" placeholder into the composer, mirroring the
// text-paste placeholder. submit expands it into an "@image:<path>" reference so
// BuildUserContent attaches the image as multimodal content. An empty path falls
// back to a plain text read.
func (m Model) handleImagePaste(path string) (tea.Model, tea.Cmd) {
	if path == "" {
		return m, tea.ReadClipboard
	}
	if m.images == nil {
		m.images = make(map[int]string)
	}
	m.imageSeq++
	id := m.imageSeq
	m.images[id] = path
	placeholder := fmt.Sprintf("[Image #%d]", id)
	return m.feedInput(tea.PasteMsg{Content: placeholder})
}

// imagePlaceholderRe matches the "[Image #N]" tokens handleImagePaste leaves in
// the composer, capturing the id so expandImages can swap the stored temp path
// back in as an "@image:<path>" reference at submit.
var imagePlaceholderRe = regexp.MustCompile(`\[Image #(\d+)\]`)

// expandImages replaces every image placeholder in s with an "@image:<path>"
// reference so BuildUserContent reads and attaches the pasted image. An unknown id
// (e.g. the user edited the token) is left as-is. It returns s unchanged when no
// images are stashed.
func (m Model) expandImages(s string) string {
	if len(m.images) == 0 {
		return s
	}
	return imagePlaceholderRe.ReplaceAllStringFunc(s, func(tok string) string {
		sm := imagePlaceholderRe.FindStringSubmatch(tok)
		id, err := strconv.Atoi(sm[1])
		if err != nil {
			return tok
		}
		if p, ok := m.images[id]; ok {
			return "@image:" + p
		}
		return tok
	})
}

// pumpNext re-issues waitForEvent for the in-flight run so the next bridged msg
// is pulled. It returns nil once the run has ended (runCh cleared), stopping the
// pump.
func (m Model) pumpNext() tea.Cmd {
	if m.running && m.runCh != nil {
		return waitForEvent(m.runCh)
	}
	return nil
}

// View implements tea.Model. By default it renders in primary-screen (inline)
// mode so committed transcript history lives in the terminal's native
// scrollback with the terminal's native scrollbar, scrolling, and text
// selection. Full-screen modals (/theme, /config, /swarm) temporarily switch to
// AltScreen and restore inline mode on close.
func (m Model) View() tea.View {
	if m.quitting {
		return tea.View{}
	}
	return tea.View{
		Content:   m.renderContent(),
		AltScreen: m.modalActive(),
		MouseMode: tea.MouseModeNone,
	}
}

// liveRowBudget returns the number of rows renderContent may spend on the live
// transcript region: the terminal height minus the status bar, the composer (or
// the /btw overlay), any running spinner/sub-agent rows, and the separator rows
// around them. A non-positive result means no live row fits, so the caller must
// not draw any.
func (m Model) liveRowBudget() int {
	width := m.width
	if width <= 0 {
		width = 80
	}
	height := m.height
	if height <= 0 {
		height = 24
	}
	bottomH := 1
	if m.btw.active {
		_, bottomH, _, _ = m.btw.layout(m.theme, width, m.btwMaxHeightFor(width, height))
	} else {
		var bb strings.Builder
		if menu := m.menu.view(width); menu != "" {
			bb.WriteString(menu)
			bb.WriteByte('\n')
		}
		bb.WriteString(m.input.View())
		bottomH = strings.Count(bb.String(), "\n") + 1
	}
	runningH := 0
	if m.running {
		var rb strings.Builder
		rb.WriteByte('\n')
		if panel := m.subagents.view(m.theme, width, time.Now()); panel != "" {
			rb.WriteString(panel)
			rb.WriteByte('\n')
		}
		if line := m.spinner.view(width); line != "" {
			rb.WriteString(line)
			rb.WriteByte('\n')
		}
		rb.WriteByte('\n')
		runningH = strings.Count(rb.String(), "\n")
	}
	reserve := 1
	if !m.running {
		reserve = 2 // extra blank separator line above bottom chrome
	}
	maxLive := height - m.statusLineHeight() - bottomH - runningH - reserve
	if maxLive < 0 {
		maxLive = 0
	}
	return maxLive
}

// renderContent builds the compact inline bottom region (unflushed live
// transcript tail, optional running spinner/subagents, /btw overlay or
// autocomplete menu + composer, and persistent status bar) or the active
// full-screen modal content.
func (m Model) renderContent() string {
	if m.ask.active {
		return m.renderAskDialogContent()
	}
	if m.picker.active {
		return m.renderThemePickerContent()
	}
	if m.configPicker.active {
		return m.renderConfigPickerContent()
	}
	if m.swarmBoard.active {
		return m.renderSwarmBoardContent()
	}
	width := m.width
	if width <= 0 {
		width = 80
	}
	height := m.height
	if height <= 0 {
		height = 24
	}

	status := m.renderStatusLine(width)

	var bottom string
	if m.btw.active {
		bottom, _, _, _ = m.btw.layout(m.theme, width, m.btwMaxHeightFor(width, height))
	} else {
		var bb strings.Builder
		if menu := m.menu.view(width); menu != "" {
			bb.WriteString(menu)
			bb.WriteByte('\n')
		}
		bb.WriteString(m.input.View())
		bottom = bb.String()
	}

	var runningBlock string
	if m.running {
		var rb strings.Builder
		rb.WriteByte('\n')
		if panel := m.subagents.view(m.theme, width, time.Now()); panel != "" {
			rb.WriteString(panel)
			rb.WriteByte('\n')
		}
		if line := m.spinner.view(width); line != "" {
			rb.WriteString(line)
			rb.WriteByte('\n')
		}
		rb.WriteByte('\n')
		runningBlock = rb.String()
	}

	live := ""
	if maxLive := m.liveRowBudget(); maxLive > 0 {
		live = m.transcript.liveView(maxLive)
	}

	var b strings.Builder
	if live != "" {
		b.WriteString(live)
		b.WriteByte('\n')
		if !m.running {
			b.WriteByte('\n')
		}
	}
	if runningBlock != "" {
		b.WriteString(runningBlock)
	}
	b.WriteString(bottom)
	b.WriteByte('\n')
	b.WriteString(status)
	return b.String()
}

// relayout re-sizes the transcript width and available live-height budget after
// reserving the status bar, composer/menu (or /btw overlay), and any running
// spinner/sub-agent rows.
func (m *Model) relayout() {
	if m.width <= 0 || m.height <= 0 {
		return
	}
	m.input.SetWidth(m.width)
	rows := m.height - m.statusLineHeight()
	if m.btw.active {
		rows -= m.btw.panelHeight(m.theme, m.width, m.btwMaxHeight())
	} else {
		rows -= m.input.Height() + m.menu.rows()
	}
	if m.running {
		rows -= 3 // blank rows around + the working spinner row above the input
		// The sub-agent panel reserves one status row per live sub-agent, plus the
		// wrapped output lines of the expanded row (if any); an empty panel reserves
		// nothing so the single-run layout is unchanged.
		rows -= m.subagents.lineCount(m.width)
	}
	if rows < 0 {
		rows = 0
	}
	m.transcript.setSize(m.width, rows)
}

// transcriptHeight returns the fallback number of rows for the transcript before
// the first size message arrives: the total minus the status bar and a single
// input row, floored at zero so tiny terminals never produce a negative extent.
func transcriptHeight(total int) int {
	h := total - 2
	if h < 0 {
		h = 0
	}
	return h
}

type verifyDoneMsg string
