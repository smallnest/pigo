// This file adds the host-to-plugin request channel: while a plugin handles a
// tools/call request, it may send its own JSON-RPC request back to pigo. The one host method today is ui/ask, which asks the user a
// question through the active front-end (REPL, TUI, ...). Headless runs have no
// interactive UI, so their handler is nil and ui/ask returns an error the
// plugin can surface to the model.
package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// AskHostMethod is the JSON-RPC method a plugin calls on the pigo host to ask
// the user a question. Params is AskRequest; the result is AskResponse.
const AskHostMethod = "ui/ask"

// AskOption is one selectable answer to an AskRequest.
type AskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// AskRequest is the ui/ask params object: one question, optional choices, and
// whether more than one choice may be picked. A front-end may also accept a
// free-form answer.
type AskRequest struct {
	Header      string      `json:"header,omitempty"`
	Question    string      `json:"question"`
	Options     []AskOption `json:"options,omitempty"`
	MultiSelect bool        `json:"multiSelect,omitempty"`
}

// AskResponse is the ui/ask result. Cancelled is true when the user dismissed
// the question without answering; Answer is empty then.
type AskResponse struct {
	Answer    string `json:"answer"`
	Cancelled bool   `json:"cancelled,omitempty"`
}

// Asker asks the user one question. Front-ends install one with
// Manager.SetAsker; a nil Asker means the session has no interactive UI.
type Asker func(ctx context.Context, req AskRequest) (AskResponse, error)

// SetAsker installs the interactive handler used for ui/ask requests from every
// loaded plugin. Passing nil removes it (ui/ask then returns an unavailable
// error). Safe to call between runs; a request already in flight finishes with
// the Asker it started with.
func (m *Manager) SetAsker(asker Asker) {
	if m == nil {
		return
	}
	for _, p := range m.plugins {
		p.SetAsker(asker)
	}
}

// SetAsker installs the interactive handler for this plugin.
func (p *Plugin) SetAsker(asker Asker) {
	p.mu.Lock()
	p.asker = asker
	p.mu.Unlock()
}

// handleHostRequest handles a server->client JSON-RPC request from the plugin.
func (p *Plugin) handleHostRequest(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method != AskHostMethod {
		return nil, fmt.Errorf("method not found: %s", method)
	}
	var req AskRequest
	if len(params) > 0 && string(params) != "null" {
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("ui/ask: invalid params: %w", err)
		}
	}
	if strings.TrimSpace(req.Question) == "" {
		return nil, errors.New("ui/ask: question must not be empty")
	}
	p.mu.RLock()
	asker := p.asker
	p.mu.RUnlock()
	if asker == nil {
		return nil, errors.New("ui/ask unavailable: this session has no interactive UI")
	}
	res, err := asker(ctx, req)
	if err != nil {
		return nil, err
	}
	return res, nil
}
