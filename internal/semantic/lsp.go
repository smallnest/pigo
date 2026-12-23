package semantic

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smallnest/pigo/internal/jsonrpc"
)

const (
	defaultLSPDebounce = 150 * time.Millisecond
	defaultLSPTimeout  = 1500 * time.Millisecond
)

// LSPStats exposes observability metrics for the single-workspace LSP client
// (never relying on open-document count alone to reason about memory).
type LSPStats struct {
	Running       bool      `json:"running"`
	Command       string    `json:"command"`
	OpenDocuments int       `json:"open_documents"`
	StartedAt     time.Time `json:"started_at,omitempty"`
	Notifications int64     `json:"notifications"`
	LastError     string    `json:"last_error,omitempty"`
}

// LSPClient speaks LSP 3.17 over jsonrpc.FramingHeader to one dedicated
// workspace language server (typically gopls).
type LSPClient struct {
	root     string
	command  string
	args     []string
	debounce time.Duration
	timeout  time.Duration

	mu          sync.Mutex
	rpc         *jsonrpc.Client
	initialized bool
	startedAt   time.Time
	lastErr     string
	docVersions map[string]int64
	diagsByURI  map[string][]Diagnostic
	diagCh      map[string]chan struct{}
	notifyCount atomic.Int64
}

// NewGoplsClient builds a lazy LSPClient for root using `gopls` on PATH.
func NewGoplsClient(root string) *LSPClient {
	return &LSPClient{
		root:        root,
		command:     "gopls",
		args:        nil,
		debounce:    defaultLSPDebounce,
		timeout:     defaultLSPTimeout,
		docVersions: map[string]int64{},
		diagsByURI:  map[string][]Diagnostic{},
		diagCh:      map[string]chan struct{}{},
	}
}

// NewLSPClientWithRPC attaches an already-constructed jsonrpc.Client (used by
// tests with an in-process fake LSP server).
func NewLSPClientWithRPC(root string, rpc *jsonrpc.Client) *LSPClient {
	return &LSPClient{
		root:        root,
		command:     "custom",
		debounce:    20 * time.Millisecond,
		timeout:     500 * time.Millisecond,
		rpc:         rpc,
		docVersions: map[string]int64{},
		diagsByURI:  map[string][]Diagnostic{},
		diagCh:      map[string]chan struct{}{},
	}
}

// HandleNotification processes textDocument/publishDiagnostics notifications
// received from the server.
func (c *LSPClient) HandleNotification(method string, params json.RawMessage) {
	c.notifyCount.Add(1)
	if method != "textDocument/publishDiagnostics" {
		return
	}
	var payload struct {
		URI         string `json:"uri"`
		Version     *int64 `json:"version,omitempty"`
		Diagnostics []struct {
			Range struct {
				Start struct {
					Line      int `json:"line"`
					Character int `json:"character"`
				} `json:"start"`
			} `json:"range"`
			Severity int    `json:"severity"`
			Code     any    `json:"code,omitempty"`
			Source   string `json:"source,omitempty"`
			Message  string `json:"message"`
		} `json:"diagnostics"`
	}
	if err := json.Unmarshal(params, &payload); err != nil {
		return
	}

	c.mu.Lock()
	// Guard against out-of-order notifications when the server sends a version.
	if payload.Version != nil {
		if curVer, ok := c.docVersions[payload.URI]; ok && *payload.Version < curVer {
			c.mu.Unlock()
			return
		}
	}
	file := uriToPath(payload.URI)
	var lineTexts []string
	if data, err := os.ReadFile(file); err == nil {
		lineTexts = strings.Split(string(data), "\n")
	}
	diags := make([]Diagnostic, 0, len(payload.Diagnostics))
	for _, d := range payload.Diagnostics {
		sev := "info"
		switch d.Severity {
		case 1:
			sev = "error"
		case 2:
			sev = "warning"
		}
		lineText := ""
		if d.Range.Start.Line >= 0 && d.Range.Start.Line < len(lineTexts) {
			lineText = lineTexts[d.Range.Start.Line]
		}
		code := ""
		if d.Code != nil {
			code = fmt.Sprint(d.Code)
		}
		diags = append(diags, Diagnostic{
			File:     file,
			Line:     d.Range.Start.Line + 1,
			Col:      d.Range.Start.Character + 1,
			Severity: sev,
			Code:     code,
			Message:  d.Message,
			LineText: lineText,
			Source:   d.Source,
		})
	}
	c.diagsByURI[payload.URI] = diags
	if ch, ok := c.diagCh[payload.URI]; ok {
		close(ch)
		delete(c.diagCh, payload.URI)
	}
	c.mu.Unlock()
}

// Available reports whether the configured language server binary exists.
func (c *LSPClient) Available() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	if c.rpc != nil {
		c.mu.Unlock()
		return true
	}
	cmd := c.command
	c.mu.Unlock()
	_, err := exec.LookPath(cmd)
	return err == nil
}

