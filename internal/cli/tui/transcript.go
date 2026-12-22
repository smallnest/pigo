package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/ui"
)

// This file implements the scrolling transcript region of the full-screen TUI
// (US-005, SPEC 5.1 transcript, FR-5/FR-10). The transcript owns a
// viewport.Model and an ordered list of rendered blocks (user / assistant /
// system turns). Streaming assistant text arrives as textDeltaMsg values that
// append to the current assistant block; turnEndMsg finalizes it. Content is
// re-flowed through the viewport with theme.WrapToWidth at the live width so CJK
// and emoji never split mid-rune. Tool cards are a later node (#389); this file
// leaves a clean seam (system lines) without building cards.

// blockRole distinguishes the three transcript block kinds so each renders with
// its own theme style.
type blockRole int

const (
	roleUser blockRole = iota
	roleAssistant
	roleSystem
	roleTool
	roleThought
	roleActivity
	// roleBanner is the startup logo + config splash. Its text is pre-rendered
	// (already colored, already laid out) and emitted verbatim, so reflow neither
	// wraps it nor overrides its colors with a role style.
	roleBanner
)

// transcriptBlock is one rendered turn in the transcript. text is the raw
// (unstyled, unwrapped) message body; the role selects the theme style and any
// prefix applied at render time. For roleTool blocks text is unused and card
// points at the live tool card (#389); the pointer lets a later toolEndMsg /
// Ctrl+O mutate the card in place and have it re-render on the next reflow.
type transcriptBlock struct {
	role     blockRole
	text     string
	stream   *strings.Builder
	card     *toolCard
	activity *activityBlock
	expanded bool

	rendered          string
	renderedWidth     int
	renderedStreaming bool
	renderedValid     bool
	altRendered       string
	altWidth          int
	altStreaming      bool
	altValid          bool
}

func (b *transcriptBlock) invalidateRender() {
	b.renderedValid = false
	b.altValid = false
}

// displayText returns the current streaming body while a delta turn is in
// progress, or the finalized block text otherwise.
func (b transcriptBlock) displayText() string {
	if b.stream != nil {
		return b.stream.String()
	}
	return b.text
}

type activityBlock struct {
	thought  string
	tools    []*toolCard
	duration time.Duration
	expanded bool
}

// transcript is the scrolling message log. It wraps a viewport.Model and keeps
// the source blocks so it can re-flow on width changes. activeAssistant indexes
// the assistant block currently receiving streaming deltas, or -1 when no turn
// is streaming.
type transcript struct {
	vp           viewport.Model
	theme        Theme
	showThinking bool
	showTools    bool

	// totalWidth is the full width the transcript may occupy (terminal columns
	// minus any chrome the model reserves). width (below) is the content width
	// the blocks actually wrap to: it equals totalWidth when the content fits, or
	// totalWidth-1 when it overflows and a scrollbar column must be held back.
	// reflow recomputes width from totalWidth on every content change, so the bar
	// column appears/disappears correctly even as a run streams in new lines.
	totalWidth int

	// width is the content width (terminal columns) the blocks wrap to. It is
	// separate from the viewport's own width so reflow measurements stay stable
	// even before the first size message.
	width int

	blocks          []transcriptBlock
	activeAssistant int
	activeActivity  int

	// follow is the stick-to-bottom intent: while true, every reflow snaps the
	// viewport to the newest line so streamed output stays visible. It is set
	// when the user submits a turn and cleared when they scroll up to read
	// history (re-armed when they scroll back to the bottom). Tracking intent
	// explicitly — rather than sampling viewport.AtBottom() inside reflow — keeps
	// auto-scroll correct across height changes (setSize resizes the viewport
	// before reflow runs, which would make an AtBottom() sample read false).
	follow bool
}

// newTranscript builds an empty transcript with the given theme. The viewport
// starts zero-sized; the model drives setSize from the first tea.WindowSizeMsg.
func newTranscript(theme Theme) transcript {
	vp := viewport.New()
	return transcript{
		vp:              vp,
		theme:           theme,
		showThinking:    true,
		showTools:       true,
		activeAssistant: -1,
		activeActivity:  -1,
	}
}

