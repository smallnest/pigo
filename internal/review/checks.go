package review

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/smallnest/pigo/internal/trust"
	"github.com/smallnest/pigo/internal/verification"
)

const checksPath = ".pigo/verify.toml"

type projectChecks struct {
	Version int
	Checks  []projectCheck
	digest  string
}

type projectCheck struct {
	Name           string
	Dir            string
	Command        []string
	Report         string
	Paths          []string
	Deep           bool
	TimeoutSeconds int `toml:"timeout_seconds"`
	Requirements   []string
}

func loadChecks(cwd string) (*projectChecks, error) {
	file := filepath.Join(cwd, checksPath)
	st, err := os.Lstat(file)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return nil, fmt.Errorf("%s must be a regular file up to 1 MiB", checksPath)
	}
	if err := validateWorkDir(cwd, filepath.Dir(file)); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	cfg := &projectChecks{digest: fmt.Sprintf("%x", sha256.Sum256(data))}
	md, err := toml.Decode(string(data), cfg)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", checksPath, err)
	}
	if keys := md.Undecoded(); len(keys) > 0 {
		return nil, fmt.Errorf("%s: unknown key %s", checksPath, keys[0])
	}
	if cfg.Version != 1 || len(cfg.Checks) == 0 {
		return nil, fmt.Errorf("%s requires version = 1 and [[checks]]", checksPath)
	}
	names := map[string]bool{}
	for i := range cfg.Checks {
		c := &cfg.Checks[i]
		c.Name = strings.TrimSpace(c.Name)
		if c.Name == "" || strings.ContainsAny(c.Name, "\r\n/\x00") || names[c.Name] {
			return nil, fmt.Errorf("%s: invalid or duplicate name at check %d", checksPath, i+1)
		}
		names[c.Name] = true
		for _, item := range c.Requirements {
			if strings.TrimSpace(item) == "" {
				return nil, fmt.Errorf("%s: empty requirement", c.Name)
			}
		}
		if c.Dir == "" {
			c.Dir = "."
		}
		if !localPattern(c.Dir) || strings.ContainsAny(c.Dir, "*?[") {
			return nil, fmt.Errorf("%s: invalid check directory %q", c.Name, c.Dir)
		}
		c.Dir = filepath.Clean(c.Dir)
		if len(c.Command) == 0 || strings.TrimSpace(c.Command[0]) == "" || !filepath.IsLocal(c.Command[0]) || strings.Contains(strings.Join(c.Command, ""), "\x00") {
			return nil, fmt.Errorf("%s: command must be an argv array starting with a tool name or relative executable", c.Name)
		}
		if !slices.Contains([]string{"tap", "json", "junit"}, c.Report) {
			return nil, fmt.Errorf("%s: report must be tap, json or junit", c.Name)
		}
		if c.TimeoutSeconds < 0 || c.TimeoutSeconds > 86400 {
			return nil, fmt.Errorf("%s: invalid timeout_seconds", c.Name)
		}
		for _, pattern := range c.Paths {
			if _, err := path.Match(pattern, ""); err != nil || !localPattern(pattern) || path.Clean(pattern) != pattern {
				return nil, fmt.Errorf("%s: invalid path pattern %q", c.Name, pattern)
			}
		}
	}
	return cfg, nil
}

func localPattern(p string) bool {
	return filepath.IsLocal(p) && !strings.ContainsAny(p, "\\\x00") && !slices.Contains(strings.Split(p, "/"), "..")
}

// A ** component consumes zero or more complete path components. Dynamic
// programming keeps repeated ** patterns from causing exponential backtracking.
func matchesPath(pattern, name string) bool {
	if !strings.Contains(pattern, "**") {
		ok, _ := path.Match(pattern, name)
		return ok
	}
	parts := strings.Split(name, "/")
	match := make([]bool, len(parts)+1)
	match[0] = true
	for _, part := range strings.Split(pattern, "/") {
		if part == "**" {
			for i := range parts {
				match[i+1] = match[i+1] || match[i]
			}
			continue
		}
		for i := len(parts) - 1; i >= 0; i-- {
			ok, _ := path.Match(part, parts[i])
			match[i+1] = match[i] && ok
		}
		match[0] = false
	}
	return match[len(parts)]
}

// Remember only a digest, outside the project. This does not confer trust
// on the directory or authorize a later edit to the command configuration.
func (cfg *projectChecks) authorize(cwd string, once, remember bool) error {
	if once && !remember {
		return nil
	}
	home := trust.DefaultPath()
	if home == "" {
		return fmt.Errorf("no trust directory for %s", checksPath)
	}
	root, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return err
	}
	dir := filepath.Join(filepath.Dir(home), "verify-trust")
	file := filepath.Join(dir, fmt.Sprintf("%x", sha256.Sum256([]byte(root))))
	if remember {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		return os.WriteFile(file, []byte(cfg.digest), 0600)
	}
	if data, err := os.ReadFile(file); err == nil && string(data) == cfg.digest {
		return nil
	}
	return fmt.Errorf("review %s and run pigo verify --trust-config to approve this version", checksPath)
}

// Explicit checks own matching paths. Unmatched changes keep built-in
// discovery. In a full run the project's configuration defines the suite.
func (cfg *projectChecks) selectChecks(paths []string, full, deep bool) (checks []verification.Criterion, labels, remaining []string) {
	if cfg == nil {
		return nil, nil, paths
	}
	covered := map[string]bool{}
	for _, c := range cfg.Checks {
		if c.Deep && !deep {
			continue
		}
		selected := full
		for _, p := range paths {
			if p == checksPath || len(c.Paths) == 0 || slices.ContainsFunc(c.Paths, func(pattern string) bool { return matchesPath(pattern, p) }) {
				selected = true
				covered[p] = true
			}
		}
		if selected {
			id := "project/" + c.Name
			labels = append(labels, id)
			checks = append(checks, verification.Criterion{ID: id, Title: c.Name, Dir: c.Dir, Verifier: "project", Args: c.Command, Report: c.Report, TimeoutSeconds: c.TimeoutSeconds, Required: true})
		}
	}
	if !full {
		for _, p := range paths {
			if !covered[p] {
				remaining = append(remaining, p)
			}
		}
	}
	return checks, labels, remaining
}
