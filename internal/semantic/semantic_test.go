package semantic

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/jsonrpc"
)

func TestOutlineInspectBlastRadiusAndSemanticEdit(t *testing.T) {
	dir := t.TempDir()
	src := `package sample

// Run executes the loop. Background jobs intentionally survive a turn.
func Run(x int) int {
	return helper(x)
}

func helper(x int) int { return x + 1 }
`
	testSrc := `package sample

import "testing"

func TestRun(t *testing.T) {
	if Run(1) != 2 {
		t.Fatal("bad")
	}
}
`
	if err := os.WriteFile(filepath.Join(dir, "sample.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sample_test.go"), []byte(testSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	outline, err := OutlineDir(dir, ".", 500)
	if err != nil {
		t.Fatalf("OutlineDir: %v", err)
	}
	if !strings.Contains(outline, "func Run(x int) int") {
		t.Fatalf("outline missing Run signature:\n%s", outline)
	}

	detail, err := InspectSymbol(dir, "sample.go", "func:Run")
	if err != nil {
		t.Fatalf("InspectSymbol: %v", err)
	}
	if len(detail.BehavioralNotes) == 0 {
		t.Fatalf("expected behavioral constraint extracted from doc comment: %+v", detail)
	}
	if len(detail.RelatedTests) != 1 || !strings.Contains(detail.RelatedTests[0], "TestRun") {
		t.Fatalf("expected related test TestRun, got %v", detail.RelatedTests)
	}

	blast, err := AnalyzeBlastRadius(dir, []SymbolRef{{File: "sample.go", Path: "func:helper"}})
	if err != nil {
		t.Fatalf("AnalyzeBlastRadius: %v", err)
	}
	if !blast.Incomplete {
		t.Fatal("L1 blast radius must mark Incomplete=true")
	}
	if len(blast.Callers) == 0 {
		t.Fatalf("expected Run as caller of helper, got %+v", blast)
	}

	// Semantic edit replaces func:helper cleanly and rejects invalid syntax.
	mut := agenttool.NewMutationService(dir, nil, agenttool.NewFileSnapshotRecorder())
	_, err = ApplySemanticEdit(dir, mut, SemanticEditRequest{
		File:        "sample.go",
		SymbolPath:  "func:helper",
		Replacement: "func helper(x int) int { return",
	})
	if err == nil {
		t.Fatal("expected invalid Go syntax replacement to fail")
	}

	_, err = ApplySemanticEdit(dir, mut, SemanticEditRequest{
		File:        "sample.go",
		SymbolPath:  "func:helper",
		Replacement: "func helper(x int) int { return x + 2 }",
	})
	if err != nil {
		t.Fatalf("ApplySemanticEdit valid: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "sample.go"))
	if !strings.Contains(string(after), "x + 2") {
		t.Fatalf("semantic edit did not apply: %s", after)
	}
}

func TestDiffDiagnosticsToleratesLineDriftAndEditBatch(t *testing.T) {
	base := []Diagnostic{
		{File: "a.go", Line: 100, Severity: "error", Message: "undefined: foo", LineText: "  foo()"},
	}
	// Same error shifted down 10 lines must NOT appear as new.
	shifted := []Diagnostic{
		{File: "a.go", Line: 110, Severity: "error", Message: "undefined: foo", LineText: "  foo()"},
		{File: "a.go", Line: 120, Severity: "error", Message: "undefined: bar", LineText: "  bar()"},
	}
	delta := DiffDiagnostics(base, shifted)
	if len(delta) != 1 || delta[0].Message != "undefined: bar" {
		t.Fatalf("expected only 'undefined: bar' as delta, got %+v", delta)
	}

	tr := NewDiagnosticTracker()
	v1 := tr.RecordEdit("a.go")
	v2 := tr.RecordEdit("b.go")
	if applied := tr.ApplyDiagnostics(v1, DiagnosticComplete, base); applied {
		t.Fatal("stale version v1 must not overwrite v2")
	}
	if !tr.ApplyDiagnostics(v2, DiagnosticComplete, base) {
		t.Fatal("current version v2 should apply")
	}
	tr.BeginEditBatch()
	tr.RecordEdit("a.go")
	rep := tr.EndEditBatch(DiagnosticPending, nil, "timed out")
	if rep.State != DiagnosticPending || len(rep.DeltaFromBase) != 0 {
		t.Fatalf("pending batch must keep DiagnosticPending, got %+v", rep)
	}
}

func TestLSPClientHeaderProtocolAndPendingTimeout(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var client *LSPClient
	rpc := jsonrpc.NewPipeClient(s2cR, c2sW, jsonrpc.FramingHeader,
		func(method string, params json.RawMessage) {
			client.HandleNotification(method, params)
		},
		nil,
	)
	client = NewLSPClientWithRPC(t.TempDir(), rpc)
	client.timeout = 80 * time.Millisecond
	client.debounce = 0
	defer client.Close()

	// Minimal fake LSP server replying to initialize and returning diagnostics on didOpen,
	// then intentionally staying silent on didChange to test DiagnosticPending timeout.
	go func() {
		dec := jsonrpc.NewHeaderTestCodec(c2sR, s2cW)
		for {
			raw, err := dec.Read()
			if err != nil {
				return
			}
			var msg struct {
				ID     *jsonrpc.ID     `json:"id,omitempty"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			_ = json.Unmarshal(raw, &msg)
			switch msg.Method {
			case "initialize":
				_ = dec.Write(&jsonrpc.Response{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`{}`)})
			case "textDocument/didOpen":
				var p struct {
					TextDocument struct {
						URI     string `json:"uri"`
						Version int64  `json:"version"`
					} `json:"textDocument"`
				}
				_ = json.Unmarshal(msg.Params, &p)
				_ = dec.Write(map[string]any{
					"jsonrpc": "2.0",
					"method":  "textDocument/publishDiagnostics",
					"params": map[string]any{
						"uri":     p.TextDocument.URI,
						"version": p.TextDocument.Version,
						"diagnostics": []map[string]any{
							{"severity": 1, "message": "boom", "range": map[string]any{"start": map[string]any{"line": 0, "character": 0}}},
						},
					},
				})
			case "shutdown":
				_ = dec.Write(&jsonrpc.Response{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage(`null`)})
			}
		}
	}()

	f := filepath.Join(client.root, "a.go")
	diags, state, err := client.CheckFile(context.Background(), f, []byte("package p\n"))
	if err != nil || state != DiagnosticComplete || len(diags) != 1 || diags[0].Message != "boom" {
		t.Fatalf("didOpen CheckFile: diags=%+v state=%s err=%v", diags, state, err)
	}

	// Second call sends didChange; fake server stays silent -> DiagnosticPending!
	_, state2, err := client.CheckFile(context.Background(), f, []byte("package p\nvar x = 1\n"))
	if err != nil || state2 != DiagnosticPending {
		t.Fatalf("didChange timeout should return DiagnosticPending, got state=%s err=%v", state2, err)
	}
}