// setSize resizes the transcript's viewport and re-flows the blocks to the new
// width. A non-positive dimension is clamped to zero so the viewport never sees
// a negative extent. width is the total space available; reflow decides whether
// to spend one column on the scrollbar based on whether the content overflows.
func (t *transcript) setSize(width, height int) {
	if width < 0 {
		width = 0
	}
	if height < 0 {
		height = 0
	}
	t.totalWidth = width
	t.vp.SetHeight(height)
	t.reflow()
}

// addUser appends a user turn and closes any streaming assistant block, then
// re-flows. Submitting a prompt is an explicit action where the user always
// wants to see their new turn and the response that follows, so it re-arms
// follow: the viewport snaps to the bottom even if the user had scrolled up
// (e.g. reading the startup banner) — otherwise the streamed reply would
// accumulate off-screen and look like nothing happened. Subsequent streaming
// deltas keep the bottom via follow, which the user can pause by scrolling up.
func (t *transcript) addUser(text string) {
	t.blocks = append(t.blocks, transcriptBlock{role: roleUser, text: text})
	t.activeAssistant = -1
	t.follow = true
	t.reflow()
}

// addSystem appends a system / meta notice (used for run lifecycle and other
// inline notes).
func (t *transcript) addSystem(text string) {
	t.blocks = append(t.blocks, transcriptBlock{role: roleSystem, text: text})
	t.reflow()
}

// addBanner appends a pre-rendered splash block (startup logo + config). It is
// emitted verbatim by renderBlock, so its colors and horizontal layout survive
// reflow untouched.
func (t *transcript) addBanner(text string) {
	t.blocks = append(t.blocks, transcriptBlock{role: roleBanner, text: text})
	t.reflow()
}

// setShowThinking controls whether thinking/thought blocks are rendered,
// invalidating cached renders and re-flowing existing turns.
func (t *transcript) setShowThinking(show bool) {
	if t.showThinking == show {
		return
	}
	t.showThinking = show
	t.invalidateAll()
	t.reflow()
}

// setShowTools controls whether tool-call cards and tool activity are rendered,
// invalidating cached renders and re-flowing existing turns.
func (t *transcript) setShowTools(show bool) {
	if t.showTools == show {
		return
	}
	t.showTools = show
	t.invalidateAll()
	t.reflow()
}

// setTheme swaps the transcript's palette, invalidates every cached render, and
// re-flows so existing turns (including finalized Markdown) repaint immediately.
func (t *transcript) setTheme(theme Theme) {
	t.theme = theme
	t.invalidateAll()
	t.reflow()
}

// invalidateAll drops cached renderings for every block; callers re-flow.
func (t *transcript) invalidateAll() {
	for i := range t.blocks {
		t.blocks[i].invalidateRender()
	}
}

// replaceBanner updates the startup splash text (for example after a theme
// change) and invalidates its cached render without re-flowing on its own.
func (t *transcript) replaceBanner(text string) {
	for i := range t.blocks {
		if t.blocks[i].role == roleBanner {
			t.blocks[i].text = text
			t.blocks[i].invalidateRender()
			return
		}
	}
}

// addToolCard appends a rich tool-call card (#389) as an ordered block so it
// renders inline in the transcript. The card is held by pointer, so a later
// state change (toolEndMsg) or expand toggle (Ctrl+O) followed by reflow
// re-renders it in place.
func (t *transcript) addToolCard(c *toolCard) {
	if t.activeActivity >= 0 && t.activeActivity < len(t.blocks) &&
		t.blocks[t.activeActivity].activity != nil {
		t.blocks[t.activeActivity].activity.tools = append(t.blocks[t.activeActivity].activity.tools, c)
		t.reflow()
		return
	}
	t.blocks = append(t.blocks, transcriptBlock{role: roleTool, card: c})
	t.reflow()
}

func (t *transcript) startActivity() {
	t.blocks = append(t.blocks, transcriptBlock{
		role:     roleActivity,
		activity: &activityBlock{expanded: true},
	})
	t.activeActivity = len(t.blocks) - 1
	t.reflow()
}

// addThought appends a collapsed reasoning block. The full reasoning text stays
// in the transcript and expands with Ctrl+O.
func (t *transcript) addThought(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	t.blocks = append(t.blocks, transcriptBlock{role: roleThought, text: text})
	t.reflow()
}

