package jsonrpc

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"
)

func TestHeaderFramingBidirectionalAndNotifications(t *testing.T) {
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	var (
		mu       sync.Mutex
		notified []string
		reqSeen  string
	)
	client := NewPipeClient(s2cR, c2sW, FramingHeader,
		func(method string, params json.RawMessage) {
			mu.Lock()
			notified = append(notified, method)
			mu.Unlock()
		},
		func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			mu.Lock()
			reqSeen = method
			mu.Unlock()
			return []any{map[string]any{"ok": true}}, nil
		},
	)
	defer client.Close()

	serverCodec := newHeaderCodec(c2sR, s2cW)
	var swMu sync.Mutex
	writeServer := func(msg any) error {
		swMu.Lock()
		defer swMu.Unlock()
		return serverCodec.write(msg)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		// 1. Receive client's initialize request.
		raw, err := serverCodec.read()
		if err != nil {
			t.Errorf("server read init: %v", err)
			return
		}
		var req Request
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("unmarshal init: %v", err)
			return
		}
		// 2. Push a notification before replying (like publishDiagnostics).
		_ = writeServer(map[string]any{
			"jsonrpc": Version,
			"method":  "textDocument/publishDiagnostics",
			"params":  map[string]any{"uri": "file:///a.go", "diagnostics": []any{}},
		})
		// 3. Push a server->client request and verify the client replies.
		srvID := NumID(99)
		_ = writeServer(&Request{JSONRPC: Version, ID: &srvID, Method: "workspace/configuration"})
		replyRaw, err := serverCodec.read()
		if err != nil {
			t.Errorf("server read client reply: %v", err)
			return
		}
		var srvResp Response
		if err := json.Unmarshal(replyRaw, &srvResp); err != nil || srvResp.ID == nil || srvResp.ID.String() != "n:99" {
			t.Errorf("bad client reply to server request: %s (err=%v)", replyRaw, err)
			return
		}
		// 4. Reply to initialize.
		_ = writeServer(&Response{JSONRPC: Version, ID: req.ID, Result: json.RawMessage(`{"capabilities":{}}`)})
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := client.Call(ctx, "initialize", map[string]any{"processId": 1})
	if err != nil {
		t.Fatalf("Call initialize: %v", err)
	}
	if string(res) != `{"capabilities":{}}` {
		t.Fatalf("unexpected result: %s", res)
	}
	<-done

	mu.Lock()
	defer mu.Unlock()
	if len(notified) != 1 || notified[0] != "textDocument/publishDiagnostics" {
		t.Fatalf("notifications = %v", notified)
	}
	if reqSeen != "workspace/configuration" {
		t.Fatalf("server request handler saw %q, want workspace/configuration", reqSeen)
	}
}
