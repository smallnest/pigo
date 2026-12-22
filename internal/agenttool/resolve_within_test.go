package agenttool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
)

// symlinkFixture builds target/a.txt plus a sibling symlink link → target, so
// tests can spell one workspace through two different path forms.
func symlinkFixture(t *testing.T) (target, link string) {
	t.Helper()
	parent := t.TempDir()
	target = filepath.Join(parent, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "a.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	link = filepath.Join(parent, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return target, link
}

// TestResolveWithinSpellingContract pins the guard's containment semantics:
// containment must hold BOTH lexically (the path as spelled, relative to the
// root as spelled) and physically (after symlink resolution), so neither
// "linkdir/../outside" nor a symlink pointing outside can slip through.
// Consequence worth encoding: a path that is physically inside the workspace
// but lexically outside the root's spelling is rejected — e.g. with a
// canonical root of /private/tmp/task, the /tmp/task spelling of the same
// file does not pass. Hosts should hand the model the canonical root
// (WithWorkingDir does this) and relative paths just work.
func TestResolveWithinSpellingContract(t *testing.T) {
	target, link := symlinkFixture(t)
	// inner points at a subdirectory inside the same workspace: reachable
	// through the link, and legal both lexically and physically.
	inner := filepath.Join(target, "inner")
	if err := os.Mkdir(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inner, filepath.Join(target, "innerlink")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if err := os.WriteFile(filepath.Join(inner, "b.txt"), []byte("in"), 0o644); err != nil {
		t.Fatal(err)
	}

	allowed := []struct {
		name string
		root string
		path string
	}{
		{"relative path", link, "a.txt"},
		{"absolute in root's own spelling", link, filepath.Join(link, "a.txt")},
		{"new file in root's own spelling", link, filepath.Join(link, "new.txt")},
		{"relative new file in subdir", link, filepath.Join("sub", "dir", "new.txt")},
		{"via symlink inside the workspace", link, filepath.Join(link, "innerlink", "b.txt")},
	}
	for _, tc := range allowed {
		if _, err := resolveWithin(tc.root, tc.path); err != nil {
			t.Errorf("%s: resolveWithin(%q) = %v, want nil", tc.name, tc.path, err)
		}
	}

	rejected := []struct {
		name string
		root string
		path string
	}{
		// Physically inside, lexically outside the root's spelling: the guard
		// deliberately requires both.
		{"cross-spelling via target", link, filepath.Join(target, "a.txt")},
		{"cross-spelling via link", target, filepath.Join(link, "a.txt")},
	}
	for _, tc := range rejected {
		if _, err := resolveWithin(tc.root, tc.path); err == nil {
			t.Errorf("%s: resolveWithin(%q) = nil, want outside-the-root error", tc.name, tc.path)
		}
	}
}

// TestResolveWithinStillRejectsEscape: the symlink-aware comparison must not
// widen the boundary — lexical traversal and absolute paths outside the root
// stay rejected, and so does a path that only escapes once symlinks resolve.
// The not-yet-created cases matter because WriteTool creates missing parent
// directories: an allowed-but-escaping path would land outside the workspace.
func TestResolveWithinStillRejectsEscape(t *testing.T) {
	target, link := symlinkFixture(t)
	if err := os.Symlink("/etc", filepath.Join(target, "evil")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	// escape points back at the parent directory, which lies outside the
	// workspace root spelled either way (root = link resolves to target).
	escape := filepath.Join(target, "escape")
	if err := os.Symlink(filepath.Dir(target), escape); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	outsideFile := filepath.Join(filepath.Dir(target), "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("out"), 0o644); err != nil {
		t.Fatal(err)
	}

	rejected := map[string]string{
		"absolute path outside":        outsideFile,
		"lexical traversal":            "../../etc/passwd",
		"symlink to /etc, existing":    filepath.Join(link, "evil", "passwd"),
		"escape link, existing target": filepath.Join(escape, "outside.txt"),
		// The not-yet-created escape: only the deepest-existing-ancestor walk
		// catches these; a one-level parent check judges them "inside".
		"escape link, new nested file": filepath.Join(escape, "sub", "new.txt"),
		"escape link, new top file":    filepath.Join(escape, "fresh.txt"),
	}
	for name, p := range rejected {
		if _, err := resolveWithin(link, p); err == nil {
			t.Errorf("%s: resolveWithin(%q) = nil, want outside-the-root error", name, p)
		}
	}
}

// TestWriteToolCannotEscapeThroughSymlink pins the exploit path end to end:
// WriteTool creates missing parent directories, so a guard that only rejects
// already-existing escapes would still land a new file outside the workspace.
func TestWriteToolCannotEscapeThroughSymlink(t *testing.T) {
	target, _ := symlinkFixture(t)
	escape := filepath.Join(target, "escape")
	if err := os.Symlink(filepath.Dir(target), escape); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	tool := &WriteTool{Root: target, Snap: NewFileSnapshotRecorder()}
	args, err := json.Marshal(map[string]string{
		"path":    filepath.Join("escape", "sub", "new.txt"),
		"content": "escaped",
	})
	if err != nil {
		t.Fatal(err)
	}
	res, _ := tool.Execute(context.Background(), "call-1", args, nil)
	if text := agentcore.ContentToText(res.Content); !strings.Contains(text, "outside the workspace root") {
		t.Errorf("write result = %q, want an outside-the-workspace-root rejection", text)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(target), "sub", "new.txt")); !os.IsNotExist(err) {
		t.Errorf("escape landed: file exists outside the workspace")
	}
}
