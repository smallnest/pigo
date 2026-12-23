package semantic

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// OutlineEntry represents one top-level declaration in a Go file.
type OutlineEntry struct {
	Ref       SymbolRef `json:"ref"`
	Signature string    `json:"signature"`
	DocFirst  string    `json:"doc_first,omitempty"`
	StartLine int       `json:"start_line"`
	EndLine   int       `json:"end_line"`
}

// OutlineFile parses a single Go file at L0 (go/parser) and returns its
// top-level declarations without loading external packages.
func OutlineFile(path string) ([]OutlineEntry, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return OutlineSource(path, src)
}

// OutlineSource extracts L0 declaration outlines from in-memory Go source.
func OutlineSource(path string, src []byte) ([]OutlineEntry, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var entries []OutlineEntry
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			symPath, kind := funcSymbolPath(d)
			entries = append(entries, OutlineEntry{
				Ref:       SymbolRef{File: path, Path: symPath, Kind: kind},
				Signature: formatFuncSignature(fset, d),
				DocFirst:  firstDocLine(d.Doc),
				StartLine: fset.Position(d.Pos()).Line,
				EndLine:   fset.Position(d.End()).Line,
			})
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					entries = append(entries, OutlineEntry{
						Ref:       SymbolRef{File: path, Path: "type:" + s.Name.Name, Kind: "type"},
						Signature: "type " + s.Name.Name + " " + shortTypeDesc(s.Type),
						DocFirst:  firstDocLine(d.Doc),
						StartLine: fset.Position(s.Pos()).Line,
						EndLine:   fset.Position(s.End()).Line,
					})
				case *ast.ValueSpec:
					kind := "var"
					if d.Tok == token.CONST {
						kind = "const"
					}
					for _, name := range s.Names {
						if name.Name == "_" {
							continue
						}
						entries = append(entries, OutlineEntry{
							Ref:       SymbolRef{File: path, Path: kind + ":" + name.Name, Kind: kind},
							Signature: kind + " " + name.Name,
							DocFirst:  firstDocLine(d.Doc),
							StartLine: fset.Position(s.Pos()).Line,
							EndLine:   fset.Position(s.End()).Line,
						})
					}
				}
			}
		}
	}
	return entries, nil
}

// OutlineDir renders a token-budgeted L0 symbol skeleton for Go files under dir.
func OutlineDir(root, targetDir string, tokenBudget int) (string, error) {
	if tokenBudget <= 0 {
		tokenBudget = 1200
	}
	dir := targetDir
	if !filepath.IsAbs(dir) && root != "" {
		dir = filepath.Join(root, targetDir)
	}
	var goFiles []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "vendor" || name == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") && !strings.HasSuffix(d.Name(), "_test.go") {
			goFiles = append(goFiles, p)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(goFiles)

	charBudget := tokenBudget * 4
	var b strings.Builder
	truncated := 0
	for _, f := range goFiles {
		entries, perr := OutlineFile(f)
		if perr != nil || len(entries) == 0 {
			continue
		}
		rel := f
		if root != "" {
			if r, rerr := filepath.Rel(root, f); rerr == nil {
				rel = filepath.ToSlash(r)
			}
		}
		var section strings.Builder
		fmt.Fprintf(&section, "## %s\n", rel)
		for _, e := range entries {
			line := fmt.Sprintf("  L%d %s", e.StartLine, e.Signature)
			if e.DocFirst != "" {
				line += " // " + e.DocFirst
			}
			section.WriteString(line + "\n")
		}
		if b.Len()+section.Len() > charBudget && b.Len() > 0 {
			truncated++
			continue
		}
		b.WriteString(section.String())
	}
	if truncated > 0 {
		fmt.Fprintf(&b, "... (%d more file(s) omitted due to token budget ~%d)\n", truncated, tokenBudget)
	}
	if b.Len() == 0 {
		return "no Go source files found in " + targetDir, nil
	}
	return b.String(), nil
}

// InspectSymbol returns task-aware context for one symbol: implementation,
// doc/comment constraints, same-package tests referencing the symbol, and
// explicit unverified assumptions.
func InspectSymbol(root, file, symbolPath string) (*TaskContextResult, error) {
	full := file
	if !filepath.IsAbs(full) && root != "" {
		full = filepath.Join(root, file)
	}
	src, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, full, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	node, kind, doc := findDeclByPath(f, symbolPath)
	if node == nil {
		return nil, fmt.Errorf("symbol %q not found in %s", symbolPath, file)
	}
	var implBuf bytes.Buffer
	if err := printer.Fprint(&implBuf, fset, node); err != nil {
		return nil, err
	}
	impl := implBuf.String()
	constraints := extractBehavioralConstraints(doc)
	tests := findRelatedTests(filepath.Dir(full), shortSymbolName(symbolPath))
	assumptions := []string{
		"L0/L1 static inspection cannot prove runtime behavior or dynamic interface dispatch.",
	}
	if len(tests) == 0 {
		assumptions = append(assumptions, "No same-package test directly mentions this symbol.")
	}
	estTokens := (len(impl) + len(strings.Join(constraints, " ")) + len(strings.Join(tests, " ")))/4 + 60

	rel := file
	if root != "" {
		if r, rerr := filepath.Rel(root, full); rerr == nil {
			rel = filepath.ToSlash(r)
		}
	}
	return &TaskContextResult{
		Symbol:             SymbolRef{File: rel, Path: symbolPath, Kind: kind},
		Implementation:     impl,
		BehavioralNotes:    constraints,
		RelatedTests:       tests,
		UnverifiedAssume:   assumptions,
		EstimatedTokenCost: estTokens,
		SemanticLevel:      "L0",
	}, nil
}

