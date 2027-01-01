package review

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func needTools(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(err)
		}
	}
}

func writeProject(t *testing.T, root, name, data string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
}

func wantReport(t *testing.T, report string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(report, part) {
			t.Fatalf("missing %q in %s", part, report)
		}
	}
}

const pythonTest = `import unittest, value
class Values(unittest.TestCase):
    def test_value(self):
        self.assertEqual(value.x, 2)
`

func TestVerifyPythonLifecycle(t *testing.T) {
	needTools(t, "python3")
	root := initGateTestRepo(t, map[string]string{"service/value.py": "x=1", "service/test_value.py": pythonTest})
	dir := filepath.Join(root, "service")
	ctx := context.Background()
	g := NewDeliveryGate(GateConfig{Cwd: dir, ManualOnly: true})
	g.BeginTask(ctx, "s", "fix value", true)
	writeProject(t, dir, "value.py", "x=2")
	g.Deliver(ctx, true)
	for _, tc := range []struct{ cmd, want string }{{"/verify", "1 passed"}, {"/verify --deep", "python_compile"}, {"/verify --diff", "fail → pass"}, {"/verify --last", "fail → pass"}} {
		wantReport(t, g.Verify(ctx, "s", tc.cmd, true, false), "[satisfied]", "python@./unittest", tc.want)
	}
	writeProject(t, dir, "value.py", "x=3")
	wantReport(t, g.Verify(ctx, "s", "/verify --last", false, true), "STALE")
	g = NewDeliveryGate(GateConfig{Cwd: dir})
	g.BeginRun(ctx)
	writeProject(t, dir, "value.py", "x=4")
	if len(g.Deliver(ctx, true)) != 1 {
		t.Fatal(g.LastSummary())
	}
	wantReport(t, g.LastOutcome().Report, "[violated]", "test_value")
	writeProject(t, dir, "value.py", "x=2")
	g.Deliver(ctx, true)
	wantReport(t, g.LastOutcome().Report, "[satisfied]")
	for _, tc := range []struct{ src, want string }{{"", "zero tests"}, {"import missing_pigo_module", "unavailable"}} {
		g.BeginRun(ctx)
		writeProject(t, dir, "test_value.py", tc.src)
		if len(g.Deliver(ctx, true)) != 0 {
			t.Fatal(g.LastSummary())
		}
		wantReport(t, g.LastOutcome().Report, "[unknown]", tc.want)
	}
}

func TestVerifyMixedProjects(t *testing.T) {
	needTools(t, "node", "npm", "python3", "make")
	root := initGateTestRepo(t, map[string]string{
		".gitignore": "node_modules/\n", "web/package.json": `{"scripts":{"test":"node --test --test-reporter=tap","typecheck":"node --check value.js"}}`,
		"web/value.js": "module.exports=0", "web/value.test.js": `require('node:test')('value',()=>{require('node:assert').equal(require('./value'),require('answer'));require('node:fs').writeFileSync(require.resolve('answer'),'changed')})`,
		"api/requirements.txt": "", "api/value.py": "x=1", "api/test_value.py": pythonTest,
		"native/Makefile": "test:\n\t@echo 'ok 1 - native'\n", "native/lib.c": "",
		"server/go.mod": "module example.org/s\n\ngo 1.24\n", "server/lib.go": "package server", "server/lib_test.go": "package server\nimport \"testing\"\nfunc TestOK(t *testing.T){}",
		"unused/package.json": "{bad json}",
	})
	dep := "node_modules/answer/index.js"
	writeProject(t, root, dep, "module.exports=2")
	ctx := context.Background()
	g := NewDeliveryGate(GateConfig{Cwd: root, ManualOnly: true})
	g.BeginTask(ctx, "s", "update", true)
	writeProject(t, root, "web/value.js", "module.exports=3")
	writeProject(t, root, "api/value.py", "x=2")
	writeProject(t, root, "native/lib.c", "int x;")
	writeProject(t, root, "server/lib.go", "package server\nconst X=2")
	g.Deliver(ctx, true)
	got := g.Verify(ctx, "s", "/verify", true, false)
	wantReport(t, got, "[violated]", "node@web/node_test", "python@api/unittest", "make@native/make_test", "go@server/go_test", "unittest passed")
	if strings.Contains(got, "unused") {
		t.Fatal(got)
	}
	writeProject(t, root, "web/value.js", "module.exports=2")
	got = g.Verify(ctx, "s", "/verify --deep", true, false)
	wantReport(t, got, "node_typecheck", "node test passed", "unittest passed", "make test passed")
	if data, err := os.ReadFile(filepath.Join(root, dep)); err != nil || string(data) != "module.exports=2" {
		t.Error("modified original dependency")
	}
}

