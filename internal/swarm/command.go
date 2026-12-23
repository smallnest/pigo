package swarm

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/smallnest/pigo/internal/runtime"
)

// CommandKind classifies a parsed /swarm invocation.
type CommandKind int

const (
	CmdStatus CommandKind = iota
	CmdModels
	CmdModel
	CmdBoard
	CmdKill
	CmdReset
	CmdHelp
	CmdLaunch
)

// ParsedCommand is the structured result of parsing `/swarm <args>`.
type ParsedCommand struct {
	Kind           CommandKind
	Target         string
	Model          string
	Models         []string
	Workers        int
	Worktree       bool
	MaxConcurrency int
	ThinkingLevel  string
	Goal           string
	BoardAction    string // "" (view), "post", "clear"
	BoardLimit     int
	BoardFrom      string
	BoardKind      string
	BoardTo        string
	BoardMessage   string
}

// ParseCommand parses the argument string following `/swarm`.
func ParseCommand(args string) (ParsedCommand, error) {
	tokens, err := runtime.SplitArgs(strings.TrimSpace(args))
	if err != nil {
		return ParsedCommand{}, fmt.Errorf("parse /swarm args: %w", err)
	}
	if len(tokens) == 0 {
		return ParsedCommand{Kind: CmdStatus}, nil
	}
	switch strings.ToLower(tokens[0]) {
	case "status":
		return ParsedCommand{Kind: CmdStatus}, nil
	case "models":
		return ParsedCommand{Kind: CmdModels}, nil
	case "model":
		return ParsedCommand{Kind: CmdModel, Target: strings.TrimSpace(strings.Join(tokens[1:], " "))}, nil
	case "board":
		return parseBoardCommand(tokens[1:])
	case "kill":
		target := "all"
		if len(tokens) > 1 {
			target = tokens[1]
		}
		return ParsedCommand{Kind: CmdKill, Target: target}, nil
	case "reset":
		return ParsedCommand{Kind: CmdReset}, nil
	case "help", "-h", "--help":
		return ParsedCommand{Kind: CmdHelp}, nil
	}

	cmd := ParsedCommand{Kind: CmdLaunch}
	var goalParts []string
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "--" {
			goalParts = append(goalParts, tokens[i+1:]...)
			break
		}
		switch {
		case tok == "--model" || tok == "-m":
			if i+1 >= len(tokens) {
				return ParsedCommand{}, fmt.Errorf("%s requires a value", tok)
			}
			i++
			cmd.Model = tokens[i]
		case strings.HasPrefix(tok, "--model="):
			cmd.Model = strings.TrimPrefix(tok, "--model=")
		case tok == "--models":
			if i+1 >= len(tokens) {
				return ParsedCommand{}, fmt.Errorf("--models requires a comma-separated list")
			}
			i++
			cmd.Models = splitCSV(tokens[i])
		case strings.HasPrefix(tok, "--models="):
			cmd.Models = splitCSV(strings.TrimPrefix(tok, "--models="))
		case tok == "--workers" || tok == "-n":
			if i+1 >= len(tokens) {
				return ParsedCommand{}, fmt.Errorf("%s requires an integer", tok)
			}
			i++
			n, convErr := strconv.Atoi(tokens[i])
			if convErr != nil || n < 1 {
				return ParsedCommand{}, fmt.Errorf("invalid %s value %q (want positive integer)", tok, tokens[i])
			}
			cmd.Workers = n
		case strings.HasPrefix(tok, "--workers="):
			raw := strings.TrimPrefix(tok, "--workers=")
			n, convErr := strconv.Atoi(raw)
			if convErr != nil || n < 1 {
				return ParsedCommand{}, fmt.Errorf("invalid --workers value %q (want positive integer)", raw)
			}
			cmd.Workers = n
		case tok == "--worktree" || tok == "-w":
			cmd.Worktree = true
		case tok == "--max-concurrency":
			if i+1 >= len(tokens) {
				return ParsedCommand{}, fmt.Errorf("--max-concurrency requires an integer")
			}
			i++
			n, convErr := strconv.Atoi(tokens[i])
			if convErr != nil || n < 1 {
				return ParsedCommand{}, fmt.Errorf("invalid --max-concurrency value %q (want positive integer)", tokens[i])
			}
			cmd.MaxConcurrency = n
		case tok == "--thinking":
			if i+1 >= len(tokens) {
				return ParsedCommand{}, fmt.Errorf("--thinking requires a level")
			}
			i++
			if _, err := parseThinkingLevel(tokens[i]); err != nil {
				return ParsedCommand{}, err
			}
			cmd.ThinkingLevel = tokens[i]
		case strings.HasPrefix(tok, "--thinking="):
			raw := strings.TrimPrefix(tok, "--thinking=")
			if _, err := parseThinkingLevel(raw); err != nil {
				return ParsedCommand{}, err
			}
			cmd.ThinkingLevel = raw
		case strings.HasPrefix(tok, "-"):
			return ParsedCommand{}, fmt.Errorf("unknown /swarm flag %q (run /swarm help)", tok)
		default:
			goalParts = append(goalParts, tok)
		}
	}
	cmd.Goal = strings.TrimSpace(strings.Join(goalParts, " "))
	if cmd.Goal == "" {
		return ParsedCommand{}, fmt.Errorf("/swarm launch requires a goal (run /swarm help)")
	}
	return cmd, nil
}

