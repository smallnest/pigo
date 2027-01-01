package review

import (
	"context"
	"path/filepath"
	"time"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// VerifyOptions is for a trusted, standalone invocation with no model session.
// ApproveConfig authorizes the configuration only for this run.
type VerifyOptions struct {
	Reviewer                            Reviewer
	Requirements                        []string
	Regression                          bool
	Cwd, Base                           string
	Deep, ApproveConfig, RememberConfig bool
	Timeout                             time.Duration
}

// VerifyWorkspace uses the same planner and evidence rules as /verify. With
// --base, select paths relative to that exact commit, including local edits.
func VerifyWorkspace(ctx context.Context, opts VerifyOptions) *GateOutcome {
	t := &task{standalone: &opts, title: "Workspace", paths: map[string]bool{}}
	g := NewDeliveryGate(GateConfig{Cwd: opts.Cwd, Timeout: opts.Timeout})
	ctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()
	ref := opts.Base
	if ref == "" {
		ref = "HEAD"
	} else {
		t.title += " relative to " + ref
	}
	base, err := workspace.CommitBaseline(ctx, opts.Cwd, ref)
	if err != nil {
		return unknown(t, err.Error())
	}
	t.base = base
	for _, line := range opts.Requirements {
		t.contract.addLine(line, "cli", "", opts.Regression)
	}
	if opts.Regression && !t.contract.needsReplay() {
		t.contract.inferRepair()
	}
	cfg, err := loadChecks(opts.Cwd)
	if err != nil {
		return unknown(t, err.Error())
	}
	t.contract.freeze(base.ID, t.title, cfg)
	mode := "standard"
	if opts.Deep {
		mode = "thorough"
	}
	r := g.evaluate(ctx, t, mode, false, opts.Reviewer)
	if r == nil {
		return noChecks(t, "no applicable checks for selected paths")
	}
	return r
}

func noChecks(t *task, reason string) *GateOutcome {
	r := unknown(t, reason)
	r.ExecutionError = false
	return r
}

// For a clean checkout select project manifests, not every source file:
// a go.mod implies ./..., while an unconfigured source tree can still use
// Node or Python's standard test runner.
func workspaceProjects(ctx context.Context, cwd, scope string) (map[project][]string, error) {
	paths, err := workspace.ProjectFiles(ctx, cwd)
	if err != nil {
		return nil, err
	}
	var selected []string
	for _, p := range paths {
		switch filepath.Base(p) {
		case "go.mod", "Cargo.toml", "package.json", "pom.xml", "build.gradle", "build.gradle.kts", "pyproject.toml", "setup.py", "requirements.txt", "pytest.ini", "setup.cfg", "Pipfile", "Makefile", "GNUmakefile", "makefile":
			selected = append(selected, p)
		default:
			if isTestPath(p) && (sourceKind(p) == "python" || sourceKind(p) == "node") {
				selected = append(selected, p)
			}
		}
	}
	groups := projects(cwd, selected)
	// A scoped Go package may inherit its module from a parent directory.
	// Only search up to this Git tree's root and run ./... within the scope.
	if scope != "." && !exists(cwd, "go.mod") {
		for _, name := range paths {
			if filepath.Ext(name) != ".go" || locate(cwd, name).kind == "go" {
				continue
			}
			for dir, rel := cwd, scope; rel != "."; rel = filepath.Dir(rel) {
				dir = filepath.Dir(dir)
				if exists(dir, "go.mod") {
					groups[project{"go", "."}] = []string{"go.mod"}
					break
				}
			}
			break
		}
	}
	return groups, nil
}

func newOutcome(t *task) *GateOutcome {
	r := &GateOutcome{Version: 1, task: t, ContractID: t.contract.id, Checks: []verification.Evidence{}}
	if t.base != nil {
		r.BaseCommit = t.base.BaseCommit
	}
	return r
}