// appendDelta grows the current assistant block by delta, creating the block on
// the first delta of a turn. The re-flow auto-sticks to the bottom when the user
// has not scrolled up.
func (t *transcript) appendDelta(delta string) {
	if strings.TrimSpace(delta) != "" {
		t.collapseActivities()
	}
	if t.activeAssistant < 0 {
		t.blocks = append(t.blocks, transcriptBlock{
			role:   roleAssistant,
			stream: &strings.Builder{},
		})
		t.activeAssistant = len(t.blocks) - 1
	}
	blk := &t.blocks[t.activeAssistant]
	if blk.stream == nil {
		blk.stream = &strings.Builder{}
		blk.stream.WriteString(blk.text)
		blk.text = ""
	}
	blk.stream.WriteString(delta)
	blk.invalidateRender()
	t.reflow()
}

// finalizeTurn closes the streaming assistant block. When the final message
// carries text it becomes the block's authoritative body (covering turns that
// arrive without incremental deltas); otherwise the accumulated deltas stand.
func (t *transcript) finalizeTurn(msg agentcore.AssistantMessage) {
	text := agentcore.ContentToText(msg.Content)
	thought := thinkingFromContent(msg.Content)
	if strings.TrimSpace(text) != "" {
		t.collapseActivities()
	}
	if t.activeAssistant >= 0 {
		blk := &t.blocks[t.activeAssistant]
		if text != "" {
			blk.text = text
			blk.stream = nil
		} else if blk.stream != nil {
			blk.text = blk.stream.String()
			blk.stream = nil
		}
		blk.invalidateRender()
		if thought != "" && t.activeActivity < 0 {
			index := t.activeAssistant
			t.blocks = append(t.blocks, transcriptBlock{})
			copy(t.blocks[index+1:], t.blocks[index:])
			t.blocks[index] = transcriptBlock{role: roleThought, text: thought}
			t.activeAssistant++
		}
	} else if thought != "" || text != "" {
		if thought != "" && t.activeActivity < 0 {
			t.blocks = append(t.blocks, transcriptBlock{role: roleThought, text: thought})
		}
		if text != "" {
			t.blocks = append(t.blocks, transcriptBlock{role: roleAssistant, text: text})
		}
	}
	t.activeAssistant = -1
	t.activeActivity = -1
	t.reflow()
}

func (t *transcript) collapseActivities() {
	for i := range t.blocks {
		if t.blocks[i].role == roleActivity && t.blocks[i].activity != nil {
			t.blocks[i].activity.expanded = false
		}
	}
}

func (t *transcript) finalizeActivity(duration time.Duration, thought string) {
	if t.activeActivity < 0 || t.activeActivity >= len(t.blocks) {
		return
	}
	activity := t.blocks[t.activeActivity].activity
	if activity == nil {
		return
	}
	if thought != "" {
		activity.thought = thought
	}
	activity.duration = duration
	if activity.thought == "" && len(activity.tools) == 0 {
		t.blocks = append(t.blocks[:t.activeActivity], t.blocks[t.activeActivity+1:]...)
		if t.activeAssistant > t.activeActivity {
			t.activeAssistant--
		}
		t.activeActivity = -1
	}
}

func thinkingFromContent(content agentcore.ContentList) string {
	var parts []string
	for _, block := range content {
		if thought, ok := block.(agentcore.ThinkingContent); ok && strings.TrimSpace(thought.Thinking) != "" {
			parts = append(parts, thought.Thinking)
		}
	}
	return strings.Join(parts, "\n\n")
}

// update forwards a message (typically a key press or scroll) to the viewport so
// PgUp/PgDn/arrow scrolling works, then re-syncs the follow intent: scrolling up
// off the bottom pauses auto-scroll, and scrolling back to the bottom re-arms it.
func (t *transcript) update(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	t.vp, cmd = t.vp.Update(msg)
	t.follow = t.vp.AtBottom()
	return cmd
}

// toggleCollapsibles expands or collapses every collapsible transcript block
// together. If any block is collapsed, one Ctrl+O reveals all of them; once all
// are expanded, the next press collapses them again. This keeps earlier activity
// summaries reachable even when a run produced several tool rounds.
func (t *transcript) toggleCollapsibles() bool {
	expand := false
	found := false
	for i := range t.blocks {
		switch t.blocks[i].role {
		case roleActivity:
			if t.blocks[i].activity == nil {
				continue
			}
			found = true
			if !t.blocks[i].activity.expanded {
				expand = true
			}
		case roleTool:
			if t.blocks[i].card == nil {
				continue
			}
			found = true
			if !t.blocks[i].card.expanded {
				expand = true
			}
		case roleThought:
			found = true
			if !t.blocks[i].expanded {
				expand = true
			}
		}
	}
	if !found {
		return false
	}
	for i := range t.blocks {
		switch t.blocks[i].role {
		case roleActivity:
			if t.blocks[i].activity != nil {
				t.blocks[i].activity.expanded = expand
			}
		case roleTool:
			if t.blocks[i].card != nil {
				t.blocks[i].card.expanded = expand
			}
		case roleThought:
			t.blocks[i].expanded = expand
			t.blocks[i].invalidateRender()
		}
	}
	t.reflow()
	return true
}

