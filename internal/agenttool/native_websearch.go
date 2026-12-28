// This file implements the web_search tool: a provider-side (native) search that
// the model's own backend executes, rather than a pigo-local tool.
//
// Why a native tool exists alongside the local websearch tool: on the OpenAI
// Responses wire a server-side search collapses the whole search-and-answer into
// ONE round trip. The model emits a web_search_call item that the provider
// resolves itself and folds into the same response, so pigo sees a plain text
// answer with no function_call to dispatch. The local websearch tool, by
// contrast, costs a full extra round: pigo must receive the call, run it, and
// send the results back as a new prompt (which re-pays the per-turn prefix).
//
// This tool is deliberately named web_search (not websearch) so it never
// collides with the local tool in a tool policy or profile allow list.
package agenttool

import (
	"context"
	"encoding/json"

	"github.com/smallnest/pigo/internal/agentcore"
)

// NativeWebSearchTool declares the provider-side web search tool. The zero value
// is usable: pigo only advertises it, and Execute is a defensive backstop that is
// never reached on a healthy run.
type NativeWebSearchTool struct{}

// Name implements AgentTool.
func (t *NativeWebSearchTool) Name() string { return "web_search" }

// Description implements AgentTool. The provider owns the search behavior, so
// this text is not sent on the Responses wire (the wire carries only the type);
// it exists so providers that flatten tools into name+description (and the TUI)
// still have something meaningful to show.
func (t *NativeWebSearchTool) Description() string {
	return "Search the web (provider-side). Executed by the model backend, not by pigo."
}

// Schema implements AgentTool. A native tool has no pigo-authored arguments —
// the provider's own search tool decides its inputs — so the schema stays an
// empty object to keep the interface satisfied.
func (t *NativeWebSearchTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}

// NativeType implements agentcore.NativeTool. The Responses API accepts the
// web search tool as {"type":"web_search_preview"}; openai-go exposes that as a
// typed construct (the GA "web_search" spelling needs a raw override), so the
// preview spelling is what pigo emits — both work against the gateway.
func (t *NativeWebSearchTool) NativeType() string { return "web_search_preview" }

// ExecutionMode implements AgentTool. Nothing runs locally, so a native tool
// never forces a batch to serialize.
func (t *NativeWebSearchTool) ExecutionMode() agentcore.ToolExecutionMode {
	return agentcore.ToolExecutionParallel
}

// Execute implements AgentTool as a backstop only: pigo never dispatches a
// native tool. It can only be reached if a model hallucinates a function_call
// for web_search on a wire that skipped native tools (every non-Responses wire
// does), and an explicit error result is far better than a panic or a silent
// no-op.
func (t *NativeWebSearchTool) Execute(context.Context, string, json.RawMessage, agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
	return errorResult("web_search: provider-side tool, not executable locally (only the OpenAI Responses wire runs it server-side)"), nil
}
