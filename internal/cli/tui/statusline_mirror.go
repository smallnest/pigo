package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/session"
)

// This file mirrors a pigo session into the Claude Code JSONL transcript shape
// under $PIGO_HOME/statusline-claude/projects/pigo/<session-id>.jsonl. Statusline
// commands written for Claude Code (notably claude-powerline) look up a
// session's usage and timing records by session_id under CLAUDE_CONFIG_DIR; the
// runner points CLAUDE_CONFIG_DIR at this mirror root when the user has not set
// it, so those commands can compute session tokens, message counts and timing
// from pigo sessions.

type statusLineMirror struct {
	root         string
	path         string
	sessionID    string
	store        *session.Store
	lastResponse time.Duration
}

func statusLineMirrorRoot() string {
	if home := os.Getenv("PIGO_HOME"); home != "" {
		return filepath.Join(home, "statusline-claude")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".pigo", "statusline-claude")
}

func (m Model) statusLineMirror() statusLineMirror {
	if m.session == nil || m.session.store == nil || m.session.header.ID == "" {
		return statusLineMirror{}
	}
	root := statusLineMirrorRoot()
	if root == "" {
		return statusLineMirror{}
	}
	id := m.session.header.ID
	return statusLineMirror{
		root:      root,
		path:      filepath.Join(root, "projects", "pigo", id+".jsonl"),
		sessionID: id,
		store:     m.session.store,
	}
}

type mirrorUserMessage struct {
	Role    string `json:"role"`
	Content string `json:"content,omitempty"`
}

type mirrorAssistantMessage struct {
	Role  string       `json:"role"`
	ID    string       `json:"id,omitempty"`
	Model string       `json:"model,omitempty"`
	Usage *mirrorUsage `json:"usage,omitempty"`
}

type mirrorUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
}

type mirrorLine struct {
	Type        string `json:"type"`
	UUID        string `json:"uuid,omitempty"`
	ParentUUID  string `json:"parentUuid,omitempty"`
	Timestamp   string `json:"timestamp"`
	SessionID   string `json:"sessionId,omitempty"`
	Cwd         string `json:"cwd,omitempty"`
	IsSidechain bool   `json:"isSidechain"`
	RequestID   string `json:"requestId,omitempty"`
	Message     any    `json:"message"`
}

func (m statusLineMirror) write() {
	if m.path == "" || m.store == nil || m.sessionID == "" {
		return
	}
	if sessionPath, err := m.store.Path(m.sessionID); err == nil {
		if si, serr := os.Stat(sessionPath); serr == nil {
			if mi, merr := os.Stat(m.path); merr == nil && !mi.ModTime().Before(si.ModTime()) {
				return
			}
		}
	}
	header, entries, err := m.store.LoadEntries(m.sessionID)
	if err != nil {
		return
	}
	leaf := session.ActiveLeafID(header, entries)
	pathEntries := session.PathToLeaf(entries, leaf)

	var lastUserTS time.Time
	lastAssistantIdx := -1
	for i, e := range pathEntries {
		switch e.Message.(type) {
		case agentcore.UserMessage:
			if !e.Timestamp.IsZero() {
				lastUserTS = e.Timestamp.UTC()
			} else if !header.UpdatedAt.IsZero() {
				lastUserTS = header.UpdatedAt.UTC()
			}
		case agentcore.AssistantMessage:
			lastAssistantIdx = i
		}
	}

	var b strings.Builder
	prevUUID := ""
	modelFallback := header.Model
	for i, e := range pathEntries {
		ts := e.Timestamp.UTC()
		if ts.IsZero() {
			ts = header.UpdatedAt.UTC()
		}
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		switch msg := e.Message.(type) {
		case agentcore.UserMessage:
			text := agentcore.ContentToText(msg.Content)
			if strings.TrimSpace(text) == "" {
				continue
			}
			line := mirrorLine{
				Type:       "user",
				UUID:       e.ID,
				ParentUUID: prevUUID,
				Timestamp:  ts.Format(time.RFC3339Nano),
				SessionID:  m.sessionID,
				Cwd:        header.Cwd,
				Message:    mirrorUserMessage{Role: "user", Content: text},
			}
			if err := writeMirrorLine(&b, line); err != nil {
				return
			}
			prevUUID = e.ID
		case agentcore.AssistantMessage:
			if i == lastAssistantIdx && m.lastResponse > 0 && !lastUserTS.IsZero() {
				desired := lastUserTS.Add(m.lastResponse)
				if desired.After(ts) {
					ts = desired
				}
			}
			msgID := msg.ResponseID
			if msgID == "" {
				msgID = e.ID
			}
			model := msg.Model
			if model == "" {
				model = modelFallback
			}
			am := mirrorAssistantMessage{
				Role:  "assistant",
				ID:    msgID,
				Model: model,
				Usage: mirrorUsageFromMessage(msg),
			}
			line := mirrorLine{
				Type:       "assistant",
				UUID:       e.ID,
				ParentUUID: prevUUID,
				Timestamp:  ts.Format(time.RFC3339Nano),
				SessionID:  m.sessionID,
				Cwd:        header.Cwd,
				RequestID:  msg.ResponseID,
				Message:    am,
			}
			if err := writeMirrorLine(&b, line); err != nil {
				return
			}
			prevUUID = e.ID
		}
	}

	dir := filepath.Dir(m.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".mirror-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.WriteString(b.String()); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	if err := os.Rename(tmpName, m.path); err != nil {
		return
	}
	cleanup = false
}

func writeMirrorLine(b *strings.Builder, line mirrorLine) error {
	data, err := json.Marshal(line)
	if err != nil {
		return err
	}
	b.Write(data)
	b.WriteByte('\n')
	return nil
}

func mirrorUsageFromMessage(msg agentcore.AssistantMessage) *mirrorUsage {
	if msg.Usage == nil {
		return nil
	}
	u := msg.Usage
	input := u.InputTokens
	if msg.API == "anthropic" {
		input -= u.CacheReadTokens + u.CacheWriteTokens
	} else {
		input -= u.CacheReadTokens
	}
	if input < 0 {
		input = 0
	}
	return &mirrorUsage{
		InputTokens:              input,
		OutputTokens:             u.OutputTokens,
		CacheCreationInputTokens: u.CacheWriteTokens,
		CacheReadInputTokens:     u.CacheReadTokens,
	}
}
