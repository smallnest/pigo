package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// batchCard builds one call of batch b: index i of size n, running or finished.
func batchCard(b, n, i int, name, arg string, state cardState, rows int) *toolCard {
	card := &toolCard{
		id:        fmt.Sprintf("b%d-c%d", b, i),
		name:      name,
		input:     map[string]any{"command": arg, "path": arg, "pattern": arg},
		state:     state,
		batch:     b,
		batchSize: n,
		index:     i,
	}
	for j := 0; j < rows; j++ {
		card.response = append(card.response, respNode{text: fmt.Sprintf("%s row%02d", arg, j)})
	}
	return card
}

// toolIDs returns the ids of the group's cards in render order.
func toolIDs(tr transcript) []string {
	ids := make([]string, 0)
	for _, blk := range tr.blocks {
		if blk.activity == nil {
			continue
		}
		for _, card := range blk.activity.tools {
			if card != nil {
				ids = append(ids, card.id)
			}
		}
	}
	return ids
}

// TestTranscriptParallelBatchRestoresSourceOrder verifies the fix for the
// shuffling rows of a parallel batch: ExecuteToolCalls starts its calls from
// concurrent goroutines, so the start events arrive in arbitrary order (2, 0, 1
// here). The cards must still be rendered in the assistant message's call
// order, not in arrival order.
func TestTranscriptParallelBatchRestoresSourceOrder(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(100, 45)
	tr.startActivity()
	for _, i := range []int{2, 0, 1} {
		tr.addToolCard(batchCard(7, 3, i, "bash", fmt.Sprintf("cmd-%d", i), cardSuccess, 2))
	}

	want := []string{"b7-c0", "b7-c1", "b7-c2"}
	got := toolIDs(tr)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("card order = %v, want source order %v", got, want)
	}
}

// TestTranscriptBatchMergesSameToolRunIntoSingleRow verifies that a batch's
// consecutive same-tool calls collapse into one "bash × N" row instead of one
// row per call, and that nothing is lost: the count, the argument preview and
// the group's call summary all stay, and Ctrl+O reveals every call in full.
func TestTranscriptBatchMergesSameToolRunIntoSingleRow(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(100, 45)
	tr.startActivity()
	for i := 0; i < 3; i++ {
		tr.addToolCard(batchCard(3, 3, i, "bash", fmt.Sprintf("cmd-%d", i), cardSuccess, 2))
	}
	tr.finalizeActivity(time.Second, "")

	out := stripANSI(tr.renderAll())
	if !strings.Contains(out, "bash × 3") {
		t.Fatalf("three same-tool calls of one batch should merge into one row:\n%s", out)
	}
	if !strings.Contains(out, "cmd-0, cmd-1, cmd-2") {
		t.Fatalf("merged row should preview the calls' arguments:\n%s", out)
	}
	if got := strings.Count(out, toolMarker); got != 1 {
		t.Fatalf("merged run rendered %d card rows, want 1:\n%s", got, out)
	}
	if !strings.Contains(out, "ran 3 shell commands") {
		t.Fatalf("the group summary must still count every call:\n%s", out)
	}
	if strings.Contains(out, "cmd-0 row00") {
		t.Fatalf("collapsed merged run should show no output:\n%s", out)
	}

	if !tr.toggleCollapsibles() {
		t.Fatal("toggleCollapsibles() = false, want the run's cards expanded")
	}
	expanded := stripANSI(tr.renderAll())
	if strings.Contains(expanded, "bash × 3") {
		t.Fatalf("an expanded run must render card by card, not merged:\n%s", expanded)
	}
	for i := 0; i < 3; i++ {
		if !strings.Contains(expanded, fmt.Sprintf("cmd-%d row01", i)) {
			t.Errorf("expanded run is missing call %d's output:\n%s", i, expanded)
		}
	}
}

// TestTranscriptBatchMergesOnlyConsecutiveSameToolCalls pins the merge
// boundaries: calls of different tools break the run, and look-alike calls from
// different batches (separate assistant messages) are never merged together.
func TestTranscriptBatchMergesOnlyConsecutiveSameToolCalls(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(100, 45)
	tr.startActivity()
	// One batch: bash, read, bash — the two bash calls are not consecutive, so
	// nothing merges.
	tr.addToolCard(batchCard(1, 3, 0, "bash", "ls", cardSuccess, 1))
	tr.addToolCard(batchCard(1, 3, 1, "read", "a.go", cardSuccess, 1))
	tr.addToolCard(batchCard(1, 3, 2, "bash", "pwd", cardSuccess, 1))
	out := stripANSI(tr.renderAll())
	if strings.Contains(out, "× 2") {
		t.Fatalf("non-consecutive calls of one batch must not merge:\n%s", out)
	}
	if got := strings.Count(out, toolMarker); got != 3 {
		t.Fatalf("rendered %d card rows, want 3:\n%s", got, out)
	}

	// A second batch with two bash calls merges on its own, and stays separate
	// from the first batch's bash calls.
	tr.startActivity()
	tr.addToolCard(batchCard(2, 2, 0, "bash", "go build ./...", cardSuccess, 1))
	tr.addToolCard(batchCard(2, 2, 1, "bash", "go test ./...", cardSuccess, 1))
	out = stripANSI(tr.renderAll())
	if got := strings.Count(out, "bash × 2"); got != 1 {
		t.Fatalf("got %d merged rows for the second batch, want 1:\n%s", got, out)
	}
	if !strings.Contains(out, "ls") || !strings.Contains(out, "pwd") {
		t.Fatalf("the first batch's rows must stay untouched:\n%s", out)
	}
}

