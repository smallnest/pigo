package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
)

const swarmToolDescription = "Coordinate a multi-agent swarm (actions: add, send, status, models, model, wait, kill, title, board). Workers may use different LLMs and isolated git worktrees."

var swarmToolSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["add", "send", "status", "models", "model", "wait", "kill", "title", "board"],
      "description": "Swarm action."
    },
    "name": {
      "type": "string",
      "description": "Worker name, group base, or 'all'."
    },
    "brief": {
      "type": "string",
      "description": "Assignment for add."
    },
    "message": {
      "type": "string",
      "description": "Message for send."
    },
    "model": {
      "type": "string",
      "description": "Model id, alias, connection, <conn>:<model>, or '<spec> @<effort>'."
    },
    "models": {
      "type": "array",
      "items": {"type": "string"},
      "description": "One worker per model for add."
    },
    "provider": {
      "type": "string",
      "description": "Provider or connection name."
    },
    "connection": {
      "type": "string",
      "description": "Named config connection."
    },
    "thinking_level": {
      "type": "string",
      "description": "off|minimal|low|medium|high|xhigh|max."
    },
    "workspace": {
      "type": "string",
      "enum": ["inherit", "worktree", "share", "branch"],
      "description": "Isolation mode (default inherit)."
    },
    "n": {
      "type": "integer",
      "description": "Copy count for add."
    },
    "tasks": {
      "type": "array",
      "items": {"type": "string"},
      "description": "Per-worker task slices for add."
    },
    "wait": {
      "type": "boolean",
      "description": "Wait for completion (default true)."
    },
    "title": {
      "type": "string",
      "description": "Swarm title."
    },
    "limit": {
      "type": "integer",
      "description": "Max board entries."
    }
  },
  "required": ["action"],
  "additionalProperties": false
}`)

// SwarmTool exposes swarm.Manager to the main (coordinator) agent.
type SwarmTool struct {
	mgr *Manager
}

// Manager returns the backing swarm manager.
func (t *SwarmTool) Manager() *Manager { return t.mgr }

func (t *SwarmTool) Name() string { return "swarm" }

func (t *SwarmTool) Description() string { return swarmToolDescription }

func (t *SwarmTool) Schema() json.RawMessage { return swarmToolSchema }

func (t *SwarmTool) ExecutionMode() agentcore.ToolExecutionMode {
	return agentcore.ToolExecutionParallel
}

type swarmToolArgs struct {
	Action        string   `json:"action"`
	Name          string   `json:"name,omitempty"`
	Brief         string   `json:"brief,omitempty"`
	Message       string   `json:"message,omitempty"`
	Model         string   `json:"model,omitempty"`
	Models        []string `json:"models,omitempty"`
	Provider      string   `json:"provider,omitempty"`
	Connection    string   `json:"connection,omitempty"`
	ThinkingLevel string   `json:"thinking_level,omitempty"`
	Workspace     string   `json:"workspace,omitempty"`
	N             int      `json:"n,omitempty"`
	Tasks         []string `json:"tasks,omitempty"`
	Wait          *bool    `json:"wait,omitempty"`
	Title         string   `json:"title,omitempty"`
	Limit         int      `json:"limit,omitempty"`
}

func (t *SwarmTool) Execute(ctx context.Context, id string, raw json.RawMessage, _ agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
	var a swarmToolArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return agentcore.AgentToolResult{}, fmt.Errorf("swarm: decode args: %w", err)
		}
	}
	switch strings.ToLower(strings.TrimSpace(a.Action)) {
	case "add":
		results, err := t.mgr.Add(ctx, id, AddRequest{
			Name:          a.Name,
			Brief:         a.Brief,
			Model:         a.Model,
			Models:        a.Models,
			Provider:      a.Provider,
			Connection:    a.Connection,
			ThinkingLevel: a.ThinkingLevel,
			Workspace:     a.Workspace,
			N:             a.N,
			Tasks:         a.Tasks,
			Wait:          a.Wait,
		})
		if err != nil {
			return agentcore.AgentToolResult{}, fmt.Errorf("swarm add: %w", err)
		}
		return textResult(formatWorkerResults(results)), nil

	case "send":
		wait := a.Wait == nil || *a.Wait
		res, err := t.mgr.Send(ctx, id, a.Name, a.Message, wait)
		if err != nil {
			return agentcore.AgentToolResult{}, fmt.Errorf("swarm send: %w", err)
		}
		return textResult(formatWorkerResults([]WorkerResult{res})), nil

	case "status":
		return textResult(t.mgr.FormatStatus()), nil

	case "models":
		return textResult(t.mgr.Resolver().FormatCatalog(t.mgr.DefaultModel())), nil

	case "model":
		switched, err := t.mgr.SwitchModel(a.Name, ModelRequest{
			Model:         a.Model,
			Provider:      a.Provider,
			Connection:    a.Connection,
			ThinkingLevel: a.ThinkingLevel,
		})
		if err != nil {
			return agentcore.AgentToolResult{}, fmt.Errorf("swarm model: %w", err)
		}
		var b strings.Builder
		for i, s := range switched {
			if i > 0 {
				b.WriteByte('\n')
			}
			fmt.Fprintf(&b, "%s: %s -> %s (provider: %s)", s.Name, s.OldModel, s.NewModel, s.Provider)
		}
		return textResult(b.String()), nil

	case "wait":
		results, err := t.mgr.Wait(ctx, a.Name)
		if err != nil {
			return agentcore.AgentToolResult{}, fmt.Errorf("swarm wait: %w", err)
		}
		if len(results) == 0 {
			return textResult("no active workers to wait on"), nil
		}
		return textResult(formatWorkerResults(results)), nil

	case "kill":
		notes, err := t.mgr.Kill(a.Name)
		if err != nil {
			return agentcore.AgentToolResult{}, fmt.Errorf("swarm kill: %w", err)
		}
		if len(notes) == 0 {
			return textResult("no matching workers"), nil
		}
		return textResult(strings.Join(notes, "\n")), nil

	case "title":
		t.mgr.SetTitle(a.Title)
		return textResult("swarm title set to: " + t.mgr.Title()), nil

	case "board":
		return textResult(t.mgr.FormatBoard(a.Limit)), nil

	default:
		return agentcore.AgentToolResult{}, fmt.Errorf("swarm: unknown action %q (want add|send|status|models|model|wait|kill|title|board)", a.Action)
	}
}

func formatWorkerResults(results []WorkerResult) string {
	var b strings.Builder
	for i, r := range results {
		if i > 0 {
			b.WriteString("\n\n---\n\n")
		}
		fmt.Fprintf(&b, "[%s] state=%s model=%s elapsed=%s", r.Name, r.State, r.Model, r.Elapsed.Round(time.Millisecond))
		if r.Provider != "" {
			fmt.Fprintf(&b, " provider=%s", r.Provider)
		}
		if r.Workspace == WorkspaceWorktree && r.WorkDir != "" {
			fmt.Fprintf(&b, "\nworktree=%s branch=%s status=%s", r.WorkDir, r.Branch, firstNonEmpty(r.WorktreeSummary, "active"))
		}
		if r.Error != "" {
			fmt.Fprintf(&b, "\nerror: %s", r.Error)
		}
		if r.Output != "" {
			fmt.Fprintf(&b, "\n%s", r.Output)
		}
	}
	return b.String()
}

func textResult(s string) agentcore.AgentToolResult {
	return agentcore.AgentToolResult{Content: agentcore.ContentList{agentcore.NewTextContent(s)}}
}

// BoardTool lets a swarm worker read or post messages on the shared board.
type BoardTool struct {
	mgr  *Manager
	self string
}

var boardToolSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["read", "post"],
      "description": "Read recent board entries or post a note for peers/coordinator."
    },
    "to": {
      "type": "string",
      "description": "Optional recipient worker name (or 'coordinator' / 'all')."
    },
    "content": {
      "type": "string",
      "description": "Message content for action='post'."
    },
    "limit": {
      "type": "integer",
      "description": "Maximum entries to return for action='read' (default 20)."
    }
  },
  "required": ["action"],
  "additionalProperties": false
}`)

