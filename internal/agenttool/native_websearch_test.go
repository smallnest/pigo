package agenttool

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
)

// The native web search tool must satisfy the NativeTool marker interface and
// name itself web_search (never websearch, which is the local tool's name, so a
// tool policy allow list cannot conflate the two).
func TestNativeWebSearchToolIdentity(t *testing.T) {
	var tool agentcore.AgentTool = &NativeWebSearchTool{}
	nt, ok := tool.(agentcore.NativeTool)
	if !ok {
		t.Fatal("*NativeWebSearchTool must implement agentcore.NativeTool")
	}
	if got := nt.Name(); got != "web_search" {
		t.Errorf("Name() = %q, want web_search", got)
	}
	if got := nt.NativeType(); got != "web_search_preview" {
		t.Errorf("NativeType() = %q, want web_search_preview", got)
	}
	if nt.ExecutionMode() != agentcore.ToolExecutionParallel {
		t.Errorf("ExecutionMode() = %q, want parallel", nt.ExecutionMode())
	}
	var schema map[string]any
	if err := json.Unmarshal(nt.Schema(), &schema); err != nil {
		t.Errorf("Schema() is not valid JSON: %v", err)
	}
}

// Execute is a defensive backstop: pigo never dispatches a native tool, so any
// call that reaches it must surface an explicit error result that names the
// cause, not an empty success.
func TestNativeWebSearchToolExecuteIsErrorBackstop(t *testing.T) {
	res, err := (&NativeWebSearchTool{}).Execute(context.Background(), "call_1", json.RawMessage(`{}`), nil)
	if err != nil {
		t.Fatalf("Execute must encode failure as a result, got error: %v", err)
	}
	if !res.IsError {
		t.Error("Execute result must be marked IsError")
	}
	if got := res.Content[0].(agentcore.TextContent).Text; got == "" {
		t.Error("error result must carry an explanatory message")
	}
}
