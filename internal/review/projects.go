package review

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/smallnest/pigo/internal/verification"
)

// Resolve each changed file independently. A repository can contain multiple
// modules of the same language, or a client and server in the same directory.
type project struct{ kind, dir string }

func sourceKind(path string) string {
	switch filepath.Base(path) {
	case "go.mod", "go.sum":
		return "go"
	case "package.json", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "bun.lock", "bun.lockb", "tsconfig.json":
		return "node"
	case "pyproject.toml", "requirements.txt", "requirements-dev.txt", "tox.ini", "setup.cfg", "pytest.ini", "Pipfile", "poetry.lock", "uv.lock":
		return "python"
	case "Cargo.toml", "Cargo.lock":
		return "cargo"
	case "pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts", "gradle.properties":
		return "jvm"
	case "Makefile", "GNUmakefile", "makefile":
		return "make"
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go":
		return "go"
	case ".py", ".pyi":
		return "python"
	case ".js", ".mjs", ".cjs", ".jsx", ".ts", ".tsx", ".mts", ".cts", ".vue", ".svelte", ".css", ".scss", ".html":
		return "node"
	case ".java", ".kt", ".kts", ".groovy", ".scala", ".gradle":
		return "jvm"
	case ".rs":
		return "cargo"
	case ".c", ".cc", ".cpp", ".cxx", ".h", ".hpp", ".cs", ".fs", ".swift", ".m", ".rb", ".php", ".dart", ".ex", ".exs", ".zig", ".lua", ".pl", ".sh", ".bash", ".hs", ".clj", ".sql", ".proto", ".r", ".jl":
		return "source"
	case ".md", ".mdx", ".rst", ".txt", ".png", ".jpg", ".svg", ".gif", ".pdf":
		return ""
	}
	return "other"
}

func exists(root, rel string) bool {
	st, err := os.Lstat(filepath.Join(root, rel))
	return err == nil && st.Mode().IsRegular()
}

func locate(root, rel string) project {
	kind := sourceKind(rel)
	if kind == "" || kind == "other" || !filepath.IsLocal(rel) {
		return project{}
	}
	rel = filepath.Clean(rel)
	asset := kind == "node" && slices.Contains([]string{".html", ".css", ".scss"}, filepath.Ext(rel))
	fallback := ""
	for dir := filepath.Dir(rel); ; dir = filepath.Dir(dir) {
		has := func(name string) bool { return exists(root, filepath.Join(dir, name)) }
		if !asset && fallback == "" && (has("Makefile") || has("GNUmakefile") || has("makefile")) {
			fallback = dir
		}
		switch kind {
		case "go":
			if has("go.mod") {
				return project{kind, dir}
			}
		case "node":
			if has("package.json") {
				return project{kind, dir}
			}
		case "python":
			if has("pyproject.toml") || has("pytest.ini") || has("requirements.txt") || has("requirements-dev.txt") || has("tox.ini") || has("setup.py") || has("setup.cfg") || has("Pipfile") {
				return project{kind, dir}
			}
		case "cargo":
			if has("Cargo.toml") {
				return project{kind, dir}
			}
		case "jvm":
			if has("pom.xml") {
				return project{"maven", dir}
			}
			if has("build.gradle") || has("build.gradle.kts") || has("settings.gradle") || has("settings.gradle.kts") {
				return project{"gradle", dir}
			}
		}
		if dir == "." {
			break
		}
	}
	if fallback != "" {
		return project{"make", fallback}
	}
	// Python's standard library and node:test also work without a manifest.
	if kind == "python" || (kind == "node" && slices.Contains([]string{".js", ".mjs", ".cjs"}, filepath.Ext(rel))) {
		return project{kind, "."}
	}
	if asset {
		return project{}
	}
	return project{"unsupported", filepath.Dir(rel)}
}

func projects(root string, paths []string) map[project][]string {
	groups := make(map[project][]string)
	for _, path := range paths {
		path = filepath.FromSlash(path)
		if !filepath.IsLocal(path) {
			continue
		}
		p := locate(root, path)
		if p.kind == "" {
			continue
		}
		local, _ := filepath.Rel(p.dir, path)
		groups[p] = append(groups[p], filepath.ToSlash(local))
	}
	return groups
}

// Both sides of --diff use the same ordered set of commands, selected once.
func projectPlan(root, mode string, groups map[project][]string) ([]verification.Criterion, []string, []string) {
	var keys []project
	for p := range groups {
		keys = append(keys, p)
	}
	slices.SortFunc(keys, func(a, b project) int { return strings.Compare(a.label(), b.label()) })
	var criteria []verification.Criterion
	var labels, gaps []string
	for _, p := range keys {
		labels = append(labels, p.label())
		checks, err := p.checks(root, mode, groups[p])
		if err != nil {
			gaps = append(gaps, p.label()+": "+err.Error())
			continue
		}
		criteria = append(criteria, checks...)
	}
	return criteria, labels, gaps
}

func (p project) label() string { return p.kind + "@" + filepath.ToSlash(p.dir) }

