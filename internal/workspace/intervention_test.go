package workspace

import (
	"slices"
	"testing"
)

func TestInterventionRebuild(t *testing.T) {
	for _, tc := range []struct {
		name, old, new, partial string
		keep                    []int
		count                   int
	}{
		{"insert at zero", "val\n", "a\nb\nval\n", "b\nval\n", []int{2}, 2},
		{"delete", "a\nb\nc\n", "c\n", "b\nc\n", []int{1}, 2},
		{"mixed", "a\r\nb\r\nc", "x\r\nb\r\ny", "a\r\nb\r\ny", []int{2}, 2},
		{"final newline", "a\nb", "a\nb\n", "a\nb\n", []int{1}, 1},
		{"adjacent", "x=0\ny=1\n", "x=2\ny=3\n", "x=2\ny=1\n", []int{1}, 2},
		{"unequal", "old\n", "new\nmore\n", "new\nmore\n", []int{1}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, err := NewInterventionSet(t.Context(), []FileChange{{Path: "x.py", Kind: ChangeModify, BeforeBytes: []byte(tc.old), AfterBytes: []byte(tc.new), AfterKind: KindFile, AfterMode: 0644}}, "line")
			if err != nil {
				t.Fatal(err)
			}
			if len(set.Groups()) != tc.count {
				t.Fatal(set.Groups())
			}
			b := &Baseline{BaseCommit: "example"}
			snap, err := set.Subset(b, tc.keep)
			if err != nil || string(snap.Files["x.py"].Content) != tc.partial {
				t.Fatal(snap, err)
			}
			if empty, err := set.Subset(b, nil); err != nil || empty != b || len(b.Files) != 0 {
				t.Fatal(empty, err)
			}
			for _, ids := range [][]int{{0}, {1, 1}, {tc.count + 1}} {
				if _, err := set.Subset(b, ids); err == nil {
					t.Fatal(ids)
				}
			}
		})
	}
}

func TestInterventionAddedFileAtomic(t *testing.T) {
	set, err := NewInterventionSet(t.Context(), []FileChange{{Path: "new.go", Kind: ChangeAdd, AfterBytes: []byte("package main\nfunc main(){}\n"), AfterMode: 0644, AfterKind: KindFile}}, "line")
	if err != nil || !slices.Equal(set.Groups(), []ChangeHunk{{"new.go", 0, 0, 1, 2}}) {
		t.Fatal(set, err)
	}
}