// toggleAtRow toggles the collapsible block whose header or summary occupies
// the given visible transcript row. It is used by mouse clicks and maps the
// viewport row back through the current scroll offset.
func (t *transcript) toggleAtRow(row int) bool {
	if row < 0 || row >= t.vp.Height() {
		return false
	}
	target := t.vp.YOffset() + row
	line := 0
	for i := range t.blocks {
		rendered := t.renderBlock(t.blocks[i], i == t.activeAssistant)
		if rendered == "" {
			continue
		}
		if line > 0 {
			line++
		}
		if target == line {
			return t.toggleBlock(i)
		}
		line += strings.Count(rendered, "\n") + 1
		if target < line {
			return false
		}
	}
	return false
}

func (t *transcript) toggleBlock(index int) bool {
	switch t.blocks[index].role {
	case roleActivity:
		if t.blocks[index].activity == nil {
			return false
		}
		t.blocks[index].activity.expanded = !t.blocks[index].activity.expanded
	case roleTool:
		if t.blocks[index].card == nil {
			return false
		}
		t.blocks[index].card.expanded = !t.blocks[index].card.expanded
	case roleThought:
		t.blocks[index].expanded = !t.blocks[index].expanded
		t.blocks[index].invalidateRender()
	default:
		return false
	}
	t.reflow()
	return true
}

// scrollToRow positions the viewport so the scrollbar thumb aligns with the
// given viewport row y (0-based). It is the inverse of the thumb-position math
// in scrollbar(): pressing or dragging on row y maps that row to the matching
// scroll offset, so clicking the gutter jumps there and dragging the thumb
// tracks the cursor. It is a no-op when the content fits (nothing to scroll).
func (t *transcript) scrollToRow(y int) {
	h := t.vp.Height()
	if h <= 0 {
		return
	}
	total := t.vp.TotalLineCount()
	if total <= h {
		return
	}
	thumb := h * h / total
	if thumb < 2 {
		thumb = 2
	}
	if thumb > h {
		thumb = h
	}
	span := h - thumb // rows the thumb top can occupy
	if span <= 0 {
		return
	}
	// Center the grab on the thumb: aim its top at y minus half its body so the
	// cursor sits roughly mid-thumb, then clamp into the track.
	top := y - thumb/2
	if top < 0 {
		top = 0
	}
	if top > span {
		top = span
	}
	maxOff := total - h
	t.vp.SetYOffset(top * maxOff / span)
	t.follow = t.vp.AtBottom()
}

// viewportHeight reports the number of visible transcript rows, so the model can
// tell whether a mouse Y falls within the scrollable region.
func (t transcript) viewportHeight() int { return t.vp.Height() }

// overflowing reports whether the transcript has more content than fits in the
// viewport, i.e. there is history to scroll. relayout uses this to reserve the
// scrollbar column only when scrolling is possible, and view uses it to decide
// whether to attach the thumb at all.
func (t transcript) overflowing() bool {
	return t.vp.Height() > 0 && t.vp.TotalLineCount() > t.vp.Height()
}

// view renders the current visible slice of the transcript. When the content
// overflows the viewport a one-column vertical scrollbar is drawn down the right
// edge (FR-10): each viewport row is normalized to exactly the content width
// before the scrollbar cell is appended, so the bar sits flush against the
// terminal's right edge and a dangling SGR from Markdown rendering can never
// bleed into (and hide) the bar column. When everything fits there is nothing to
// scroll, so no bar is drawn and the viewport uses the full width (relayout
// releases the reserved column in that case).
func (t transcript) view() string {
	if !t.overflowing() {
		return t.vp.View()
	}

	bar := strings.Split(t.scrollbar(), "\n")
	body := strings.Split(t.vp.View(), "\n")

	// Fit every body line to exactly t.width columns (ANSI-aware pad/truncate),
	// terminating any open style so the bar cell renders on a clean slate.
	fit := lipgloss.NewStyle().Width(t.width).MaxWidth(t.width)

	var b strings.Builder
	for i := 0; i < len(bar); i++ {
		if i > 0 {
			b.WriteByte('\n')
		}
		line := ""
		if i < len(body) {
			line = body[i]
		}
		if t.width > 0 {
			b.WriteString(fit.Render(line))
		}
		b.WriteString(bar[i])
	}
	return b.String()
}

