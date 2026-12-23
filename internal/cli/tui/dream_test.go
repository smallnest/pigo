package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/cli/dreamcmd"
	"github.com/smallnest/pigo/internal/dream"
)

func transcriptText(m Model) string {
	var parts []string
	for _, b := range m.transcript.blocks {
		parts = append(parts, b.text)
	}
	return strings.Join(parts, "\n")
}

func TestTUIDreamManualAndDryRun(t *testing.T) {
	orig := spawnDreamTUI
	t.Cleanup(func() { spawnDreamTUI = orig })

	var gotDryRun bool
	spawnDreamTUI = func(_ context.Context, _ string, dryRun bool) (dreamcmd.SubprocessResult, error) {
		gotDryRun = dryRun
		return dreamcmd.SubprocessResult{
			Report: dream.Report{
				DryRun:      dryRun,
				Merged:      2,
				Deduped:     1,
				BytesBefore: 2048,
				BytesAfter:  1024,
				FilesBefore: 5,
				FilesAfter:  3,
			},
		}, nil
	}

	m := NewModel(Options{Dream: dream.NewConfig(nil, 7, 20)})
	m.dreamMemoryRoot = t.TempDir()

	next, cmd := m.runSlash("/dream")
	m = next.(Model)
	if !m.running || m.dreamCancel == nil {
		t.Fatalf("expected running manual dream with cancel func")
	}
	if gotDryRun {
		t.Fatal("expected dryRun=false for /dream")
	}
	doneMsg := execDreamCmd(t, cmd)
	next, _ = m.Update(doneMsg)
	m = next.(Model)
	if m.running || m.dreamCancel != nil {
		t.Fatalf("expected dream done to clear running/cancel")
	}
	txt := transcriptText(m)
	if !strings.Contains(txt, "dream report") || !strings.Contains(txt, "merged") {
		t.Fatalf("expected full report table, got:\n%s", txt)
	}

	next, cmd = m.runSlash("/dream --dry-run")
	m = next.(Model)
	doneMsg = execDreamCmd(t, cmd)
	if !gotDryRun {
		t.Fatal("expected dryRun=true for /dream --dry-run")
	}
	next, _ = m.Update(doneMsg)
	m = next.(Model)
	if !strings.Contains(transcriptText(m), "DRY-RUN") {
		t.Fatalf("expected DRY-RUN label, got:\n%s", transcriptText(m))
	}
}

func TestTUIDreamErrorAndLockAndStatusAndCancel(t *testing.T) {
	orig := spawnDreamTUI
	t.Cleanup(func() { spawnDreamTUI = orig })

	t.Run("error clears running state", func(t *testing.T) {
		spawnDreamTUI = func(_ context.Context, _ string, _ bool) (dreamcmd.SubprocessResult, error) {
			return dreamcmd.SubprocessResult{}, errors.New("boom")
		}
		m := NewModel(Options{Dream: dream.NewConfig(nil, 7, 20)})
		m.dreamMemoryRoot = t.TempDir()
		next, cmd := m.runSlash("/dream")
		m = next.(Model)
		doneMsg := execDreamCmd(t, cmd)
		next, _ = m.Update(doneMsg)
		m = next.(Model)
		if m.running || m.dreamCancel != nil {
			t.Fatal("expected running/cancel cleared on error")
		}
		if !strings.Contains(transcriptText(m), "dream failed: boom") {
			t.Fatalf("expected error in transcript, got:\n%s", transcriptText(m))
		}
	})

	t.Run("locked skips spawn", func(t *testing.T) {
		root := t.TempDir()
		lk, err := dream.AcquireLock(root)
		if err != nil {
			t.Fatalf("AcquireLock: %v", err)
		}
		defer lk.Release()
		spawned := false
		spawnDreamTUI = func(_ context.Context, _ string, _ bool) (dreamcmd.SubprocessResult, error) {
			spawned = true
			return dreamcmd.SubprocessResult{}, nil
		}
		m := NewModel(Options{Dream: dream.NewConfig(nil, 7, 20)})
		m.dreamMemoryRoot = root
		next, _ := m.runSlash("/dream")
		m = next.(Model)
		if spawned {
			t.Fatal("must not spawn when lock is held")
		}
		if !strings.Contains(transcriptText(m), "已有 dream 在运行") {
			t.Fatalf("expected lock notice, got:\n%s", transcriptText(m))
		}
	})

	t.Run("status does not spawn", func(t *testing.T) {
		root := t.TempDir()
		rep := dream.Report{Merged: 1, Notes: []string{"merged duplicate"}}
		if err := dream.SaveState(root, dream.State{
			LastRunAt:  time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
			LastStatus: "ok",
			LastReport: &rep,
		}); err != nil {
			t.Fatalf("SaveState: %v", err)
		}
		spawned := false
		spawnDreamTUI = func(_ context.Context, _ string, _ bool) (dreamcmd.SubprocessResult, error) {
			spawned = true
			return dreamcmd.SubprocessResult{}, nil
		}
		m := NewModel(Options{Dream: dream.NewConfig(nil, 7, 20).WithModel("fast")})
		m.dreamMemoryRoot = root
		next, _ := m.runSlash("/dream status")
		m = next.(Model)
		if spawned {
			t.Fatal("/dream status must not spawn")
		}
		txt := transcriptText(m)
		for _, want := range []string{"dream:", "fast", "(ok)", "merged duplicate"} {
			if !strings.Contains(txt, want) {
				t.Errorf("status missing %q:\n%s", want, txt)
			}
		}
	})

	t.Run("esc cancels manual dream", func(t *testing.T) {
		m := NewModel(Options{Dream: dream.NewConfig(nil, 7, 20)})
		m.running = true
		cancelled := false
		m.dreamCancel = func() { cancelled = true }
		next, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		m = next.(Model)
		if !cancelled {
			t.Fatal("expected Esc to invoke dreamCancel")
		}
		if !strings.Contains(transcriptText(m), "interrupting dream consolidation") {
			t.Fatalf("expected cancel message, got:\n%s", transcriptText(m))
		}
	})
}

