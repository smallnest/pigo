package agenttool

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

var grepLookPath = exec.LookPath

var errRipgrepGlobUnsupported = errors.New("ripgrep glob syntax differs from the built-in matcher")

type ripgrepMessage struct {
	Type string `json:"type"`
	Data struct {
		Path struct {
			Text  string `json:"text"`
			Bytes []byte `json:"bytes"`
		} `json:"path"`
		Lines struct {
			Text  *string `json:"text"`
			Bytes []byte  `json:"bytes"`
		} `json:"lines"`
		LineNumber int `json:"line_number"`
	} `json:"data"`
}

func runRipgrepGrep(ctx context.Context, root, start, pattern, glob string) ([]string, bool, error) {
	if !ripgrepGlobCompatible(glob) {
		return nil, false, errRipgrepGlobUnsupported
	}
	rgPath, err := grepLookPath("rg")
	if err != nil {
		return nil, false, err
	}
	relStart, err := filepath.Rel(root, start)
	if err != nil {
		return nil, false, err
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(runCtx, rgPath, ripgrepArgs(relStart, pattern, glob)...)
	cmd.Dir = root
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}

	matches := make([]string, 0, 64)
	truncated := false
	var scanErr error
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, scanBufInit), grepScanBufMax)
	for scanner.Scan() {
		line, isMatch, err := parseRipgrepLine(root, scanner.Bytes())
		if err != nil {
			scanErr = err
			cancel()
			break
		}
		if !isMatch {
			continue
		}
		matches = append(matches, line)
		if len(matches) >= searchMaxResults {
			truncated = true
			cancel()
			break
		}
	}
	if scanErr == nil {
		scanErr = scanner.Err()
		if scanErr != nil {
			cancel()
		}
	}
	waitErr := cmd.Wait()
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if truncated {
		return matches, true, nil
	}
	if scanErr != nil {
		return nil, false, scanErr
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitCode() == 1 {
			return matches, false, nil
		}
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return nil, false, fmt.Errorf("rg: %w: %s", waitErr, detail)
		}
		return nil, false, fmt.Errorf("rg: %w", waitErr)
	}
	return matches, false, nil
}

func ripgrepGlobCompatible(glob string) bool {
	if glob == "" {
		return true
	}
	return !strings.HasPrefix(glob, "!") && !strings.ContainsAny(glob, `/\{}`)
}

func ripgrepArgs(relStart, pattern, glob string) []string {
	args := []string{
		"--no-config",
		"--color=never",
		"--json",
		"--hidden",
		"--no-require-git",
	}
	if glob != "" {
		args = append(args, "--glob="+glob)
	}
	// Keep .git excluded even when the caller supplies a broad glob such as *.
	args = append(args, "--glob=!.git", "--glob=!.git/**", "--regexp="+pattern)
	if relStart != "" && relStart != "." {
		args = append(args, "--", relStart)
	}
	return args
}

func parseRipgrepLine(root string, raw []byte) (string, bool, error) {
	var msg ripgrepMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return "", false, err
	}
	if msg.Type != "match" {
		return "", false, nil
	}
	path := msg.Data.Path.Text
	if path == "" {
		path = string(msg.Data.Path.Bytes)
	}
	if path == "" {
		return "", false, nil
	}
	path = filepath.Clean(filepath.FromSlash(path))
	if filepath.IsAbs(path) {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return "", false, nil
		}
		path = rel
	}
	if path == ".." || strings.HasPrefix(path, ".."+string(filepath.Separator)) || filepath.IsAbs(path) {
		return "", false, nil
	}

	line := ""
	if msg.Data.Lines.Text != nil {
		line = *msg.Data.Lines.Text
	} else {
		line = string(msg.Data.Lines.Bytes)
	}
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	return fmt.Sprintf("%s:%d:%s", path, msg.Data.LineNumber, line), true, nil
}