// scrollbar renders the one-column vertical scrollbar the height of the
// viewport. A proportional thumb marks the visible window and its position marks
// the scroll offset, so scrolling up through history moves the thumb; the
// remaining rows draw a thin groove (│). The thumb is drawn as a capsule like
// the macOS system scrollbar: a lower-half block ▄ caps the top and an upper-half
// block ▀ caps the bottom (their filled halves sit on the inner edges so the
// outer ends taper to rounded), with the full block █ filling the body rows
// between the caps. The thumb is never shorter than three rows, so the capsule
// always shows a body between its two rounded caps rather than collapsing to a
// flat blob. When the content fits (no overflow) the capsule fills the full
// height.
func (t transcript) scrollbar() string {
	h := t.vp.Height()
	if h <= 0 {
		return ""
	}
	total := t.vp.TotalLineCount()
	thumb := h
	pos := 0
	if total > h {
		thumb = h * h / total
		// Keep the capsule shape (rounded cap + body + rounded cap) by never
		// letting the thumb shrink below three rows; clamp down to the viewport
		// height when it is shorter than that.
		if thumb < 3 {
			thumb = 3
		}
		if thumb > h {
			thumb = h
		}
		maxOff := total - h
		off := t.vp.YOffset()
		if off > maxOff {
			off = maxOff
		}
		if maxOff > 0 {
			pos = off * (h - thumb) / maxOff
		}
	}
	var b strings.Builder
	for i := 0; i < h; i++ {
		if i > 0 {
			b.WriteByte('\n')
		}
		switch {
		case i < pos || i >= pos+thumb:
			b.WriteString(t.theme.ScrollTrack.Render("│"))
		case thumb >= 2 && i == pos:
			b.WriteString(t.theme.ScrollThumb.Render("▄"))
		case thumb >= 2 && i == pos+thumb-1:
			b.WriteString(t.theme.ScrollThumb.Render("▀"))
		default:
			b.WriteString(t.theme.ScrollThumb.Render("█"))
		}
	}
	return b.String()
}

// reflow re-renders every block to the current width and pushes the joined
// content into the viewport. When the follow intent is set it snaps to the
// bottom so new content auto-scrolls; otherwise the offset is preserved so
// reading history is not interrupted. follow is tracked in update/scrollToRow
// (user scroll) and addUser (new turn) rather than sampled here, because setSize
// resizes the viewport before reflow runs and an AtBottom() sample would misread.
//
// Width is decided here rather than in setSize so it stays correct as a run
// streams in new lines (which reach reflow via appendDelta/finalizeTurn, not
// setSize): the blocks are first laid out at the full width, and only if that
// overflows the viewport is one column handed back to the scrollbar and the
// blocks re-laid at totalWidth-1. When the content fits, the transcript keeps
// the full width and view() draws no bar.
func (t *transcript) reflow() {
	t.width = t.totalWidth
	t.vp.SetWidth(t.width)
	t.vp.SetContent(t.renderAll())

	// A narrower width never reduces the line count, so if the full-width layout
	// already overflows it still overflows at totalWidth-1: reserve the scrollbar
	// column and re-lay the blocks so the body never sits under the bar.
	if t.totalWidth > 0 && t.vp.TotalLineCount() > t.vp.Height() {
		t.width = t.totalWidth - 1
		t.vp.SetWidth(t.width)
		t.vp.SetContent(t.renderAll())
	}

	if t.follow {
		t.vp.GotoBottom()
	}
}

// renderAll joins every block, rendered to the current content width, into the
// transcript body string. Every block is separated by a blank line so each
// section (prompt, reply, tool card, meta notice, recap) reads as its own
// paragraph rather than running together.
func (t *transcript) renderAll() string {
	var b strings.Builder
	for i := range t.blocks {
		rendered := t.renderBlockCached(i)
		if rendered == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(rendered)
	}
	return b.String()
}

