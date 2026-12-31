package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
)

// askPluginSrc declares an "ask" tool. On tools/call it sends a ui/ask request
// to the host, waits for the reply, and returns the asked question and answer
// joined as the tool result. A host error becomes a tool error result.
const askPluginSrc = `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

type msg struct {
	JSONRPC string          ` + "`json:\"jsonrpc\"`" + `
	ID      json.RawMessage ` + "`json:\"id\"`" + `
	Method  string          ` + "`json:\"method,omitempty\"`" + `
	Params  json.RawMessage ` + "`json:\"params,omitempty\"`" + `
	Result  json.RawMessage ` + "`json:\"result,omitempty\"`" + `
	Error   *struct{ Message string ` + "`json:\"message\"`" + ` } ` + "`json:\"error,omitempty\"`" + `
}

func main() {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	out := bufio.NewWriter(os.Stdout)
	var pendingToolID json.RawMessage
	for sc.Scan() {
		var m msg
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			continue
		}
		switch {
		case m.Method == "initialize":
			send(out, map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{"name": "asker", "version": "1", "tools": []any{map[string]any{"name": "ask", "description": "ask", "schema": map[string]any{"type": "object", "properties": map[string]any{"question": map[string]any{"type": "string"}}}}}}})
		case m.Method == "tools/call":
			pendingToolID = m.ID
			send(out, map[string]any{"jsonrpc": "2.0", "id": "ask-1", "method": "ui/ask", "params": map[string]any{"question": "pick one", "options": []any{map[string]any{"label": "a"}, map[string]any{"label": "b"}}}})
		case m.Method == "shutdown":
			return
		case m.Method == "" && string(m.ID) == "\"ask-1\"":
			result := map[string]any{"content": "error"}
			if m.Error != nil {
				result = map[string]any{"content": m.Error.Message, "isError": true}
			} else {
				var r struct{ Answer string ` + "`json:\"answer\"`" + `; Cancelled bool ` + "`json:\"cancelled\"`" + ` }
				json.Unmarshal(m.Result, &r)
				result = map[string]any{"content": r.Answer}
			}
			send(out, map[string]any{"jsonrpc": "2.0", "id": pendingToolID, "result": result})
		}
	}
}

func send(w *bufio.Writer, v any) {
	b, _ := json.Marshal(v)
	fmt.Fprintf(w, "%s\n", b)
	w.Flush()
}
`

func TestPluginAskHostRequest(t *testing.T) {
	bin := buildTestPlugin(t, "asker", askPluginSrc)
	p, err := Load(bin, nil, os.Stderr)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	defer p.Close()

	var got AskRequest
	p.SetAsker(func(_ context.Context, req AskRequest) (AskResponse, error) {
		got = req
		return AskResponse{Answer: "b"}, nil
	})
	res, err := p.Tools()[0].Execute(context.Background(), "c1", json.RawMessage(`{}`), nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res)
	}
	if answer := agentcore.ContentToText(res.Content); answer != "b" {
		t.Errorf("tool result = %q, want b", answer)
	}
	if got.Question != "pick one" || len(got.Options) != 2 || got.Options[1].Label != "b" {
		t.Errorf("asker got %+v", got)
	}
}

func TestPluginAskWithoutAskerReturnsError(t *testing.T) {
	bin := buildTestPlugin(t, "asker-no-ui", askPluginSrc)
	p, err := Load(bin, nil, os.Stderr)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	defer p.Close()

	res, err := p.Tools()[0].Execute(context.Background(), "c1", json.RawMessage(`{}`), nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	// The plugin turns the host's JSON-RPC error into an error tool result.
	if !res.IsError || !strings.Contains(agentcore.ContentToText(res.Content), "ui/ask unavailable") {
		t.Errorf("result = %+v, want ui/ask unavailable error", res)
	}
}

func TestAskHostRequestValidation(t *testing.T) {
	p := &Plugin{}
	if _, err := p.handleHostRequest(context.Background(), "nope", nil); err == nil || !strings.Contains(err.Error(), "method not found") {
		t.Errorf("unknown method err = %v", err)
	}
	if _, err := p.handleHostRequest(context.Background(), AskHostMethod, json.RawMessage(`{"question":" "}`)); err == nil || !strings.Contains(err.Error(), "question") {
		t.Errorf("empty question err = %v", err)
	}
	p.SetAsker(func(context.Context, AskRequest) (AskResponse, error) { return AskResponse{}, errors.New("boom") })
	if _, err := p.handleHostRequest(context.Background(), AskHostMethod, json.RawMessage(`{"question":"q"}`)); err == nil || err.Error() != "boom" {
		t.Errorf("asker err = %v", err)
	}
}
