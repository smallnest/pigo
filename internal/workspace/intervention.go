package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"unicode/utf8"
)

// InterventionSet reconstructs arbitrary subsets from the original bytes,
// never by repeatedly applying reverse patches to a mutated tree.
type InterventionSet struct {
	groups []ChangeHunk
	files  []interventionFile
}

type interventionFile struct {
	change     FileChange
	old, new   []int
	first, end int
}

func (s *InterventionSet) Groups() []ChangeHunk { return slices.Clone(s.groups) }

func lineOffsets(b []byte) []int {
	offsets := []int{0}
	for i, c := range b {
		if c == '\n' {
			offsets = append(offsets, i+1)
		}
	}
	if offsets[len(offsets)-1] != len(b) {
		offsets = append(offsets, len(b))
	}
	return offsets
}

func sourceHunks(ctx context.Context, dir string, ch FileChange) ([]ChangeHunk, error) {
	for name, src := range map[string][]byte{"before": ch.BeforeBytes, "after": ch.AfterBytes} {
		if err := os.WriteFile(filepath.Join(dir, name), src, 0600); err != nil {
			return nil, err
		}
	}
	cmd := exec.CommandContext(ctx, "git", "diff", "--no-index", "--no-color", "--no-ext-diff", "--no-textconv", "--src-prefix=a/", "--dst-prefix=b/", "--unified=0", "--inter-hunk-context=0", "--", "before", "after")
	cmd.Dir = dir
	raw, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return nil, fmt.Errorf("expected a text diff for %q: %v", ch.Path, err)
	}
	hunks, more, err := parseHunks(bytes.NewReader(raw), 512)
	if err != nil || more || len(hunks) == 0 {
		return nil, fmt.Errorf("unsupported or oversized diff for %q, try file granularity", ch.Path)
	}
	for i := range hunks {
		hunks[i].Path = ch.Path
	}
	return hunks, nil
}

func NewInterventionSet(ctx context.Context, changes []FileChange, granularity string) (*InterventionSet, error) {
	if granularity != "file" && granularity != "hunk" && granularity != "line" {
		return nil, fmt.Errorf("expected file, hunk or line granularity")
	}
	dir, err := os.MkdirTemp("", "pigo-interventions-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	set := &InterventionSet{}
	for _, ch := range changes {
		if ch.Kind != ChangeAdd && ch.Kind != ChangeModify {
			return nil, fmt.Errorf("unsupported change %q", ch.Path)
		}
		for _, data := range [][]byte{ch.BeforeBytes, ch.AfterBytes} {
			if len(data) > 512<<10 || bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
				return nil, fmt.Errorf("expected UTF-8 source up to 512 KiB: %q", ch.Path)
			}
		}
		if ch.Kind == ChangeModify && bytes.Equal(ch.BeforeBytes, ch.AfterBytes) {
			continue
		}
		f := interventionFile{change: ch, old: lineOffsets(ch.BeforeBytes), new: lineOffsets(ch.AfterBytes), first: len(set.groups)}
		if granularity == "file" || ch.Kind == ChangeAdd {
			set.groups = append(set.groups, ChangeHunk{ch.Path, min(1, len(f.old)-1), len(f.old) - 1, min(1, len(f.new)-1), len(f.new) - 1})
		} else {
			hunks, err := sourceHunks(ctx, dir, ch)
			if err != nil {
				return nil, err
			}
			for _, h := range hunks {
				// An unequal replacement has no reliable line-to-line correspondence.
				if granularity != "line" || h.OldLines*h.NewLines != 0 && h.OldLines != h.NewLines {
					set.groups = append(set.groups, h)
					continue
				}
				if len(set.groups)+max(h.OldLines, h.NewLines) > 512 {
					return nil, fmt.Errorf("more than 512 groups, try hunk or file granularity")
				}
				for i := range max(h.OldLines, h.NewLines) {
					a, b := min(h.OldLines, 1), min(h.NewLines, 1)
					set.groups = append(set.groups, ChangeHunk{h.Path, h.OldStart + i*a, a, h.NewStart + i*b, b})
				}
			}
		}
		f.end = len(set.groups)
		if f.end > 512 {
			return nil, fmt.Errorf("more than 512 groups, try file granularity")
		}
		set.files = append(set.files, f)
	}
	if len(set.groups) == 0 {
		return nil, fmt.Errorf("no implementation changes to analyze")
	}
	// Validate the coordinate system, including insertions at offset 0, CRLF
	// and files without a final newline, before running any project code.
	for _, f := range set.files {
		data, err := set.rebuild(f, nil)
		if err != nil || !bytes.Equal(data, f.change.AfterBytes) {
			return nil, fmt.Errorf("diff cannot reconstruct %q", f.change.Path)
		}
	}
	return set, nil
}

func (s *InterventionSet) rebuild(f interventionFile, keep []bool) ([]byte, error) {
	var out bytes.Buffer
	pos := 0
	for i := f.first; i < f.end; i++ {
		if keep != nil && !keep[i] {
			continue
		}
		h := s.groups[i]
		a, b := h.OldStart-min(1, h.OldLines), h.NewStart-min(1, h.NewLines)
		if a < 0 || b < 0 || a+h.OldLines >= len(f.old) || b+h.NewLines >= len(f.new) || f.old[a] < pos {
			return nil, fmt.Errorf("invalid diff coordinates for %q", h.Path)
		}
		out.Write(f.change.BeforeBytes[pos:f.old[a]])
		out.Write(f.change.AfterBytes[f.new[b]:f.new[b+h.NewLines]])
		pos = f.old[a+h.OldLines]
	}
	out.Write(f.change.BeforeBytes[pos:])
	return out.Bytes(), nil
}

// Subset takes one-based group IDs as displayed in the evidence report.
func (s *InterventionSet) Subset(base *Baseline, ids []int) (*Baseline, error) {
	keep := make([]bool, len(s.groups))
	for _, id := range ids {
		if id < 1 || id > len(keep) || keep[id-1] {
			return nil, fmt.Errorf("invalid group %d", id)
		}
		keep[id-1] = true
	}
	var changes []FileChange
	for _, f := range s.files {
		if !slices.Contains(keep[f.first:f.end], true) {
			continue
		}
		ch := f.change
		data, err := s.rebuild(f, keep)
		if err != nil {
			return nil, err
		}
		if ch.Kind == ChangeModify && bytes.Equal(ch.BeforeBytes, data) {
			continue
		}
		ch.AfterBytes = data
		changes = append(changes, ch)
	}
	return base.WithFiles(changes)
}