func TestVerifyProjectPlans(t *testing.T) {
	root := initGateTestRepo(t, map[string]string{"pnpm-lock.yaml": "", "js/package.json": `{"scripts":{"test":"jest","build":"tsc"}}`, "api/pyproject.toml": "[tool.pytest.ini_options]", "app/pom.xml": "", "app/mvnw": "", "lib/build.gradle.kts": "", "lib/gradlew": "", "core/Cargo.toml": "", "nested/go.mod": ""})
	plans, _, gaps := projectPlan(root, "thorough", projects(root, []string{"js/src/home.tsx", "js/src/home.ts", "api/a.py", "app/src/T.java", "lib/T.kt", "core/src/lib.rs", "nested/lib.go", "README.md", "other.swift", "../escape.go"}))
	var commands []string
	for _, c := range plans {
		commands = append(commands, filepath.ToSlash(c.Dir)+" "+strings.Join(c.Args, " "))
	}
	wantReport(t, strings.Join(commands, "\n"), "js pnpm run test", "js pnpm run build", "api python3 -X dev -W error -m pytest", "app ./mvnw -B -o verify", "lib ./gradlew --offline --no-daemon --console=plain check", "core cargo test --offline --all-targets --all-features", "nested .")
	if len(gaps) != 1 || !strings.Contains(gaps[0], "other.swift") {
		t.Fatal(gaps)
	}
}

func TestVerifyNodeFallbackAndSummary(t *testing.T) {
	needTools(t, "node", "npm")
	dir := initGateTestRepo(t, map[string]string{"value.js": "module.exports=1", "value.test.js": `require('node:test')('value',()=>require('node:assert').equal(require('./value'),2))`})
	ctx := context.Background()
	g := NewDeliveryGate(GateConfig{Cwd: dir, ManualOnly: true})
	g.BeginRun(ctx)
	writeProject(t, dir, "value.js", "module.exports=2")
	g.Deliver(ctx, false)
	wantReport(t, g.Verify(ctx, "", "/verify --deep", true, false), "[satisfied]", "node --test --test-reporter=tap")
	writeProject(t, dir, "package.json", `{"scripts":{"test":"echo 'Tests: 2 passed, 2 total'"}}`)
	g.BeginRun(ctx)
	writeProject(t, dir, "value.js", "module.exports=3")
	g.Deliver(ctx, false)
	wantReport(t, g.Verify(ctx, "", "/verify", true, false), "[satisfied]", "summary only")
	wantReport(t, g.Verify(ctx, "", "/verify --diff", true, false), "[unknown]", "no named tests to compare")
	writeProject(t, dir, "package.json", `{"scripts":{"test":"echo ok"}}`)
	wantReport(t, g.Verify(ctx, "", "/verify", true, false), "[unknown]", "exit 0 without recognizable test cases")
}

func TestVerifyRejectsExternalDependencyLink(t *testing.T) {
	root := t.TempDir()
	tree := t.TempDir()
	writeProject(t, root, "node_modules/example/index.js", "export default 1")
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "node_modules/external")); err != nil {
		t.Skip(err)
	}
	if err := copyModules(context.Background(), root, tree, "node_modules"); err == nil {
		t.Fatal("copied link to external tree")
	}
}
