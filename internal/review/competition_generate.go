package review

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smallnest/pigo/internal/workspace"
)

type implementationSource struct {
	Path     string `json:"path"`
	Content  string `json:"content"`
	repoPath string
}

func (j *competitionJudge) allowed(path string) bool {
	if !localPattern(path) || filepath.ToSlash(filepath.Clean(path)) != path || strings.IndexFunc(path, unicode.IsControl) >= 0 || !utf8.ValidString(path) {
		return false
	}
	lower := strings.ToLower(path)
	if strings.Contains("/"+lower, "/.") || excludedCache(lower) || runnerChanged(path, j.plan.Criteria) || isTestPath(lower) || testSource(lower) {
		return false
	}
	name := filepath.Base(lower)
	if strings.Contains(name, ".config.") || strings.HasPrefix(name, "test") && strings.HasSuffix(name, ".py") || strings.HasPrefix(name, "test.") {
		return false
	}
	switch name {
	case "setup.py", "build.rs", "sitecustomize.py", "usercustomize.py", "tests.py", "jest.setup.js":
		return false
	}
	switch filepath.Ext(lower) {
	case ".go", ".py", ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts", ".java", ".kt", ".scala", ".rs", ".c", ".h", ".hpp", ".cc", ".cpp", ".cs", ".swift", ".rb", ".php", ".lua", ".dart", ".zig", ".vue", ".svelte":
		return true
	}
	return false
}

func (j *competitionJudge) sources(ctx context.Context, files []string, read bool) ([]implementationSource, error) {
	if len(files) > 16 {
		return nil, fmt.Errorf("at most 16 source files")
	}
	var sources []implementationSource
	seen := map[string]bool{}
	remaining := 64 << 10
	for _, path := range files {
		if seen[path] || !j.allowed(path) {
			return nil, fmt.Errorf("invalid, protected or duplicate implementation path %q", path)
		}
		seen[path] = true
		if !read {
			continue
		}
		full := filepath.ToSlash(filepath.Join(j.scope, path))
		data, err := workspace.CommittedSource(ctx, j.base, full, remaining)
		if err != nil {
			return nil, err
		}
		if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) || sensitiveReviewText.Match(data) {
			return nil, fmt.Errorf("refusing binary or potentially sensitive source %q", path)
		}
		sources = append(sources, implementationSource{path, string(data), full})
		remaining -= len(data)
	}
	return sources, nil
}

var implementationStrategies = []string{"minimal local fix", "alternative algorithm", "simplify control flow", "explicit edge cases"}

func (c *Competitor) generate(ctx context.Context, base *workspace.Baseline, m Implementer, index int, task string, sources []implementationSource, limit int) *workspace.Baseline {
	c.Connection, c.Strategy = m.Connection, implementationStrategies[index]
	request, _ := json.Marshal(map[string]any{"task": task, "strategy": c.Strategy, "files": sources})
	if ctx.Err() != nil {
		c.Reason = "generation budget expired"
		return nil
	}
	answer, err := m.Generate(ctx, string(request), limit)
	c.Model, c.OutputTokens = answer.Model, answer.OutputTokens
	switch {
	case ctx.Err() != nil:
		c.Reason = "generation budget expired"
	case err != nil:
		c.Reason = "generation failed (check named connection and provider)"
	case answer.OutputTokens > limit || len(answer.Text) > 256<<10:
		c.Reason = "generation exceeded output budget"
	default:
		snap, err := applyEdits(base, sources, answer.Text)
		if err == nil {
			return snap
		}
		c.Reason = err.Error()
	}
	return nil
}

// Only indices into explicitly shared files can be edited. An edit must
// identify a single match, including after any preceding edit to that file.
func applyEdits(base *workspace.Baseline, sources []implementationSource, text string) (*workspace.Baseline, error) {
	var proposal struct {
		Edits []struct {
			File *int    `json:"file"`
			Old  string  `json:"old"`
			New  *string `json:"new"`
		} `json:"edits"`
	}
	if decodeBehavior(strings.NewReader(text), &proposal, true) != nil || len(proposal.Edits) == 0 || len(proposal.Edits) > 32 {
		return nil, fmt.Errorf("expected 1–32 JSON edits")
	}
	contents := make([]string, len(sources))
	for i, f := range sources {
		contents[i] = f.Content
	}
	for _, edit := range proposal.Edits {
		if edit.File == nil || *edit.File < 0 || *edit.File >= len(sources) || edit.Old == "" || edit.New == nil || strings.ContainsRune(*edit.New, 0) {
			return nil, fmt.Errorf("invalid edit or file index")
		}
		i := *edit.File
		if at := strings.Index(contents[i], edit.Old); at < 0 || at != strings.LastIndex(contents[i], edit.Old) {
			return nil, fmt.Errorf("edit must match exactly once in file %d", i)
		}
		contents[i] = strings.Replace(contents[i], edit.Old, *edit.New, 1)
	}
	var changes []workspace.FileChange
	for i, f := range sources {
		if contents[i] != f.Content {
			changes = append(changes, workspace.FileChange{Path: f.repoPath, AfterKind: workspace.KindFile, AfterMode: 0644, AfterBytes: []byte(contents[i])})
		}
	}
	if len(changes) == 0 {
		return nil, fmt.Errorf("no implementation changes")
	}
	return base.WithFiles(changes)
}
