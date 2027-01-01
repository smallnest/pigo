// Package review builds human-oriented decision bundles from version-bound
// verification evidence and workspace diffs. The delivery gate runs checks
// in temporary worktrees.
package review

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"

	"github.com/smallnest/pigo/internal/workspace"
)

// RiskFlag highlights a concrete review risk detected deterministically from
// a PatchSet.
type RiskFlag struct {
	Severity string `json:"severity"` // "high" | "medium" | "low"
	Kind     string `json:"kind"`     // "test_weakened" | "build_or_embed_directive" | "exported_api_changed" | "concurrency_change" | "binary_or_type_change"
	Message  string `json:"message"`
	Location string `json:"location"`
}

// AnalyzeRisks inspects every change in ps using Go AST analysis where
// applicable. Directives like //go:build and //go:embed are NEVER folded away
// as ordinary comments.
func AnalyzeRisks(ps *workspace.PatchSet, raceEvidencePassed bool) []RiskFlag {
	if ps == nil || len(ps.Changes) == 0 {
		return nil
	}
	var flags []RiskFlag
	for _, ch := range ps.Changes {
		if ch.Binary || ch.Kind == workspace.ChangeTypeChange || ch.Kind == workspace.ChangeSymlink {
			flags = append(flags, RiskFlag{
				Severity: "medium",
				Kind:     "binary_or_type_change",
				Message:  "binary, symlink, or file-type change requires manual inspection",
				Location: ch.Path,
			})
			continue
		}
		if !strings.HasSuffix(ch.Path, ".go") {
			continue
		}
		before := string(ch.BeforeBytes)
		after := string(ch.AfterBytes)

		// 1. Check build/embed directives (syntax comments with semantic impact).
		if hasDirectiveDiff(before, after) {
			flags = append(flags, RiskFlag{
				Severity: "high",
				Kind:     "build_or_embed_directive",
				Message:  "modified //go:build, // +build, or //go:embed directive; never fold as plain comment",
				Location: ch.Path,
			})
		}

		// 2. Test integrity checks on *_test.go files.
		if strings.HasSuffix(ch.Path, "_test.go") {
			if msg, weakened := detectTestWeakening(before, after); weakened {
				flags = append(flags, RiskFlag{
					Severity: "high",
					Kind:     "test_weakened",
					Message:  msg,
					Location: ch.Path,
				})
			}
			continue
		}

		// 3. Exported API changes on non-test Go files.
		if changed := detectExportedAPIChanges(before, after); len(changed) > 0 {
			flags = append(flags, RiskFlag{
				Severity: "medium",
				Kind:     "exported_api_changed",
				Message:  "exported symbol(s) changed or removed: " + strings.Join(changed, ", "),
				Location: ch.Path,
			})
		}

		// 4. Concurrency primitive changes without passing -race evidence.
		if !raceEvidencePassed && touchesConcurrency(after) && !touchesConcurrency(before) {
			flags = append(flags, RiskFlag{
				Severity: "medium",
				Kind:     "concurrency_change",
				Message:  "change introduces concurrency primitives without passing -race evidence",
				Location: ch.Path,
			})
		} else if !raceEvidencePassed && touchesConcurrency(after) && before != after {
			flags = append(flags, RiskFlag{
				Severity: "low",
				Kind:     "concurrency_change",
				Message:  "modified file uses concurrency primitives; consider running -race verification",
				Location: ch.Path,
			})
		}
	}
	return flags
}

func extractDirectives(src string) string {
	var out []string
	for _, line := range strings.Split(src, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "//go:build") || strings.HasPrefix(trim, "// +build") || strings.HasPrefix(trim, "//go:embed") {
			out = append(out, trim)
		}
	}
	return strings.Join(out, "\n")
}

func hasDirectiveDiff(before, after string) bool {
	return extractDirectives(before) != extractDirectives(after)
}

type testMetrics struct {
	funcs      map[string]bool
	assertions int
	skips      map[string]int
	errChecks  int
}