// ExecuteCommand executes a /swarm slash command against mgr and returns
// (message, prompt, err). When err is non-nil the command failed validation or
// execution; when prompt is empty no coordinator turn is started.
func ExecuteCommand(mgr *Manager, args string) (message, prompt string, err error) {
	if mgr == nil {
		return "", "", fmt.Errorf("swarm unavailable: tools are disabled or disallowed")
	}
	cmd, err := ParseCommand(args)
	if err != nil {
		return "", "", fmt.Errorf("swarm: %w", err)
	}
	switch cmd.Kind {
	case CmdHelp:
		return swarmHelpText(), "", nil
	case CmdStatus:
		return mgr.FormatStatus(), "", nil
	case CmdModels:
		return mgr.Resolver().FormatCatalog(mgr.DefaultModel()), "", nil
	case CmdModel:
		if cmd.Target == "" {
			def := firstNonEmpty(mgr.DefaultModel(), "inherit (uses main model)")
			return fmt.Sprintf("swarm default worker model: %s\nset with /swarm model <id|alias|connection|connection:model|inherit>", def), "", nil
		}
		resolved, err := mgr.SetDefaultModel(cmd.Target)
		if err != nil {
			return "", "", fmt.Errorf("swarm model: %w", err)
		}
		if mgr.DefaultModel() == "" {
			return fmt.Sprintf("swarm default worker model cleared (inherits main model: %s)", resolved.Display()), "", nil
		}
		return fmt.Sprintf("swarm default worker model set to %s (provider: %s)", resolved.Display(), resolved.ProviderName), "", nil
	case CmdBoard:
		switch cmd.BoardAction {
		case "clear":
			mgr.ClearBoard()
			return "swarm board cleared", "", nil
		case "post":
			to := firstNonEmpty(cmd.BoardTo, "all")
			e := mgr.PostBoard("user", to, "note", cmd.BoardMessage)
			return fmt.Sprintf("posted #%d to %s", e.Seq, e.To), "", nil
		default:
			limit := cmd.BoardLimit
			if limit <= 0 {
				limit = 30
			}
			return mgr.FormatBoardFiltered(BoardFilter{
				Limit: limit,
				From:  cmd.BoardFrom,
				Kind:  cmd.BoardKind,
			}), "", nil
		}
	case CmdKill:
		notes, err := mgr.Kill(cmd.Target)
		if err != nil {
			return "", "", fmt.Errorf("swarm kill: %w", err)
		}
		if len(notes) == 0 {
			return "no matching workers", "", nil
		}
		return strings.Join(notes, "\n"), "", nil
	case CmdReset:
		mgr.Reset()
		return "swarm reset (roster and board cleared)", "", nil
	case CmdLaunch:
		// Validate explicit model selections before handing off to the coordinator.
		if cmd.Model != "" {
			if _, err := mgr.Resolver().Resolve(ModelRequest{Model: cmd.Model, ThinkingLevel: cmd.ThinkingLevel}); err != nil {
				return "", "", fmt.Errorf("swarm: %w", err)
			}
		}
		for _, m := range cmd.Models {
			if _, err := mgr.Resolver().Resolve(ModelRequest{Model: m, ThinkingLevel: cmd.ThinkingLevel}); err != nil {
				return "", "", fmt.Errorf("swarm: %w", err)
			}
		}
		return buildLaunchNotice(cmd), buildCoordinatorPrompt(mgr, cmd), nil
	default:
		return "", "", fmt.Errorf("swarm: unhandled command")
	}
}

