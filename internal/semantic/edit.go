package semantic

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"

	"github.com/smallnest/pigo/internal/agenttool"
)

// SemanticEditRequest replaces one Go top-level declaration identified by
// SymbolPath (e.g. "func:Run", "func:(*Loop).Run", "type:Config") with
// Replacement source code, optionally checking ExpectedDigest for optimistic
// concurrency.
type SemanticEditRequest struct {
	File           string
	SymbolPath     string
	Replacement    string
	ExpectedDigest string
}

// ApplySemanticEdit validates syntax before writing and routes the mutation
// through MutationService (when provided) so snapshots, writable-root checks,
// and evidence/diagnostic invalidation listeners all run consistently.
func ApplySemanticEdit(root string, mut *agenttool.MutationService, req SemanticEditRequest) (agenttool.MutationResult, error) {
	if req.File == "" || req.SymbolPath == "" {
		return agenttool.MutationResult{}, fmt.Errorf("semantic_edit: file and symbol_path are required")
	}
	full := req.File
	if mut != nil {
		var err error
		full, err = mut.ResolveWritable(req.File)
		if err != nil {
			return agenttool.MutationResult{}, err
		}
	} else if !filepath.IsAbs(full) && root != "" {
		full = filepath.Join(root, req.File)
	}

	data, err := os.ReadFile(full)
	if err != nil {
		return agenttool.MutationResult{}, fmt.Errorf("semantic_edit: read %s: %w", req.File, err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, full, data, parser.ParseComments)
	if err != nil {
		return agenttool.MutationResult{}, fmt.Errorf("semantic_edit: parse %s: %w", req.File, err)
	}
	node, _, doc := findDeclByPath(f, req.SymbolPath)
	if node == nil {
		return agenttool.MutationResult{}, fmt.Errorf("semantic_edit: symbol %q not found in %s", req.SymbolPath, req.File)
	}

	startOff := fset.Position(node.Pos()).Offset
	endOff := fset.Position(node.End()).Offset
	// Include leading doc comment when replacement supplies its own comment.
	if doc != nil && strings.HasPrefix(strings.TrimSpace(req.Replacement), "//") {
		startOff = fset.Position(doc.Pos()).Offset
	}
	updated := string(data[:startOff]) + req.Replacement + string(data[endOff:])

	// Verify the edited file still parses cleanly before committing to disk.
	if _, perr := parser.ParseFile(token.NewFileSet(), full, []byte(updated), parser.ParseComments); perr != nil {
		return agenttool.MutationResult{}, fmt.Errorf("semantic_edit: replacement produces invalid Go syntax: %w", perr)
	}

	if mut != nil {
		expected := req.ExpectedDigest
		if expected == "" {
			expected = agenttool.BytesDigest(data)
		}
		return mut.WriteFile(agenttool.MutationRequest{
			Path:           req.File,
			Content:        []byte(updated),
			ExpectedDigest: expected,
			RequireExists:  true,
		})
	}
	if err := os.WriteFile(full, []byte(updated), 0o644); err != nil {
		return agenttool.MutationResult{}, err
	}
	return agenttool.MutationResult{
		Path:      full,
		Action:    "modify",
		OldDigest: agenttool.BytesDigest(data),
		NewDigest: agenttool.BytesDigest([]byte(updated)),
		Overwrote: true,
	}, nil
}

// Unused import guard for ast package clarity.
var _ = (*ast.File)(nil)
