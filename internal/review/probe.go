package review

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

type probeTarget struct{ path, function, pkg string }
type probe struct {
	name, source string
	criterion    verification.Criterion
	result       ProbeResult
}

var (
	pythonFunction = regexp.MustCompile(`(?m)^def +([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	nodeFunction   = regexp.MustCompile(`(?m)^(?:export\s+(?:const\s+|(?:async\s+)?function\s+)|(?:module\.)?exports\.)([a-zA-Z_][a-zA-Z0-9_]*)\s*(?:\(|=\s*(?:async\s+)?(?:(?:function\s*)?\(|[a-zA-Z_][a-zA-Z0-9_]*\s*=>))`)
	moduleName     = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)
)

func probeTargets(path string, src []byte) []probeTarget {
	var targets []probeTarget
	add := func(name, pkg string) {
		if len(name) <= 80 && name != "_" && name != "init" && name != "main" && reviewText(name, 80) == name {
			targets = append(targets, probeTarget{path, name, pkg})
		}
	}
	if filepath.Ext(path) == ".go" {
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			return nil
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Type.TypeParams != nil || fn.Type.Params.NumFields() > 5 || fn.Type.Results.NumFields() != 1 {
				continue
			}
			simple := func(fields *ast.FieldList) bool {
				for _, field := range fields.List {
					id, ok := field.Type.(*ast.Ident)
					if !ok || !slices.Contains([]string{"string", "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "bool", "byte", "rune"}, id.Name) {
						return false
					}
				}
				return true
			}
			if simple(fn.Type.Params) && simple(fn.Type.Results) {
				add(fn.Name.Name, f.Name.Name)
			}
		}
		return targets
	}
	if !moduleName.MatchString(filepath.Base(path)) {
		return nil
	}
	var pattern *regexp.Regexp
	switch filepath.Ext(path) {
	case ".py":
		pattern = pythonFunction
	case ".js", ".cjs", ".mjs", ".ts", ".mts", ".cts":
		pattern = nodeFunction
	default:
		return nil
	}
	for _, m := range pattern.FindAllSubmatch(src, 40) {
		add(string(m[1]), "")
	}
	return targets
}

// Re-encode parsed scalar values. Never interpolate model text as source.
func literal(v any, lang string) (string, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := x.Int64()
		if err != nil || lang == "node" && (n < -9007199254740991 || n > 9007199254740991) {
			return "", false
		}
	case bool:
		if lang == "python" {
			if x {
				return "True", true
			}
			return "False", true
		}
	case string:
		if len(x) > 160 || strings.IndexFunc(x, unicode.IsControl) >= 0 || reviewText(x, 160) != x {
			return "", false
		}
	default:
		return "", false
	}
	b, err := json.Marshal(v)
	return string(b), err == nil
}

func (t probeTarget) render(args []any, expected any) (probe, bool) {
	lang := sourceKind(t.path)
	want, ok := literal(expected, lang)
	if !ok {
		return probe{}, false
	}
	var params []string
	for _, arg := range args {
		val, ok := literal(arg, lang)
		if !ok {
			return probe{}, false
		}
		params = append(params, val)
	}
	values := strings.Join(params, ",")
	result := ProbeResult{Path: t.path, Function: t.function, Args: args, Expected: expected}
	data, _ := json.Marshal(result)
	id := fmt.Sprintf("%x", sha256.Sum256(data))[:16]
	c := verification.Criterion{ID: "probe/" + id, Dir: filepath.Dir(t.path), TimeoutSeconds: 10, Required: true}
	file := filepath.Base(t.path)
	p := probe{result: result}
	switch lang {
	case "go":
		test := "TestPigo" + id
		c.Verifier, c.Args, c.RunPattern = "go_test", []string{"."}, "^"+test+"$"
		c.Expected = []string{test}
		p.name = "pigo_" + id + "_test.go"
		p.source = fmt.Sprintf(`package %s
import "testing"
func %s(t *testing.T) {
 if %s(%s) != %s { t.Fatal("PIGO_OBSERVE %s mismatch") }
 t.Log("PIGO_OBSERVE %s match")
}
`, t.pkg, test, t.function, values, want, id, id)
	case "python":
		mod := "test_pigo_" + id
		p.name = mod + ".py"
		c.Verifier, c.Args = "unittest", []string{"python3", "-m", "unittest", "-v", mod}
		p.source = fmt.Sprintf(`import runpy, unittest
class Probe(unittest.TestCase):
    def test_%s(self):
        got = runpy.run_path("%s")["%s"](%s)
        want = %s
        same = type(got) is type(want) and got == want
        print("PIGO_OBSERVE %s", "match" if same else "mismatch")
        self.assertTrue(same)
`, id, file, t.function, values, want, id)
	case "node":
		p.name = "pigo_" + id + ".test.mjs"
		c.Verifier, c.Args = "node_test", []string{"node", "--test", "--test-reporter=tap", p.name}
		p.source = fmt.Sprintf(`import test from 'node:test';
import assert from 'node:assert/strict';
import * as mod from './%s';
test('probe_%s', async () => {
 const same = (await mod.%s(%s)) === %s;
 console.log('PIGO_OBSERVE %s', same ? 'match' : 'mismatch');
 assert.ok(same);
});
`, file, id, t.function, values, want, id)
	default:
		return probe{}, false
	}
	p.criterion = c
	return p, true
}

// The containing directory has already passed validateWorkDir. Reject links,
// absent source files and collisions, including on the baseline side.
func (p probe) install(wd string) error {
	if !exists(wd, filepath.Base(p.result.Path)) {
		return fmt.Errorf("missing probe target")
	}
	out, err := os.OpenFile(filepath.Join(wd, p.name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = out.WriteString(p.source)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	return err
}

// Require both the generated test's named event and its comparison marker.
// Compilation errors, panics and exceptions are not observed mismatches.
func (p probe) run(ctx context.Context, scope, base string, snap *workspace.Baseline) (string, []verification.Evidence) {
	c := p.criterion
	plan := verification.ValidationPlan{ID: fmt.Sprintf("%s/%s/%x", base, c.ID, sha256.Sum256([]byte(p.source))), Criteria: []verification.Criterion{c}}
	items, err := runChecks(ctx, snap, scope, base, plan, plan.ID+"/"+snap.ID, &p)
	if err != nil {
		return "unknown", items
	}
	return p.state(items, plan.ID, snap.ID), items
}

func (p probe) state(items []verification.Evidence, planID, snapshot string) string {
	if len(items) != 1 || items[0].Ledger == nil || items[0].Executor != p.criterion.Verifier {
		return "unknown"
	}
	c := p.criterion
	ev := items[0]
	id := strings.TrimPrefix(c.ID, "probe/")
	name := "TestPigo" + id
	switch c.Verifier {
	case "unittest":
		name = "test_" + id
	case "node_test":
		name = "probe_" + id
	}
	cases := namedCases(items, planID, snapshot)
	if len(cases) != 1 {
		return "unknown"
	}
	for key, state := range cases {
		if key.check != c.ID || !matchesCase(key, name) {
			continue
		}
		obs := ev.Ledger.Observations[c.ID]
		if c.Verifier == "go_test" {
			obs = ev.Ledger.Observations[key.name]
		}
		if state == "pass" && ev.IsEffectivePass(snapshot) && slices.Equal(obs, []string{id + " match"}) {
			return state
		}
		if state == "fail" && ev.ExitCode == 1 && slices.Equal(obs, []string{id + " mismatch"}) {
			return state
		}
	}
	return "unknown"
}
