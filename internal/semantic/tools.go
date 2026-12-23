package semantic

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
)

// Manager owns the optional semantic engine for one workspace: L0 outline,
// L1 go/types blast-radius, version-gated DiagnosticTracker, and lazy LSPClient.
type Manager struct {
	Root    string
	Mutator *agenttool.MutationService
	Tracker *DiagnosticTracker
	LSP     *LSPClient
}

// NewManager creates a Manager rooted at root with a lazy single-workspace gopls client.
func NewManager(root string, mut *agenttool.MutationService) *Manager {
	return &Manager{
		Root:    root,
		Mutator: mut,
		Tracker: NewDiagnosticTracker(),
		LSP:     NewGoplsClient(root),
	}
}

// OnFileMutated marks diagnostics stale when a file changes.
func (m *Manager) OnFileMutated(ev agenttool.MutationEvent) {
	if m == nil || m.Tracker == nil {
		return
	}
	m.Tracker.RecordEdit(ev.Path)
}

// Close shuts down the lazy LSP subprocess if it was started.
func (m *Manager) Close() error {
	if m == nil || m.LSP == nil {
		return nil
	}
	return m.LSP.Close()
}

// Tools returns the four task-aware semantic AgentTools. Callers register
// these only when semantic.enabled=true.
func (m *Manager) Tools() []agentcore.AgentTool {
	return []agentcore.AgentTool{
		&repoMapTool{mgr: m},
		&symbolInspectTool{mgr: m},
		&blastRadiusTool{mgr: m},
		&semanticEditTool{mgr: m},
	}
}

type repoMapTool struct{ mgr *Manager }