func funcSymbolPath(d *ast.FuncDecl) (string, string) {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return "func:" + d.Name.Name, "func"
	}
	recv := formatExprPlain(d.Recv.List[0].Type)
	return fmt.Sprintf("func:(%s).%s", recv, d.Name.Name), "method"
}

func formatFuncSignature(fset *token.FileSet, d *ast.FuncDecl) string {
	var clean bytes.Buffer
	clean.WriteString("func ")
	if d.Recv != nil && len(d.Recv.List) > 0 {
		clean.WriteString("(")
		_ = printer.Fprint(&clean, fset, d.Recv.List[0].Type)
		clean.WriteString(") ")
	}
	clean.WriteString(d.Name.Name)
	var ft bytes.Buffer
	_ = printer.Fprint(&ft, fset, d.Type)
	clean.WriteString(strings.TrimPrefix(ft.String(), "func"))
	return clean.String()
}

func formatExprPlain(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.StarExpr:
		return "*" + formatExprPlain(x.X)
	case *ast.IndexExpr:
		return formatExprPlain(x.X)
	case *ast.IndexListExpr:
		return formatExprPlain(x.X)
	default:
		return "T"
	}
}

func shortTypeDesc(e ast.Expr) string {
	switch e.(type) {
	case *ast.StructType:
		return "struct { ... }"
	case *ast.InterfaceType:
		return "interface { ... }"
	default:
		return formatExprPlain(e)
	}
}

func firstDocLine(cg *ast.CommentGroup) string {
	if cg == nil {
		return ""
	}
	text := strings.TrimSpace(cg.Text())
	if idx := strings.IndexByte(text, '\n'); idx >= 0 {
		text = strings.TrimSpace(text[:idx])
	}
	if len(text) > 100 {
		text = text[:97] + "..."
	}
	return text
}

func extractBehavioralConstraints(cg *ast.CommentGroup) []string {
	if cg == nil {
		return nil
	}
	keywords := []string{"must", "never", "intentionally", "invariant", "required", "unsafe", "not safe", "cannot", "do not"}
	var notes []string
	for _, line := range strings.Split(cg.Text(), "\n") {
		trim := strings.TrimSpace(line)
		lower := strings.ToLower(trim)
		for _, kw := range keywords {
			if strings.Contains(lower, kw) {
				notes = append(notes, trim)
				break
			}
		}
	}
	return notes
}

func findDeclByPath(f *ast.File, symbolPath string) (ast.Node, string, *ast.CommentGroup) {
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			p, kind := funcSymbolPath(d)
			if p == symbolPath || "func:"+d.Name.Name == symbolPath || d.Name.Name == symbolPath {
				return d, kind, d.Doc
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if "type:"+s.Name.Name == symbolPath || s.Name.Name == symbolPath {
						return d, "type", d.Doc
					}
				case *ast.ValueSpec:
					kind := "var"
					if d.Tok == token.CONST {
						kind = "const"
					}
					for _, name := range s.Names {
						if kind+":"+name.Name == symbolPath || name.Name == symbolPath {
							return d, kind, d.Doc
						}
					}
				}
			}
		}
	}
	return nil, "", nil
}

func shortSymbolName(symbolPath string) string {
	s := symbolPath
	for _, prefix := range []string{"func:", "type:", "var:", "const:"} {
		s = strings.TrimPrefix(s, prefix)
	}
	if idx := strings.LastIndex(s, "."); idx >= 0 {
		s = s[idx+1:]
	}
	return s
}

func findRelatedTests(dir, shortName string) []string {
	if shortName == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var tests []string
	fset := token.NewFileSet()
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), "_test.go") {
			continue
		}
		full := filepath.Join(dir, de.Name())
		f, err := parser.ParseFile(fset, full, nil, 0)
		if err != nil {
			continue
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || !strings.HasPrefix(fd.Name.Name, "Test") {
				continue
			}
			hit := false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if hit {
					return false
				}
				switch node := n.(type) {
				case *ast.Ident:
					if node.Name == shortName {
						hit = true
					}
				case *ast.SelectorExpr:
					if node.Sel.Name == shortName {
						hit = true
					}
				}
				return !hit
			})
			if hit {
				tests = append(tests, de.Name()+":"+fd.Name.Name)
			}
		}
	}
	sort.Strings(tests)
	return tests
}