func (t *BoardTool) Name() string { return "swarm_board" }

func (t *BoardTool) Description() string {
	return "Read or post concise updates on the swarm's shared message board."
}

func (t *BoardTool) Schema() json.RawMessage { return boardToolSchema }

func (t *BoardTool) ExecutionMode() agentcore.ToolExecutionMode {
	return agentcore.ToolExecutionParallel
}

type boardToolArgs struct {
	Action  string `json:"action"`
	To      string `json:"to,omitempty"`
	Content string `json:"content,omitempty"`
	Limit   int    `json:"limit,omitempty"`
}

func (t *BoardTool) Execute(_ context.Context, _ string, raw json.RawMessage, _ agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
	var a boardToolArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return agentcore.AgentToolResult{}, fmt.Errorf("swarm_board: decode args: %w", err)
		}
	}
	switch strings.ToLower(strings.TrimSpace(a.Action)) {
	case "read":
		limit := a.Limit
		if limit <= 0 {
			limit = 20
		}
		return textResult(t.mgr.FormatBoard(limit)), nil
	case "post":
		if strings.TrimSpace(a.Content) == "" {
			return agentcore.AgentToolResult{}, fmt.Errorf("swarm_board post: empty content")
		}
		e := t.mgr.PostBoard(t.self, firstNonEmpty(a.To, "all"), "note", a.Content)
		return textResult(fmt.Sprintf("posted #%d", e.Seq)), nil
	default:
		return agentcore.AgentToolResult{}, fmt.Errorf("swarm_board: unknown action %q (want read|post)", a.Action)
	}
}