// renderBlockCached renders one block, reusing the cached result when its
// content, width, and streaming state are unchanged. Most transcript blocks are
// immutable once finalized; caching them prevents every streaming delta from
// re-running Markdown and lipgloss rendering over the entire history.
func (t *transcript) renderBlockCached(index int) string {
	blk := &t.blocks[index]
	streaming := index == t.activeAssistant
	// Tool cards and activity blocks mutate through shared pointers, so render
	// them fresh rather than tracking every nested field mutation.
	if blk.role == roleTool || blk.role == roleActivity {
		return t.renderBlock(*blk, streaming)
	}
	if blk.renderedValid && blk.renderedWidth == t.width && blk.renderedStreaming == streaming {
		return blk.rendered
	}
	if blk.altValid && blk.altWidth == t.width && blk.altStreaming == streaming {
		return blk.altRendered
	}
	rendered := t.renderBlock(*blk, streaming)
	if blk.renderedValid {
		blk.altRendered = blk.rendered
		blk.altWidth = blk.renderedWidth
		blk.altStreaming = blk.renderedStreaming
		blk.altValid = true
	}
	blk.rendered = rendered
	blk.renderedWidth = t.width
	blk.renderedStreaming = streaming
	blk.renderedValid = true
	return rendered
}

// renderBlock wraps a block's text to the content width and applies the role's
// theme style and leading section marker. Wrapping happens on the raw text
// (measured in display columns via WrapToWidth) before styling so ANSI escapes
// never confuse the width math and no double-width rune is split. A finalized
// assistant block is rendered as Markdown (fix #3, mirroring the REPL's
// turn-end render); the still-streaming block (streaming==true) stays plain text
// because Markdown can only be laid out once the whole block is known.
func (t transcript) renderBlock(blk transcriptBlock, streaming bool) string {
	if blk.role == roleTool {
		if !t.showTools || blk.card == nil {
			return ""
		}
		return blk.card.render(t.theme, t.width)
	}
	if blk.role == roleActivity && blk.activity != nil {
		return t.renderActivity(blk.activity)
	}
	switch blk.role {
	case roleBanner:
		return blk.text
	case roleUser:
		return t.renderMarked("❯", t.theme.Accent, t.theme.User, blk.text, false)
	case roleSystem:
		icon, iconStyle, bodyStyle := t.systemMarker(blk.text)
		return t.renderMarked(icon, iconStyle, bodyStyle, blk.text, false)
	case roleThought:
		if !t.showThinking {
			return ""
		}
		return t.renderThought(blk)
	default:
		text := blk.displayText()
		if streaming {
			return t.renderMarked("●", t.theme.Success, t.theme.Assistant, text, false)
		}
		return t.renderMarked("●", t.theme.Success, t.theme.Assistant, text, true)
	}
}

func (t transcript) renderActivity(activity *activityBlock) string {
	summary := activitySummary(activity, t.showThinking, t.showTools)
	if summary == "" {
		return ""
	}
	if !activity.expanded {
		return t.renderMarked("✻", t.theme.Spinner, t.theme.System, summary, false)
	}
	parts := []string{t.renderMarked("✻", t.theme.Spinner, t.theme.System, summary, false)}
	if t.showThinking && strings.TrimSpace(activity.thought) != "" {
		parts = append(parts, t.renderMarked(" ", t.theme.Spinner, t.theme.System, activity.thought, false))
	}
	if t.showTools {
		for _, card := range activity.tools {
			parts = append(parts, card.render(t.theme, t.width))
		}
	}
	return strings.Join(parts, "\n\n")
}