func (p project) checks(root, mode string, files []string) ([]verification.Criterion, error) {
	dir := filepath.Join(root, p.dir)
	deep := mode == "thorough"
	var checks []verification.Criterion
	add := func(name string, argv ...string) {
		checks = append(checks, verification.Criterion{ID: p.label() + "/" + name, Dir: p.dir, Verifier: name, Args: argv, Required: true})
	}
	switch p.kind {
	case "go":
		pkgs := affectedGoPackages(dir, files)
		add("build", pkgs...)
		if mode != "minimal" {
			add("go_test", pkgs...)
		}
		if deep {
			add("race", pkgs...)
		}
	case "node":
		var pkg struct {
			Scripts        map[string]string
			PackageManager string
		}
		if exists(dir, "package.json") {
			data, err := os.ReadFile(filepath.Join(dir, "package.json"))
			if err != nil {
				return nil, err
			}
			if json.Unmarshal(data, &pkg) != nil {
				return nil, fmt.Errorf("invalid package.json")
			}
		}
		manager, _, _ := strings.Cut(pkg.PackageManager, "@")
		if manager == "" {
			manager = nodeManager(root, p.dir)
		}
		if !slices.Contains([]string{"npm", "pnpm", "yarn", "bun"}, manager) {
			return nil, fmt.Errorf("unsupported package manager")
		}

		if script := strings.TrimSpace(pkg.Scripts["test"]); script != "" {
			if strings.Contains(script, "Error: no test specified") {
				return nil, fmt.Errorf("package.json has only the default test placeholder")
			}
			add("node_test", manager, "run", "test")
		} else {
			add("node_test", "node", "--test", "--test-reporter=tap")
		}
		if deep {
			for _, name := range []string{"typecheck", "lint", "build"} {
				if pkg.Scripts[name] != "" {
					add("node_"+name, manager, "run", name)
				}
			}
		}
	case "python":
		python := "python3"
		if st, e := os.Stat(filepath.Join(dir, ".venv/bin/python")); e == nil && st.Mode().IsRegular() {
			python = filepath.Join(dir, ".venv/bin/python")
		}
		pytest := exists(dir, "pytest.ini") || exists(dir, "conftest.py") || exists(dir, "tests/conftest.py")
		for _, file := range []string{"pyproject.toml", "requirements.txt", "requirements-dev.txt", "setup.cfg", "tox.ini"} {
			if exists(dir, file) {
				data, _ := os.ReadFile(filepath.Join(dir, file))
				pytest = pytest || strings.Contains(string(data), "pytest")
			}
		}
		args := []string{python}
		if deep {
			add("python_compile", python, "-m", "compileall", "-q", ".")
			args = append(args, "-X", "dev", "-W", "error")
		}
		if pytest {
			add("pytest", append(args, "-m", "pytest", "-v", "--tb=short", "--color=no", "-s")...)
		} else {
			args = append(args, "-m", "unittest", "discover", "-v")
			if info, err := os.Stat(filepath.Join(dir, "tests")); err == nil && info.IsDir() && !exists(dir, "tests/__init__.py") {
				args = append(args, "-s", "tests")
			}
			add("unittest", args...)
		}
	case "cargo":
		args := []string{"cargo", "test", "--offline"}
		if deep {
			args = append(args, "--all-targets", "--all-features")
		}
		add("cargo_test", args...)
	case "maven":
		phase := "test"
		if deep {
			phase = "verify"
		}
		bin := "mvn"
		if exists(dir, "mvnw") {
			bin = "./mvnw"
		}
		add("maven_test", bin, "-B", "-o", phase)
	case "gradle":
		phase := "test"
		if deep {
			phase = "check"
		}
		bin := "gradle"
		if exists(dir, "gradlew") {
			bin = "./gradlew"
		}
		add("gradle_test", bin, "--offline", "--no-daemon", "--console=plain", phase)
	case "make":
		add("make_test", "make", "test")
	default:
		return nil, fmt.Errorf("no supported test manifest or Makefile test target for %s", files[0])
	}
	return checks, nil
}

func nodeManager(root, dir string) string {
	for ; ; dir = filepath.Dir(dir) {
		has := func(name string) bool { return exists(root, filepath.Join(dir, name)) }
		switch {
		case has("pnpm-lock.yaml"):
			return "pnpm"
		case has("yarn.lock"):
			return "yarn"
		case has("bun.lock") || has("bun.lockb"):
			return "bun"
		case has("package-lock.json") || dir == ".":
			return "npm"
		}
	}
}

func moduleScope(root, cwd string) (string, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", err
	}
	scope, err := filepath.Rel(root, cwd)
	if err != nil || !filepath.IsLocal(scope) {
		return "", fmt.Errorf("project outside snapshot")
	}
	return scope, nil
}

func validateWorkDir(root, dir string) error {
	rel, err := moduleScope(root, dir)
	if err != nil {
		return err
	}
	if filepath.Join(root, rel) != filepath.Clean(dir) {
		return fmt.Errorf("project directory traverses symlink")
	}
	return nil
}

func isTestPath(path string) bool {
	switch filepath.Base(path) {
	case "verify.toml", "package.json", "Makefile", "makefile", "GNUmakefile", "pom.xml", "build.gradle", "build.gradle.kts", "pytest.ini", "conftest.py", "pyproject.toml", "Cargo.toml":
		return true
	}
	name := strings.ToLower(filepath.Base(path))
	return strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "test_") || strings.HasSuffix(name, "_test.py") || strings.Contains(name, ".test.") || strings.Contains(name, ".spec.") || strings.HasSuffix(name, "test.java") || strings.HasSuffix(name, "test.kt") || strings.Contains("/"+path, "/tests/") || strings.Contains("/"+path, "/test/") || strings.Contains("/"+path, "/__tests__/")
}