// RegisterCommand installs the `/swarm` hybrid built-in slash command on reg.
func RegisterCommand(reg *runtime.SlashRegistry, mgr *Manager) {
	if reg == nil {
		return
	}
	reg.AddBuiltin(runtime.SlashCommand{
		Name:         "swarm",
		ArgumentHint: "[status|models|model|board|kill|reset|<goal>]",
		Description:  "orchestrate multi-agent swarm workers with independent LLMs and optional git worktrees",
		Run: func(args string) (string, string) {
			msg, prompt, err := ExecuteCommand(mgr, args)
			if err != nil {
				return err.Error(), ""
			}
			return msg, prompt
		},
	})
}

func buildLaunchNotice(cmd ParsedCommand) string {
	var parts []string
	if len(cmd.Models) > 0 {
		parts = append(parts, "models="+strings.Join(cmd.Models, ","))
	} else if cmd.Model != "" {
		parts = append(parts, "model="+cmd.Model)
	}
	if cmd.Workers > 0 {
		parts = append(parts, fmt.Sprintf("workers=%d", cmd.Workers))
	}
	if cmd.Worktree {
		parts = append(parts, "workspace=worktree")
	}
	if cmd.ThinkingLevel != "" {
		parts = append(parts, "thinking="+cmd.ThinkingLevel)
	}
	if len(parts) == 0 {
		return "starting swarm coordinator…"
	}
	return fmt.Sprintf("starting swarm coordinator (%s)…", strings.Join(parts, ", "))
}

func buildCoordinatorPrompt(mgr *Manager, cmd ParsedCommand) string {
	var b strings.Builder
	b.WriteString("You are the swarm coordinator. Run the following goal using the `swarm` tool.\n\n")
	fmt.Fprintf(&b, "Goal:\n%s\n\n", cmd.Goal)
	b.WriteString("Protocol:\n")
	b.WriteString("1. Frame: set a short title with `swarm` action=\"title\". Break the goal into disjoint slices (or a multi-model race/panel when multiple models are requested). Assign a clear, self-contained brief to every worker.\n")
	b.WriteString("2. Fan out: call `swarm` action=\"add\" to spawn workers in parallel. Use `workspace=\"worktree\"` whenever workers edit files concurrently. Workers can run on different LLMs via `model`, `models`, `connection`, `provider`, or `thinking_level`.\n")
	b.WriteString("3. Aggregate: inspect worker results (and `board` / `status` if needed). Use `send` to follow up with a waiting worker or `model` to switch a waiting worker to another LLM for a second pass or review.\n")
	b.WriteString("4. Report: produce one concise consolidated summary with per-worker outcomes, models used, worktree branches (if any), and any remaining risks or open items.\n")

	var directives []string
	if len(cmd.Models) > 0 {
		directives = append(directives, fmt.Sprintf("Use `models: %q` to compare/run workers across these LLMs.", cmd.Models))
	} else if cmd.Model != "" {
		directives = append(directives, fmt.Sprintf("Use `model: %q` for spawned workers unless a specific slice warrants another model.", cmd.Model))
	}
	if cmd.Workers > 0 {
		directives = append(directives, fmt.Sprintf("Target %d worker(s).", cmd.Workers))
	}
	if cmd.Worktree {
		directives = append(directives, "Use `workspace: \"worktree\"` so every worker edits in an isolated git worktree.")
	}
	if cmd.ThinkingLevel != "" {
		directives = append(directives, fmt.Sprintf("Pass `thinking_level: %q` to spawned workers.", cmd.ThinkingLevel))
	}
	if cmd.MaxConcurrency > 0 {
		directives = append(directives, fmt.Sprintf("Keep at most %d workers running concurrently.", cmd.MaxConcurrency))
	}
	if len(directives) > 0 {
		b.WriteString("\nDirectives:\n")
		for _, d := range directives {
			b.WriteString("- " + d + "\n")
		}
	}

	b.WriteString("\nAvailable LLMs:\n")
	b.WriteString(mgr.Resolver().FormatCatalog(mgr.DefaultModel()))
	return b.String()
}