func activitySummary(activity *activityBlock, showThinking, showTools bool) string {
	var parts []string
	if showThinking && activity.thought != "" {
		parts = append(parts, "Thought for "+formatThoughtDuration(activity.duration))
	}
	if showTools {
		shells := 0
		other := 0
		for _, card := range activity.tools {
			if isShellTool(card.name) {
				shells++
			} else {
				other++
			}
		}
		if shells > 0 {
			parts = append(parts, fmt.Sprintf("ran %d shell command%s", shells, pluralSuffix(shells)))
		}
		if other > 0 {
			parts = append(parts, fmt.Sprintf("ran %d tool%s", other, pluralSuffix(other)))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, ", ")
}

func formatThoughtDuration(duration time.Duration) string {
	seconds := int(duration.Round(time.Second) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	return fmt.Sprintf("%ds", seconds)
}

func pluralSuffix(count int) string {
	if count == 1 {
		return ""
	}
	return "s"
}

func isShellTool(name string) bool {
	switch strings.ToLower(name) {
	case "bash", "bash_output", "kill_bash", "shell":
		return true
	default:
		return false
	}
}

func (t transcript) renderThought(blk transcriptBlock) string {
	text := strings.TrimSpace(blk.text)
	if !blk.expanded {
		lines := strings.Split(text, "\n")
		text = strings.TrimSpace(lines[0])
		if len(lines) > 1 {
			text += " …"
		}
	}
	return t.renderMarked("✻", t.theme.Spinner, t.theme.System, text, false)
}

// renderMarked renders a section body with a one-column icon gutter: the first
// line starts with the styled icon plus a space, and every continuation line is
// indented by the same width so wrapped text lines up under the body. The body
// is wrapped to the remaining width (never split mid-rune). Too-narrow widths
// drop the gutter rather than clipping content. When markdown is true the body
// is rendered through renderMarkdown first.
func (t transcript) renderMarked(icon string, iconStyle, bodyStyle lipgloss.Style, text string, markdown bool) string {
	prefix := icon + " "
	gutter := ui.Width(prefix)
	if t.width > 0 && t.width <= gutter {
		if markdown {
			return renderMarkdown(text, t.width)
		}
		return bodyStyle.Render(WrapToWidth(text, t.width))
	}
	bodyWidth := t.width - gutter
	if t.width == 0 {
		bodyWidth = 0
	}
	var body string
	if markdown {
		body = renderMarkdown(text, bodyWidth)
	} else {
		body = bodyStyle.Render(WrapToWidth(text, bodyWidth))
	}
	if body == "" {
		return iconStyle.Render(icon)
	}
	lines := strings.Split(body, "\n")
	var b strings.Builder
	b.WriteString(iconStyle.Render(icon))
	b.WriteByte(' ')
	b.WriteString(lines[0])
	cont := strings.Repeat(" ", gutter)
	for _, line := range lines[1:] {
		b.WriteByte('\n')
		b.WriteString(cont)
		b.WriteString(line)
	}
	return b.String()
}

// systemMarker classifies a system / meta notice into a leading glyph and its
// icon/body styles. Small icons let status, recap, session, compaction, and
// error sections read as distinct paragraphs at a glance (mirroring Claude
// Code's ※ recap / ✻ finished / ● reply markers).
func (t transcript) systemMarker(text string) (string, lipgloss.Style, lipgloss.Style) {
	lower := strings.ToLower(strings.TrimSpace(text))
	switch {
	case strings.HasPrefix(lower, "error:"),
		strings.HasPrefix(lower, "run ended:"),
		strings.HasPrefix(lower, "cannot "),
		strings.Contains(lower, "failed:"):
		return "✗", t.theme.Error, t.theme.Error
	case strings.HasPrefix(lower, "recap:"),
		strings.HasPrefix(lower, "note:"):
		return "※", t.theme.Warn, t.theme.System
	case strings.HasPrefix(lower, "finished in "):
		return "✻", t.theme.Spinner, t.theme.System
	case strings.HasPrefix(lower, "(interrupting"):
		return "■", t.theme.Warn, t.theme.System
	case strings.HasPrefix(lower, "resumed session"):
		return "⟳", t.theme.Accent, t.theme.System
	case strings.HasPrefix(lower, "renamed session"):
		return "✎", t.theme.Accent, t.theme.System
	case strings.HasPrefix(lower, "branched session"),
		strings.HasPrefix(lower, "forked session"),
		strings.HasPrefix(lower, "cloned session"):
		return "↳", t.theme.Accent, t.theme.System
	case strings.HasPrefix(lower, "cleared:"):
		return "◇", t.theme.Accent, t.theme.System
	case strings.HasPrefix(lower, "imported "):
		return "⇣", t.theme.Accent, t.theme.System
	case strings.HasPrefix(lower, "context rebuilt"),
		strings.HasPrefix(lower, "(context compacted)"),
		strings.HasPrefix(lower, "nothing to rebuild"):
		return "↻", t.theme.Accent, t.theme.System
	default:
		return "›", t.theme.System, t.theme.System
	}
}