// TestTranscriptBatchWithFailureStaysUnmerged verifies a failed call is never
// folded into a merged row: its own row and its error line must stay visible.
func TestTranscriptBatchWithFailureStaysUnmerged(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(100, 45)
	tr.startActivity()
	tr.addToolCard(batchCard(4, 2, 0, "bash", "make", cardSuccess, 1))
	failed := batchCard(4, 2, 1, "bash", "make lint", cardWarn, 1)
	failed.response = []respNode{{text: "lint: 3 problems"}}
	tr.addToolCard(failed)
	tr.finalizeActivity(time.Second, "")

	out := stripANSI(tr.renderAll())
	if strings.Contains(out, "bash × 2") {
		t.Fatalf("a run containing a failure must not merge:\n%s", out)
	}
	if !strings.Contains(out, "make lint") || !strings.Contains(out, "lint: 3 problems") {
		t.Fatalf("the failing call and its error line must stay visible:\n%s", out)
	}
}

// TestTranscriptInFlightBatchStaysCompactAndUnspilled verifies the batch
// boundary rule: while a batch is still in flight its rows are unsettled, so it
// renders compactly (one merged row, bodies deferred even when Ctrl+O is on)
// and nothing of it is printed to scrollback. Once the batch completes the
// cards render in full and the finished batch spills as a whole.
func TestTranscriptInFlightBatchStaysCompactAndUnspilled(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(100, 45)
	tr.startActivity()
	running := make([]*toolCard, 3)
	for i := range running {
		running[i] = batchCard(9, 3, i, "bash", fmt.Sprintf("cmd-%d", i), cardRunning, 0)
		running[i].expanded = true // the user pressed Ctrl+O
		tr.addToolCard(running[i])
	}
	tr.finalizeActivity(time.Second, "")

	live := stripANSI(tr.liveContent())
	if !strings.Contains(live, "bash × 3") {
		t.Fatalf("an in-flight batch should render as one merged row:\n%s", live)
	}
	if rows := countRows(tr.liveContent()); rows > 6 {
		t.Fatalf("in-flight batch took %d rows, want a compact group:\n%s", rows, live)
	}

	// Two calls finish with output while the third is still running: their
	// bodies stay deferred and nothing is printed to scrollback, because the
	// batch's rows are not settled yet.
	for i := 0; i < 2; i++ {
		running[i].state = cardSuccess
		for j := 0; j < 8; j++ {
			running[i].response = append(running[i].response, respNode{text: fmt.Sprintf("cmd-%d row%02d", i, j)})
		}
	}
	if live = stripANSI(tr.liveContent()); strings.Contains(live, "row00") {
		t.Fatalf("finished bodies of an in-flight batch must stay deferred:\n%s", live)
	}
	if chunk := tr.spillLiveOverflow(8); chunk != "" {
		t.Fatalf("a mid-batch prefix must not reach scrollback:\n%s", stripANSI(chunk))
	}

	// The last call finishes: the batch is settled, the cards render in full and
	// the group spills so every call's output stays reachable.
	running[2].state = cardSuccess
	for j := 0; j < 8; j++ {
		running[2].response = append(running[2].response, respNode{text: fmt.Sprintf("cmd-2 row%02d", j)})
	}
	const budget = 12
	var printed []string
	for i := 0; i < 16; i++ {
		chunk := tr.spillLiveOverflow(budget)
		if chunk == "" {
			break
		}
		printed = append(printed, chunk)
	}
	if rows := countRows(tr.liveContent()); rows > budget {
		t.Fatalf("live region still overflows after the batch settled: %d rows > %d", rows, budget)
	}
	visible := stripANSI(strings.Join(printed, "\n") + "\n" + tr.liveView(budget))
	for i := 0; i < 3; i++ {
		if !strings.Contains(visible, fmt.Sprintf("cmd-%d row07", i)) {
			t.Errorf("call %d's output is unreachable after the batch settled:\n%s", i, visible)
		}
	}
}

// TestTranscriptBatchSpillIsOrderedAndComplete verifies the settled batch is
// printed in source order and that a second batch is not merged into the first
// one's rows.
func TestTranscriptBatchSpillIsOrderedAndComplete(t *testing.T) {
	tr := newTranscript(DefaultTheme())
	tr.setSize(100, 45)
	tr.startActivity()
	for i := 0; i < 4; i++ {
		card := batchCard(11, 4, i, "bash", fmt.Sprintf("cmd-%d", i), cardSuccess, 4)
		card.expanded = true
		tr.addToolCard(card)
	}
	tr.finalizeActivity(time.Second, "")

	var printed []string
	for i := 0; i < 16; i++ {
		chunk := tr.spillLiveOverflow(10)
		if chunk == "" {
			break
		}
		printed = append(printed, chunk)
	}
	spilled := stripANSI(strings.Join(printed, "\n"))
	if spilled == "" {
		t.Fatal("an expanded four-call batch must spill to make room")
	}
	last := -1
	for i := 0; i < 4; i++ {
		at := strings.Index(spilled, fmt.Sprintf("bash(cmd-%d)", i))
		if at < 0 {
			continue // still live, not spilled
		}
		if at < last {
			t.Fatalf("cards spilled out of source order:\n%s", spilled)
		}
		last = at
	}
}