func inspectTestFile(src string) (testMetrics, bool) {
	m := testMetrics{funcs: map[string]bool{}, skips: map[string]int{}}
	if strings.TrimSpace(src) == "" {
		return m, true
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "t_test.go", src, 0)
	if err != nil {
		return m, false
	}
	var function string
	ast.Inspect(f, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.FuncDecl:
			function = node.Name.Name
			if node.Recv != nil && len(node.Recv.List) > 0 {
				function = exprString(node.Recv.List[0].Type) + "." + function
			}
			m.skips[function] = 0
			if node.Recv == nil && strings.HasPrefix(node.Name.Name, "Test") {
				m.funcs[node.Name.Name] = true
			}
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "Error", "Errorf", "Fatal", "Fatalf", "Fail", "FailNow":
					m.assertions++
				case "Skip", "Skipf", "SkipNow":
					m.skips[function]++
				}
			}
		case *ast.IfStmt:
			if bin, ok := node.Cond.(*ast.BinaryExpr); ok && bin.Op == token.NEQ {
				if id, ok := bin.X.(*ast.Ident); ok && id.Name == "err" {
					if r, ok := bin.Y.(*ast.Ident); ok && r.Name == "nil" {
						m.errChecks++
					}
				}
			}
		}
		return true
	})
	return m, true
}

func detectTestWeakening(before, after string) (string, bool) {
	b, okB := inspectTestFile(before)
	a, okA := inspectTestFile(after)
	if !okB || !okA {
		return "", false
	}
	var reasons []string
	var removedTests []string
	for name := range b.funcs {
		if !a.funcs[name] {
			removedTests = append(removedTests, name)
		}
	}
	if len(removedTests) > 0 {
		reasons = append(reasons, "removed test function(s): "+strings.Join(removedTests, ", "))
	}
	// A skip in a newly added platform-specific test cannot remove prior
	// coverage. Actual skips still leave the run inconclusive.
	for fn, count := range b.skips {
		if a.skips[fn] > count {
			reasons = append(reasons, "added t.Skip call(s) in "+fn)
			break
		}
	}
	if a.assertions < b.assertions {
		reasons = append(reasons, "fewer assertion calls (Error/Fatal/Fail) than before")
	}
	if a.errChecks < b.errChecks {
		reasons = append(reasons, "removed err != nil check(s)")
	}
	if len(reasons) == 0 {
		return "", false
	}
	return strings.Join(reasons, "; "), true
}

func extractExportedDecls(src string) map[string]string {
	out := map[string]string{}
	if strings.TrimSpace(src) == "" {
		return out
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "f.go", src, 0)
	if err != nil {
		return out
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if !d.Name.IsExported() {
				continue
			}
			key := "func:" + d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				key = "method:" + exprString(d.Recv.List[0].Type) + "." + d.Name.Name
			}
			out[key] = funcSig(d)
		case *ast.GenDecl:
			if d.Tok != token.TYPE {
				continue
			}
			for _, spec := range d.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || !ts.Name.IsExported() {
					continue
				}
				out["type:"+ts.Name.Name] = exprString(ts.Type)
			}
		}
	}
	return out
}

func funcSig(d *ast.FuncDecl) string {
	var b strings.Builder
	b.WriteString("(")
	if d.Type.Params != nil {
		for i, p := range d.Type.Params.List {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(exprString(p.Type))
		}
	}
	b.WriteString(")->(")
	if d.Type.Results != nil {
		for i, r := range d.Type.Results.List {
			if i > 0 {
				b.WriteString(",")
			}
			b.WriteString(exprString(r.Type))
		}
	}
	b.WriteString(")")
	return b.String()
}

func exprString(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.StarExpr:
		return "*" + exprString(x.X)
	case *ast.SelectorExpr:
		return exprString(x.X) + "." + x.Sel.Name
	case *ast.ArrayType:
		return "[]" + exprString(x.Elt)
	case *ast.MapType:
		return "map[" + exprString(x.Key) + "]" + exprString(x.Value)
	case *ast.ChanType:
		return "chan " + exprString(x.Value)
	case *ast.Ellipsis:
		return "..." + exprString(x.Elt)
	case *ast.StructType:
		return "struct{}"
	case *ast.InterfaceType:
		return "interface{}"
	default:
		return "expr"
	}
}

func detectExportedAPIChanges(before, after string) []string {
	b := extractExportedDecls(before)
	a := extractExportedDecls(after)
	var changed []string
	for k, bsig := range b {
		asig, ok := a[k]
		if !ok || asig != bsig {
			changed = append(changed, k)
		}
	}
	return changed
}

func touchesConcurrency(src string) bool {
	if strings.TrimSpace(src) == "" {
		return false
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "f.go", src, 0)
	if err != nil {
		return strings.Contains(src, "sync.") || strings.Contains(src, "go func")
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if found {
			return false
		}
		switch node := n.(type) {
		case *ast.GoStmt, *ast.ChanType:
			found = true
			return false
		case *ast.SelectorExpr:
			if id, ok := node.X.(*ast.Ident); ok && (id.Name == "sync" || id.Name == "atomic") {
				found = true
				return false
			}
		}
		return true
	})
	return found
}
