package semantic

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// AnalyzeBlastRadius performs L1 (go/types) package-local reference analysis
// for the requested symbols. Dynamic interface dispatch, reflection, function
// values, and cross-package callers are explicitly reported in Unresolved with
// Incomplete=true so callers NEVER treat this output as a license to skip tests.
func AnalyzeBlastRadius(root string, symbols []SymbolRef) (*BlastReport, error) {
	report := &BlastReport{
		ChangedSymbols: symbols,
		Confidence:     ConfidenceMedium,
		Incomplete:     true, // cross-package and runtime dispatch are outside L1 scope
		BuildContext: BuildContext{
			GOOS:   runtime.GOOS,
			GOARCH: runtime.GOARCH,
		},
		Note: "blast_radius prioritizes tests only; it must not be used alone to permanently skip tests",
	}
	if len(symbols) == 0 {
		report.Confidence = ConfidenceLow
		return report, nil
	}

	targetDirs := map[string]bool{}
	wantNames := map[string]bool{}
	for _, s := range symbols {
		full := s.File
		if !filepath.IsAbs(full) && root != "" {
			full = filepath.Join(root, s.File)
		}
		targetDirs[filepath.Dir(full)] = true
		wantNames[shortSymbolName(s.Path)] = true
	}

	callerSet := map[string]SymbolRef{}
	testSet := map[string]TestRef{}
	for dir := range targetDirs {
		fset := token.NewFileSet()
		files, err := parseDirGoFiles(fset, dir)
		if err != nil {
			report.Confidence = ConfidenceLow
			report.Unresolved = append(report.Unresolved, Reference{
				File:   dir,
				Reason: "package parse error: " + err.Error(),
			})
			continue
		}
		var astFiles []*ast.File
		var filePaths []string
		for _, pf := range files {
			astFiles = append(astFiles, pf.file)
			filePaths = append(filePaths, pf.path)
		}

		// Best-effort L1 go/types check (tolerates missing external imports).
		info := &types.Info{
			Uses: make(map[*ast.Ident]types.Object),
			Defs: make(map[*ast.Ident]types.Object),
		}
		conf := types.Config{
			Importer: importer.Default(),
			Error:    func(error) {},
		}
		pkg, _ := conf.Check(filepath.Base(dir), fset, astFiles, info)
		if pkg == nil {
			report.Confidence = ConfidenceLow
		}

		for i, af := range astFiles {
			relPath := filePaths[i]
			if root != "" {
				if r, rerr := filepath.Rel(root, relPath); rerr == nil {
					relPath = filepath.ToSlash(r)
				}
			}
			isTest := strings.HasSuffix(relPath, "_test.go")
			for _, decl := range af.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				symPath, kind := funcSymbolPath(fd)
				hits := false
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					switch node := n.(type) {
					case *ast.CallExpr:
						if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
							if wantNames[sel.Sel.Name] {
								hits = true
							}
							if obj := info.Uses[sel.Sel]; obj != nil && obj.Pkg() != nil {
								if _, isIface := obj.Pkg().Scope().Lookup(obj.Name()).(*types.TypeName); isIface {
									report.Unresolved = append(report.Unresolved, Reference{
										File:   relPath,
										Line:   fset.Position(sel.Pos()).Line,
										Symbol: sel.Sel.Name,
										Reason: "interface or type-level dispatch may have additional targets",
									})
								}
							}
							if sel.Sel.Name == "ValueOf" || sel.Sel.Name == "MethodByName" {
								report.Unresolved = append(report.Unresolved, Reference{
									File:   relPath,
									Line:   fset.Position(sel.Pos()).Line,
									Symbol: sel.Sel.Name,
									Reason: "reflection hides static call edges",
								})
							}
						} else if id, ok := node.Fun.(*ast.Ident); ok && wantNames[id.Name] {
							hits = true
						}
					case *ast.Ident:
						if wantNames[node.Name] {
							hits = true
						}
					}
					return true
				})
				if !hits {
					continue
				}
				if isTest && strings.HasPrefix(fd.Name.Name, "Test") {
					key := relPath + ":" + fd.Name.Name
					testSet[key] = TestRef{
						File:     relPath,
						Package:  af.Name.Name,
						Function: fd.Name.Name,
						Reason:   "references changed symbol in same package",
					}
				} else {
					key := relPath + ":" + symPath
					callerSet[key] = SymbolRef{File: relPath, Path: symPath, Kind: kind}
				}
			}
		}
	}

	for _, c := range callerSet {
		report.Callers = append(report.Callers, c)
	}
	sort.Slice(report.Callers, func(i, j int) bool {
		if report.Callers[i].File != report.Callers[j].File {
			return report.Callers[i].File < report.Callers[j].File
		}
		return report.Callers[i].Path < report.Callers[j].Path
	})
	for _, tr := range testSet {
		report.AffectedTests = append(report.AffectedTests, tr)
	}
	sort.Slice(report.AffectedTests, func(i, j int) bool {
		if report.AffectedTests[i].File != report.AffectedTests[j].File {
			return report.AffectedTests[i].File < report.AffectedTests[j].File
		}
		return report.AffectedTests[i].Function < report.AffectedTests[j].Function
	})
	return report, nil
}

type parsedGoFile struct {
	path string
	file *ast.File
}

func parseDirGoFiles(fset *token.FileSet, dir string) ([]parsedGoFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []parsedGoFile
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".go") {
			continue
		}
		full := filepath.Join(dir, de.Name())
		f, err := parser.ParseFile(fset, full, nil, 0)
		if err != nil {
			return nil, err
		}
		out = append(out, parsedGoFile{path: full, file: f})
	}
	return out, nil
}