// EnsureStarted lazily launches and initializes the LSP subprocess.
func (c *LSPClient) EnsureStarted(ctx context.Context) error {
	c.mu.Lock()
	if c.initialized {
		c.mu.Unlock()
		return nil
	}
	rpc := c.rpc
	cmd := c.command
	args := append([]string(nil), c.args...)
	root := c.root
	c.mu.Unlock()

	if rpc == nil {
		if _, err := exec.LookPath(cmd); err != nil {
			c.setErr(err.Error())
			return fmt.Errorf("semantic/lsp: %s not found on PATH: %w", cmd, err)
		}
		var err error
		rpc, err = jsonrpc.NewClient(jsonrpc.Config{
			Command:        cmd,
			Args:           args,
			Dir:            root,
			Framing:        jsonrpc.FramingHeader,
			OnNotification: c.HandleNotification,
			OnRequest: func(context.Context, string, json.RawMessage) (any, error) {
				return nil, nil
			},
		})
		if err != nil {
			c.setErr(err.Error())
			return err
		}
		c.mu.Lock()
		c.rpc = rpc
		c.startedAt = time.Now().UTC()
		c.mu.Unlock()
	}

	rootURI := pathToURI(root)
	if _, err := rpc.Call(ctx, "initialize", map[string]any{
		"processId":    os.Getpid(),
		"rootUri":      rootURI,
		"capabilities": map[string]any{},
	}); err != nil {
		c.setErr(err.Error())
		return fmt.Errorf("semantic/lsp initialize: %w", err)
	}
	if err := rpc.Notify("initialized", map[string]any{}); err != nil {
		c.setErr(err.Error())
		return fmt.Errorf("semantic/lsp initialized: %w", err)
	}
	c.mu.Lock()
	c.initialized = true
	c.mu.Unlock()
	return nil
}

// CheckFile sends didOpen/didChange with content and waits up to the timeout
// for publishDiagnostics. On timeout it returns DiagnosticPending (never
// misrepresented as 0 errors).
func (c *LSPClient) CheckFile(ctx context.Context, absPath string, content []byte) ([]Diagnostic, DiagnosticState, error) {
	if err := c.EnsureStarted(ctx); err != nil {
		return nil, DiagnosticUnknown, err
	}
	uri := pathToURI(absPath)

	c.mu.Lock()
	prevVer, opened := c.docVersions[uri]
	ver := prevVer + 1
	c.docVersions[uri] = ver
	ch := make(chan struct{})
	c.diagCh[uri] = ch
	rpc := c.rpc
	timeout := c.timeout
	debounce := c.debounce
	c.mu.Unlock()

	var nerr error
	if !opened {
		nerr = rpc.Notify("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{
				"uri":        uri,
				"languageId": "go",
				"version":    ver,
				"text":       string(content),
			},
		})
	} else {
		nerr = rpc.Notify("textDocument/didChange", map[string]any{
			"textDocument": map[string]any{
				"uri":     uri,
				"version": ver,
			},
			"contentChanges": []map[string]any{{"text": string(content)}},
		})
	}
	if nerr != nil {
		return nil, DiagnosticUnknown, nerr
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
		if debounce > 0 {
			time.Sleep(debounce)
		}
		c.mu.Lock()
		diags := append([]Diagnostic(nil), c.diagsByURI[uri]...)
		c.mu.Unlock()
		return diags, DiagnosticComplete, nil
	case <-timer.C:
		c.mu.Lock()
		delete(c.diagCh, uri)
		c.mu.Unlock()
		return nil, DiagnosticPending, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.diagCh, uri)
		c.mu.Unlock()
		return nil, DiagnosticPending, ctx.Err()
	}
}

// Stats returns live observability metrics for the LSP client.
func (c *LSPClient) Stats() LSPStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return LSPStats{
		Running:       c.rpc != nil && c.initialized,
		Command:       c.command,
		OpenDocuments: len(c.docVersions),
		StartedAt:     c.startedAt,
		Notifications: c.notifyCount.Load(),
		LastError:     c.lastErr,
	}
}

// Close sends shutdown + exit and terminates the LSP subprocess.
func (c *LSPClient) Close() error {
	c.mu.Lock()
	rpc := c.rpc
	c.rpc = nil
	c.initialized = false
	c.mu.Unlock()
	if rpc == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = rpc.Call(ctx, "shutdown", nil)
	_ = rpc.Notify("exit", nil)
	return rpc.Close()
}

func (c *LSPClient) setErr(msg string) {
	c.mu.Lock()
	c.lastErr = msg
	c.mu.Unlock()
}

func pathToURI(p string) string {
	abs, err := filepath.Abs(p)
	if err == nil {
		p = abs
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(p)}
	return u.String()
}

func uriToPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "file" {
		return raw
	}
	return filepath.FromSlash(u.Path)
}
