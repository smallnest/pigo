package workspace

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// ChangeHunk contains only coordinates. Never retain code or the context
// (often the full function signature) from the Git patch in a report.
type ChangeHunk struct {
	Path     string `json:"path"`
	OldStart int    `json:"old_start"`
	OldLines int    `json:"old_lines"`
	NewStart int    `json:"new_start"`
	NewLines int    `json:"new_lines"`
}

var hunkHeader = regexp.MustCompile(`^@@ -([0-9]+)(?:,([0-9]+))? \+([0-9]+)(?:,([0-9]+))? @@`)

func ChangedHunks(ctx context.Context, base, target *Baseline) ([]ChangeHunk, bool, error) {
	cmd := exec.CommandContext(ctx, "git", "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames", "--src-prefix=a/", "--dst-prefix=b/", "--unified=0", base.BaseCommit, target.BaseCommit, "--")
	cmd.Dir = base.RepoRoot
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err = cmd.Start(); err != nil {
		return nil, false, err
	}
	hunks, more, readErr := parseHunks(pipe, 200)
	if err := cmd.Wait(); err != nil {
		return nil, false, err
	}
	return hunks, more, readErr
}

func parseHunks(in io.Reader, limit int) ([]ChangeHunk, bool, error) {
	reader := bufio.NewReaderSize(in, 32<<10)
	var hunks []ChangeHunk
	var path string
	var more, body, continuation bool
	for {
		line, partial, err := reader.ReadLine()
		if err == io.EOF {
			return hunks, more, nil
		}
		if err != nil {
			return nil, false, err
		}
		skip := continuation
		continuation = partial
		if skip || len(line) == 0 {
			continue
		}
		switch {
		case bytes.HasPrefix(line, []byte("diff --git ")):
			path, body = "", false
		case !body && (bytes.HasPrefix(line, []byte("--- ")) || bytes.HasPrefix(line, []byte("+++ "))):
			name := strings.TrimSuffix(string(line[4:]), "\t")
			if strings.HasPrefix(name, "\"") {
				name, _ = strconv.Unquote(name)
			}
			if strings.HasPrefix(name, "a/") || strings.HasPrefix(name, "b/") {
				path = name[2:]
			}
		case line[0] == '@' && path != "":
			body = true
			m := hunkHeader.FindSubmatch(line)
			if m == nil {
				continue
			}
			if len(hunks) >= limit {
				more = true
				continue
			}
			coord := func(b []byte) int {
				if len(b) == 0 {
					return 1
				}
				n, _ := strconv.Atoi(string(b))
				return n
			}
			hunks = append(hunks, ChangeHunk{path, coord(m[1]), coord(m[2]), coord(m[3]), coord(m[4])})
		}
	}
}