func (t *repoMapTool) Name() string { return "repo_map" }
func (t *repoMapTool) Description() string {
	return "Return a token-budgeted Go declaration outline (L0 go/parser) for a directory."
}
func (t *repoMapTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "dir": {"type": "string", "description": "Directory relative to workspace root (default '.')."},
    "token_budget": {"type": "integer", "description": "Approximate token budget (default 1200)."}
  },
  "additionalProperties": false
}`)
}
func (t *repoMapTool) ExecutionMode() agentcore.ToolExecutionMode {
	return agentcore.ToolExecutionParallel
}
func (t *repoMapTool) Execute(ctx context.Context, id string, args json.RawMessage, onUpdate agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
	var a struct {
		Dir         string `json:"dir"`
		TokenBudget int    `json:"token_budget"`
	}
	_ = json.Unmarshal(args, &a)
	if a.Dir == "" {
		a.Dir = "."
	}
	out, err := OutlineDir(t.mgr.Root, a.Dir, a.TokenBudget)
	if err != nil {
		return errToolResult("repo_map: " + err.Error()), nil
	}
	return textToolResult(out), nil
}

type symbolInspectTool struct{ mgr *Manager }

func (t *symbolInspectTool) Name() string { return "symbol_inspect" }
func (t *symbolInspectTool) Description() string {
	return "Inspect one Go symbol and return its implementation, behavioral constraints from docs, related same-package tests, unverified assumptions, and estimated token cost."
}
func (t *symbolInspectTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "file": {"type": "string", "description": "Go file path relative to workspace root."},
    "symbol": {"type": "string", "description": "Symbol path (e.g. 'func:Run', 'func:(*Loop).Run', 'type:Config')."}
  },
  "required": ["file", "symbol"],
  "additionalProperties": false
}`)
}
func (t *symbolInspectTool) ExecutionMode() agentcore.ToolExecutionMode {
	return agentcore.ToolExecutionParallel
}
func (t *symbolInspectTool) Execute(ctx context.Context, id string, args json.RawMessage, onUpdate agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
	var a struct {
		File   string `json:"file"`
		Symbol string `json:"symbol"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return errToolResult("symbol_inspect: " + err.Error()), nil
	}
	res, err := InspectSymbol(t.mgr.Root, a.File, a.Symbol)
	if err != nil {
		return errToolResult("symbol_inspect: " + err.Error()), nil
	}
	raw, _ := json.MarshalIndent(res, "", "  ")
	return textToolResult(string(raw)), nil
}

type blastRadiusTool struct{ mgr *Manager }

func (t *blastRadiusTool) Name() string { return "blast_radius" }
func (t *blastRadiusTool) Description() string {
	return "Compute L1 (go/types) package-local references and test prioritization for changed Go symbols. Reports confidence and unresolved edges; never use alone to skip tests."
}
func (t *blastRadiusTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "symbols": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "file": {"type": "string"},
          "path": {"type": "string"}
        },
        "required": ["file", "path"]
      }
    }
  },
  "required": ["symbols"],
  "additionalProperties": false
}`)
}
func (t *blastRadiusTool) ExecutionMode() agentcore.ToolExecutionMode {
	return agentcore.ToolExecutionParallel
}
func (t *blastRadiusTool) Execute(ctx context.Context, id string, args json.RawMessage, onUpdate agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
	var a struct {
		Symbols []SymbolRef `json:"symbols"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return errToolResult("blast_radius: " + err.Error()), nil
	}
	rep, err := AnalyzeBlastRadius(t.mgr.Root, a.Symbols)
	if err != nil {
		return errToolResult("blast_radius: " + err.Error()), nil
	}
	raw, _ := json.MarshalIndent(rep, "", "  ")
	return textToolResult(string(raw)), nil
}

type semanticEditTool struct{ mgr *Manager }

func (t *semanticEditTool) Name() string { return "semantic_edit" }
func (t *semanticEditTool) Description() string {
	return "Replace one Go top-level declaration by symbol path (syntax-checked before write, routed through MutationService with optimistic version check)."
}
func (t *semanticEditTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "file": {"type": "string", "description": "Go file path relative to workspace root."},
    "symbol_path": {"type": "string", "description": "Symbol path (e.g. 'func:Add', 'func:(*Svc).Run', 'type:Config')."},
    "replacement": {"type": "string", "description": "Full replacement declaration source."},
    "expected_digest": {"type": "string", "description": "Optional expected SHA-256 digest of the file before editing."}
  },
  "required": ["file", "symbol_path", "replacement"],
  "additionalProperties": false
}`)
}
func (t *semanticEditTool) ExecutionMode() agentcore.ToolExecutionMode {
	return agentcore.ToolExecutionSequential
}
func (t *semanticEditTool) Execute(ctx context.Context, id string, args json.RawMessage, onUpdate agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
	var a struct {
		File           string `json:"file"`
		SymbolPath     string `json:"symbol_path"`
		Replacement    string `json:"replacement"`
		ExpectedDigest string `json:"expected_digest"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return errToolResult("semantic_edit: " + err.Error()), nil
	}
	res, err := ApplySemanticEdit(t.mgr.Root, t.mgr.Mutator, SemanticEditRequest{
		File:           a.File,
		SymbolPath:     a.SymbolPath,
		Replacement:    a.Replacement,
		ExpectedDigest: a.ExpectedDigest,
	})
	if err != nil {
		return errToolResult("semantic_edit: " + err.Error()), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Updated %s (%s)\n", a.File, a.SymbolPath)
	if t.mgr.LSP != nil && t.mgr.LSP.Available() {
		full := res.Path
		if !filepath.IsAbs(full) {
			full = filepath.Join(t.mgr.Root, a.File)
		}
		if content, rerr := os.ReadFile(full); rerr == nil {
			diags, state, _ := t.mgr.LSP.CheckFile(ctx, full, content)
			fmt.Fprintf(&b, "[diagnostics: %s, %d item(s)]\n", state, len(diags))
			for _, d := range diags {
				if d.Severity == "error" {
					fmt.Fprintf(&b, "- %s:%d:%d [%s]: %s\n", d.File, d.Line, d.Col, d.Severity, d.Message)
				}
			}
		}
	} else {
		b.WriteString("[diagnostics: unknown (gopls unavailable)]\n")
	}
	return textToolResult(b.String()), nil
}

func textToolResult(s string) agentcore.AgentToolResult {
	return agentcore.AgentToolResult{Content: agentcore.ContentList{agentcore.NewTextContent(s)}}
}

func errToolResult(s string) agentcore.AgentToolResult {
	return agentcore.AgentToolResult{
		Content: agentcore.ContentList{agentcore.NewTextContent(s)},
		IsError: true,
	}
}