func TestTUIBackgroundDreamStartup(t *testing.T) {
	origSpawn := spawnDreamTUI
	origNow := dreamNow
	t.Cleanup(func() {
		spawnDreamTUI = origSpawn
		dreamNow = origNow
	})

	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	dreamNow = func() time.Time { return now }

	disabled := false
	t.Run("disabled or not due returns nil", func(t *testing.T) {
		root := t.TempDir()
		if err := dream.SaveState(root, dream.State{LastRunAt: now.Add(-10 * 24 * time.Hour), LastStatus: "ok"}); err != nil {
			t.Fatal(err)
		}
		m := NewModel(Options{Dream: dream.NewConfig(&disabled, 7, 20)})
		m.dreamMemoryRoot = root
		if m.maybeStartBackgroundDreamCmd() != nil {
			t.Fatal("disabled dream must not start background cmd")
		}
		if err := dream.SaveState(root, dream.State{LastRunAt: now.Add(-2 * 24 * time.Hour), LastStatus: "ok"}); err != nil {
			t.Fatal(err)
		}
		m.opts.Dream = dream.NewConfig(nil, 7, 20)
		if m.maybeStartBackgroundDreamCmd() != nil {
			t.Fatal("not-due dream must not start background cmd")
		}
	})

	t.Run("due emits summary on changes and stays silent on noop or error", func(t *testing.T) {
		root := t.TempDir()
		if err := dream.SaveState(root, dream.State{LastRunAt: now.Add(-10 * 24 * time.Hour), LastStatus: "ok"}); err != nil {
			t.Fatal(err)
		}
		m := NewModel(Options{Dream: dream.NewConfig(nil, 7, 20)})
		m.dreamMemoryRoot = root

		spawnDreamTUI = func(_ context.Context, _ string, dryRun bool) (dreamcmd.SubprocessResult, error) {
			if dryRun {
				t.Fatal("background dream must run with dryRun=false")
			}
			return dreamcmd.SubprocessResult{Report: dream.Report{Merged: 1, FilesBefore: 2, FilesAfter: 1}}, nil
		}
		cmd := m.maybeStartBackgroundDreamCmd()
		if cmd == nil {
			t.Fatal("expected background cmd when due")
		}
		next, _ := m.Update(cmd())
		m = next.(Model)
		if !strings.Contains(transcriptText(m), "dream: merged 1") {
			t.Fatalf("expected one-line background summary, got:\n%s", transcriptText(m))
		}

		before := transcriptText(m)
		next, _ = m.Update(dreamDoneMsg{background: true, report: dream.Report{}})
		m = next.(Model)
		if transcriptText(m) != before {
			t.Fatal("no-op background dream must stay silent")
		}
		next, _ = m.Update(dreamDoneMsg{background: true, err: errors.New("fail")})
		m = next.(Model)
		if transcriptText(m) != before {
			t.Fatal("failed background dream must stay silent")
		}
	})
}

func execDreamCmd(t *testing.T, cmd tea.Cmd) dreamDoneMsg {
	t.Helper()
	if cmd == nil {
		t.Fatal("expected non-nil tea.Cmd")
	}
	msg := cmd()
	if bm, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range bm {
			if sub == nil {
				continue
			}
			if dm, ok := sub().(dreamDoneMsg); ok {
				return dm
			}
		}
		t.Fatal("BatchMsg did not contain dreamDoneMsg")
	}
	dm, ok := msg.(dreamDoneMsg)
	if !ok {
		t.Fatalf("expected dreamDoneMsg, got %T", msg)
	}
	return dm
}
