package dreamcmd

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/smallnest/pigo/internal/dream"
)

func boolPtr(b bool) *bool { return &b }

func TestIsStatusCommandAndHasDryRun(t *testing.T) {
	for _, tc := range []struct {
		line string
		want bool
	}{
		{"/dream status", true},
		{"/dream   STATUS", true},
		{"/dream", false},
		{"/dream --dry-run", false},
		{"/dream status --extra", false},
	} {
		if got := IsStatusCommand(tc.line); got != tc.want {
			t.Errorf("IsStatusCommand(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
	if !HasDryRun("/dream --dry-run") || HasDryRun("/dream --dryrun") {
		t.Fatal("HasDryRun mismatch")
	}
}

func TestRenderStatusBranches(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	t.Run("never run with model override", func(t *testing.T) {
		var buf bytes.Buffer
		cfg := dream.NewConfig(nil, 7, 20).WithModel("fast")
		RenderStatus(&buf, t.TempDir(), cfg, now)
		out := buf.String()
		for _, want := range []string{"dream:", "enabled (every 7 days, recent_sessions=20)", "model:", "fast", "running:", "no", "never (run /dream manually to initialize)", "manual first run required"} {
			if !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("disabled", func(t *testing.T) {
		var buf bytes.Buffer
		cfg := dream.NewConfig(boolPtr(false), 14, 10)
		RenderStatus(&buf, t.TempDir(), cfg, now)
		out := buf.String()
		for _, want := range []string{"disabled", "inherit (main session)"} {
			if !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("due now with last report and notes", func(t *testing.T) {
		root := t.TempDir()
		rep := dream.Report{
			Merged:       2,
			Deduped:      1,
			PathsCleaned: 3,
			Pruned:       1,
			Distilled:    4,
			BytesBefore:  2048,
			BytesAfter:   1024,
			FilesBefore:  10,
			FilesAfter:   7,
			Notes:        []string{"pruned obsolete.md: superseded"},
		}
		if err := dream.SaveState(root, dream.State{
			LastRunAt:  now.Add(-8 * 24 * time.Hour),
			LastStatus: "ok",
			LastReport: &rep,
		}); err != nil {
			t.Fatalf("SaveState: %v", err)
		}
		var buf bytes.Buffer
		RenderStatus(&buf, root, dream.NewConfig(nil, 7, 20), now)
		out := buf.String()
		for _, want := range []string{"due now", "(ok)", "merged 2, deduped 1", "pruned obsolete.md: superseded"} {
			if !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("future due and lock held", func(t *testing.T) {
		root := t.TempDir()
		lk, err := dream.AcquireLock(root)
		if err != nil {
			t.Fatalf("AcquireLock: %v", err)
		}
		defer lk.Release()
		if err := dream.SaveState(root, dream.State{
			LastRunAt:  now.Add(-2 * 24 * time.Hour),
			LastStatus: "ok",
		}); err != nil {
			t.Fatalf("SaveState: %v", err)
		}
		var buf bytes.Buffer
		RenderStatus(&buf, root, dream.NewConfig(nil, 7, 20), now)
		out := buf.String()
		for _, want := range []string{"yes (lock held)", "in 5d 0h (2026-12-28)"} {
			if !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		}
	})
}

func TestReportHasChanges(t *testing.T) {
	if ReportHasChanges(dream.Report{}) {
		t.Fatal("zero report should not have changes")
	}
	if !ReportHasChanges(dream.Report{Distilled: 1}) {
		t.Fatal("distilled=1 should count as change")
	}
}

func TestFormatBytes(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0B"},
		{512, "512B"},
		{1024, "1.0KB"},
		{1536, "1.5KB"},
		{1048576, "1.0MB"},
	}
	for _, c := range cases {
		if got := formatBytes(c.in); got != c.want {
			t.Errorf("formatBytes(%d) = %q, want %q", c.in, got, c.want)
		}
	}
}
