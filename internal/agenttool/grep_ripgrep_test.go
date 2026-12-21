package agenttool

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRipgrepArgs(t *testing.T) {
	args := ripgrepArgs("sub", "-needle", "*.go")
	joined := strings.Join(args, "\n")
	for _, want := range []string{
		"--no-config",
		"--json",
		"--hidden",
		"--no-require-git",
		"--glob=*.go",
		"--glob=!.git",
		"--glob=!.git/**",
		"--regexp=-needle",
		"--",
		"sub",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("ripgrep args missing %q: %v", want, args)
		}
	}
	if args[len(args)-2] != "--" || args[len(args)-1] != "sub" {
		t.Errorf("ripgrep args must place the path after --: %v", args)
	}

	rootArgs := ripgrepArgs(".", "needle", "")
	if got := rootArgs[len(rootArgs)-1]; got != "--regexp=needle" {
		t.Errorf("root search path should be omitted, last arg = %q", got)
	}
}

func TestRipgrepGlobCompatible(t *testing.T) {
	for _, glob := range []string{"", "*.go", "*.md"} {
		if !ripgrepGlobCompatible(glob) {
			t.Errorf("ripgrepGlobCompatible(%q) = false, want true", glob)
		}
	}
	for _, glob := range []string{"!*.go", "sub/*.go", "*.{go,md}"} {
		if ripgrepGlobCompatible(glob) {
			t.Errorf("ripgrepGlobCompatible(%q) = true, want false", glob)
		}
	}
}

func TestParseRipgrepLine(t *testing.T) {
	root := t.TempDir()

	line, ok, err := parseRipgrepLine(root, []byte(`{"type":"match","data":{"path":{"text":"sub/main.go"},"lines":{"text":"hello\n"},"line_number":12}}`))
	if err != nil || !ok || line != "sub/main.go:12:hello" {
		t.Fatalf("parse text match = (%q, %v, %v)", line, ok, err)
	}

	rawPath := base64.StdEncoding.EncodeToString([]byte("sub/raw.go"))
	rawLine := base64.StdEncoding.EncodeToString([]byte("raw\r\n"))
	raw := `{"type":"match","data":{"path":{"bytes":"` + rawPath + `"},"lines":{"bytes":"` + rawLine + `"},"line_number":3}}`
	line, ok, err = parseRipgrepLine(root, []byte(raw))
	if err != nil || !ok || line != "sub/raw.go:3:raw" {
		t.Fatalf("parse bytes match = (%q, %v, %v)", line, ok, err)
	}

	absPath := filepath.Join(root, "sub", "main.go")
	line, ok, err = parseRipgrepLine(root, []byte(`{"type":"match","data":{"path":{"text":`+quoteJSON(absPath)+`},"lines":{"text":"x"},"line_number":1}}`))
	if err != nil || !ok || line != "sub/main.go:1:x" {
		t.Fatalf("parse absolute match = (%q, %v, %v)", line, ok, err)
	}

	if _, ok, err := parseRipgrepLine(root, []byte(`{"type":"match","data":{"path":{"text":"../secret.go"},"lines":{"text":"x"},"line_number":1}}`)); err != nil || ok {
		t.Fatalf("path traversal accepted: ok=%v err=%v", ok, err)
	}
	if _, ok, err := parseRipgrepLine(root, []byte(`{"type":"begin","data":{"path":{"text":"main.go"}}}`)); err != nil || ok {
		t.Fatalf("non-match message parsed as match: ok=%v err=%v", ok, err)
	}
	if _, _, err := parseRipgrepLine(root, []byte(`not json`)); err == nil {
		t.Fatal("malformed ripgrep output should return an error")
	}
}

func TestGrepFallsBackWithoutRipgrep(t *testing.T) {
	dir := seedTree(t)
	t.Setenv("PATH", t.TempDir())

	res := runSearch(t, &GrepTool{Root: dir}, map[string]any{"pattern": "hello"})
	txt := resultText(res)
	if !strings.Contains(txt, "main.go") || !strings.Contains(txt, "util.go") {
		t.Fatalf("Go fallback missed matches: %q", txt)
	}
	if strings.Contains(txt, "build/generated.go") {
		t.Fatalf("Go fallback included ignored path: %q", txt)
	}
}

func TestGrepPrefersRipgrep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake rg shell script is POSIX-only")
	}
	dir := seedTree(t)
	binDir := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' '{"type":"match","data":{"path":{"text":"main.go"},"lines":{"text":"from-rg\n"},"line_number":1}}'
exit 0
`
	if err := os.WriteFile(filepath.Join(binDir, "rg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	res := runSearch(t, &GrepTool{Root: dir}, map[string]any{"pattern": "hello"})
	txt := resultText(res)
	if !strings.Contains(txt, "main.go:1:from-rg") {
		t.Fatalf("ripgrep output was not used: %q", txt)
	}
}

func TestGrepPassesSafeRipgrepArgs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake rg shell script is POSIX-only")
	}
	dir := seedTree(t)
	binDir := t.TempDir()
	logPath := filepath.Join(binDir, "args.log")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$RG_ARGS_LOG"
exit 2
`
	if err := os.WriteFile(filepath.Join(binDir, "rg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("RG_ARGS_LOG", logPath)

	res := runSearch(t, &GrepTool{Root: dir}, map[string]any{"pattern": "--danger", "glob": "*.go"})
	if !strings.Contains(resultText(res), "0 match(es)") {
		t.Fatalf("unexpected fallback result: %q", resultText(res))
	}
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("fake rg did not run: %v", err)
	}
	joined := string(logged)
	for _, want := range []string{"--no-config", "--hidden", "--no-require-git", "--json", "--glob=*.go", "--glob=!.git", "--glob=!.git/**", "--regexp=--danger"} {
		if !strings.Contains(joined, want) {
			t.Errorf("rg args missing %q: %q", want, joined)
		}
	}
}

func TestGrepFallsBackWhenRipgrepFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake rg shell script is POSIX-only")
	}
	dir := seedTree(t)
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "rg"), []byte("#!/bin/sh\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	res := runSearch(t, &GrepTool{Root: dir}, map[string]any{"pattern": "hello"})
	txt := resultText(res)
	if !strings.Contains(txt, "main.go") || !strings.Contains(txt, "util.go") {
		t.Fatalf("failed rg did not fall back to Go search: %q", txt)
	}
}

func TestGrepRipgrepTruncatesAtLimit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake rg shell script is POSIX-only")
	}
	dir := seedTree(t)
	binDir := t.TempDir()
	script := `#!/bin/sh
i=1
while [ "$i" -le 1005 ]; do
  printf '{"type":"match","data":{"path":{"text":"main.go"},"lines":{"text":"hit\\n"},"line_number":%d}}\n' "$i"
  i=$((i+1))
done
exit 0
`
	if err := os.WriteFile(filepath.Join(binDir, "rg"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	res := runSearch(t, &GrepTool{Root: dir}, map[string]any{"pattern": "hit"})
	txt := resultText(res)
	if !strings.Contains(txt, "[truncated at 1000 matches]") {
		t.Fatalf("expected truncation marker, got %q", txt)
	}
	details, ok := res.Details.(map[string]any)
	if !ok || details["matches"] != 1000 {
		t.Fatalf("details = %#v, want matches=1000", res.Details)
	}
}

func quoteJSON(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}