func swarmHelpText() string {
	return strings.TrimSpace(`
/swarm commands:
  /swarm                             show swarm roster and default worker model
  /swarm status                      show swarm roster and default worker model
  /swarm models                      list main model, aliases, connections, and ready providers
  /swarm model [spec|inherit]        view or set default worker model (id, alias, connection, connection:model, @effort)
  /swarm board                       open live swarm board (TUI) or show recent entries
  /swarm board [N] [--from <name>] [--kind <kind>]
                                     filter recent shared message board entries
  /swarm board post [--to <t>|@t] <msg>
                                     post a note onto the shared board
  /swarm board clear                 clear board messages (keep workers)
  /swarm kill [name|all]             stop worker(s) (default: all)
  /swarm reset                       stop all workers and clear roster/board
  /swarm [flags] <goal>              launch the swarm coordinator

launch flags:
  -m, --model <spec>                 default LLM for this swarm's workers
      --models <m1,m2,...>           multi-model panel/race (comma-separated)
  -n, --workers <N>                  target worker count
  -w, --worktree                     isolate each worker in its own git worktree
      --max-concurrency <K>          advisory concurrency limit for coordinator
      --thinking <level>             off|minimal|low|medium|high|xhigh|max
`)
}

func parseBoardCommand(tokens []string) (ParsedCommand, error) {
	cmd := ParsedCommand{Kind: CmdBoard}
	if len(tokens) == 0 {
		return cmd, nil
	}
	switch strings.ToLower(tokens[0]) {
	case "clear":
		cmd.BoardAction = "clear"
		return cmd, nil
	case "post":
		cmd.BoardAction = "post"
		cmd.BoardTo = "all"
		rest := tokens[1:]
		var msgParts []string
		for i := 0; i < len(rest); i++ {
			tok := rest[i]
			if tok == "--" {
				msgParts = append(msgParts, rest[i+1:]...)
				break
			}
			switch {
			case tok == "--to":
				if i+1 >= len(rest) {
					return ParsedCommand{}, fmt.Errorf("board post --to requires a target")
				}
				i++
				cmd.BoardTo = strings.TrimPrefix(rest[i], "@")
			case strings.HasPrefix(tok, "--to="):
				cmd.BoardTo = strings.TrimPrefix(strings.TrimPrefix(tok, "--to="), "@")
			case len(msgParts) == 0 && strings.HasPrefix(tok, "@") && len(tok) > 1:
				cmd.BoardTo = strings.TrimPrefix(tok, "@")
			case strings.HasPrefix(tok, "-"):
				return ParsedCommand{}, fmt.Errorf("unknown /swarm board post flag %q", tok)
			default:
				msgParts = append(msgParts, tok)
			}
		}
		cmd.BoardMessage = strings.TrimSpace(strings.Join(msgParts, " "))
		if cmd.BoardMessage == "" {
			return ParsedCommand{}, fmt.Errorf("/swarm board post requires a message")
		}
		return cmd, nil
	}
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		switch {
		case tok == "--from":
			if i+1 >= len(tokens) {
				return ParsedCommand{}, fmt.Errorf("board --from requires a worker name")
			}
			i++
			cmd.BoardFrom = tokens[i]
		case strings.HasPrefix(tok, "--from="):
			cmd.BoardFrom = strings.TrimPrefix(tok, "--from=")
		case tok == "--kind":
			if i+1 >= len(tokens) {
				return ParsedCommand{}, fmt.Errorf("board --kind requires a kind")
			}
			i++
			cmd.BoardKind = tokens[i]
		case strings.HasPrefix(tok, "--kind="):
			cmd.BoardKind = strings.TrimPrefix(tok, "--kind=")
		case tok == "--limit" || tok == "-n":
			if i+1 >= len(tokens) {
				return ParsedCommand{}, fmt.Errorf("board %s requires a positive integer", tok)
			}
			i++
			n, convErr := strconv.Atoi(tokens[i])
			if convErr != nil || n < 1 {
				return ParsedCommand{}, fmt.Errorf("invalid board %s value %q (want positive integer)", tok, tokens[i])
			}
			cmd.BoardLimit = n
		case strings.HasPrefix(tok, "--limit="):
			raw := strings.TrimPrefix(tok, "--limit=")
			n, convErr := strconv.Atoi(raw)
			if convErr != nil || n < 1 {
				return ParsedCommand{}, fmt.Errorf("invalid board --limit value %q (want positive integer)", raw)
			}
			cmd.BoardLimit = n
		case strings.HasPrefix(tok, "-"):
			return ParsedCommand{}, fmt.Errorf("unknown /swarm board flag %q (run /swarm help)", tok)
		default:
			n, convErr := strconv.Atoi(tok)
			if convErr != nil || n < 1 {
				return ParsedCommand{}, fmt.Errorf("unknown /swarm board argument %q (want limit, post, or clear)", tok)
			}
			cmd.BoardLimit = n
		}
	}
	return cmd, nil
}

func splitCSV(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if t := strings.TrimSpace(part); t != "" {
			out = append(out, t)
		}
	}
	return out
}
