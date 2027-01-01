// Command pigo is the CLI entry point for the pigo agent. It parses flags,
// overlays config.toml, and dispatches to one of the run modes — interactive
// REPL, headless print, session listing, or the internal sub-agent RPC server:
//
//	pigo                                          # interactive REPL (on a TTY)
//	pigo -p "read README and summarize"           # print mode: final text
//	pigo -p "..." --output-format stream-json      # line-delimited JSON events
//	pigo install <pkg> | list | uninstall | update # package management
//
// The provider is resolved from --model against the built-in OpenAI-compatible
// gateways (OpenRouter by default, Ollama for local models), with the API key
// taken from the environment. The process exit code reflects success (0) or
// failure (1), so the command composes cleanly in pipelines. All run-assembly,
// REPL, headless, and config logic lives under internal/cli/*; this file keeps
// only flag parsing (cliOptions), config overlay (applyFileConfig), and the
// dispatch seam that wires those subpackages together.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	flag "github.com/spf13/pflag"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli"
	"github.com/smallnest/pigo/internal/cli/behaviorcmd"
	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/cli/doctorcmd"
	"github.com/smallnest/pigo/internal/cli/headless"
	"github.com/smallnest/pigo/internal/cli/initcmd"
	"github.com/smallnest/pigo/internal/cli/pkgcmd"
	"github.com/smallnest/pigo/internal/cli/providercmd"
	"github.com/smallnest/pigo/internal/cli/repl"
	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/cli/sessioncmd"
	"github.com/smallnest/pigo/internal/cli/subagentscmd"
	"github.com/smallnest/pigo/internal/cli/tui"
	"github.com/smallnest/pigo/internal/cli/ui"
	"github.com/smallnest/pigo/internal/cli/verifycmd"
	"github.com/smallnest/pigo/internal/dream"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/selfupdate"
	"github.com/smallnest/pigo/internal/session"
	"github.com/smallnest/pigo/internal/swarm"
	"github.com/smallnest/pigo/internal/webhook"
)

// Build metadata, injected at release time via -ldflags by goreleaser
// (see .goreleaser.yaml). They keep their default values for `go build`/
// `go run` from source, so `pigo --version` still works without a release build.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

// cliOptions is the parsed command line, produced by main() and consumed by
// dispatch. Separating parse from dispatch makes the dispatch logic testable
// without touching the global flag set.
type cliOptions struct {
	prompt   string
	model    string
	baseURL  string
	apiKey   string
	protocol string
	// provider, when non-empty, selects a built-in provider by name from the
	// registry (mirrors pi's provider selection): provider.ResolveProvider then builds the
	// matching wire driver using the provider's default base URL, protocol, and
	// API-key env var, ignoring the model-id heuristics.
	provider        string
	connection      string
	contextWindow   int
	maxOutputTokens int
	serviceTier     string
	outputFmt       string
	noTools         bool
	listSessions    bool
	// GitHub review webhook mode (--github-review, issue #567): run an isolated
	// webhook listener that turns PR ready-for-review events into read-only
	// review sessions.
	githubReview           bool
	githubWebhookSecretEnv string
	githubWebhookAddr      string
	githubWebhookRepo      string
	resumeID               string
	// sessionID pins the id of a new session (--session-id), like Claude Code
	// and Pi. It cannot be combined with --resume/--continue/--fork-session.
	sessionID    string
	continueLast bool
	// resumePicker is true when --resume was passed without a value, selecting
	// the interactive session picker.
	resumePicker bool
	// name optionally names the session created or resumed (--name). Resuming by
	// a name later uses --resume <name>.
	name string
	// forkSession copies a resumed session into a new id instead of appending to
	// the original (--fork-session, combined with --resume/--continue).
	forkSession bool
	// explicit records which flags were passed on the command line, so session
	// runtime config can take precedence over config.toml but never over explicit
	// CLI flags (CLI > resumed session > config.toml > defaults).
	explicit map[string]bool
	// approve grants the launch directory session-level trust up front (mirrors pi's
	// --approve/-a): the first-launch trust prompt is skipped and side-effect
	// tools (bash/write/edit) run without per-call confirmation for this run.
	approve bool
	// noSkills disables skill discovery (mirrors pi's --no-skills): skills under
	// ~/.agents/skills are not loaded as /skill-name commands.
	noSkills bool
	// systemPrompt, when non-empty, replaces the default coding-assistant base
	// instruction (mirrors pi's --system-prompt). The environment block and
	// AGENTS.md injection still apply on top of it.
	systemPrompt string
	// appendSystemPrompt holds --append-system-prompt values (mirrors pi, repeatable):
	// each is a path to a file whose contents are appended, or literal text when
	// it is not an existing file. Appended after the base prompt and AGENTS.md.
	appendSystemPrompt []string
	// configPrompts holds prompt-template paths from the config.toml `prompts`
	// array (settings tier); each is a file or directory loaded non-recursively.
	// Populated by applyFileConfig; empty when the config omits `prompts`.
	configPrompts []string
	// promptTemplates holds --prompt-template paths (CLI tier, repeatable); each
	// is a file or directory loaded non-recursively.
	promptTemplates []string
	// noPromptTemplates disables all prompt-template discovery (global, project,
	// settings, CLI); built-in slash commands are unaffected. Independent of
	// --no-skills.
	noPromptTemplates bool
	// subagentRPC selects the process-isolated sub-agent server mode (US-019,
	// #135): pigo reads JSON-RPC sub-agent run requests from stdin and writes
	// results to stdout. Internal, used by SubAgentTool's process mode.
	subagentRPC bool
	// dream, when set, runs the process-isolated memory-consolidation pass and
	// exits: pigo enumerates + consolidates the global/project memory scope, emits
	// a single-line Report JSON on stdout, and exits 0/1. Internal, spawned by the
	// dream scheduler (and usable headlessly by scripts). See internal/dream and
	// SPEC §4.1/§4.2.
	dream bool
	// dreamDryRun pairs with --dream: analyze and report without writing files or
	// updating dream state (the lock is still taken). SPEC §5.5 dry-run row.
	dreamDryRun bool
	// thinkingLevel, when non-empty, is the --thinking-level flag: the reasoning
	// effort for requests (off|minimal|low|medium|high|xhigh|max). It is the highest-
	// precedence layer in resolveThinkingLevel, overriding PIGO_THINKING_LEVEL, the
	// config files, and the built-in default (medium).
	thinkingLevel string
	// showVersion prints build metadata (version/commit/date, injected at release
	// time by goreleaser) and exits, without running the agent.
	showVersion bool
	// credentialRef is the config.toml `credential` value (issue #568): a named
	// reference into ~/.pigo/.credentials.yaml (0600). It resolves to opts.apiKey
	// when no --api-key / config api_key is present; the literal secret never
	// touches config files.
	credentialRef string
	// noTUI forces the line-based REPL instead of the full-screen TUI (US-001).
	// When set — or when stdout is not a TTY — the no-prompt path falls back to
	// repl.Run rather than launching tui.Run.
	noTUI bool
	// cwd, when non-empty, is the working directory pigo switches to before doing
	// anything else (matches the Claude Agent SDK's cwd option / git -C). Every
	// cwd-derived resolution — built-in tool file roots, project trust, hooks
	// project dir, .pigo/ project config, git info, the status-bar path — reads
	// os.Getwd(), so a single os.Chdir here makes all of them operate in the
	// given directory. This is what makes pigo usable as an SDK backend that can
	// be pointed at an arbitrary project root.
	cwd string
	// memory holds the resolved [memory]/[checkpoint]/[compaction] config tables
	// (defaults applied, string forms parsed). These have no CLI flags — the
	// config file is their only source — so applyFileConfig always populates this
	// (defaults when the tables are absent) for downstream memory/checkpoint/
	// compaction wiring to consume. See config.MemorySettings.
	memory config.MemorySettings
	// dreamCfg is the resolved [dream] configuration (enabled / interval /
	// recent-sessions / model), populated by applyFileConfig from the [dream]
	// table with defaults applied. Interactive startup triggers consume it.
	dreamCfg dream.Config
	// fileCfg retains the loaded config.toml so dream model overrides can resolve
	// named connections, providers, and [swarm.models] aliases.
	fileCfg config.FileConfig
	// autoRecap enables background session recaps in the TUI after each finished
	// turn. It is populated by applyFileConfig from [recap] enabled and defaults
	// to true; manual /recap is unaffected.
	autoRecap bool
	// autoRecapIdle is how long the model must stay idle after a finished turn
	// before an automatic recap fires. It is populated by applyFileConfig from
	// [recap] idle_seconds and defaults to config.DefaultRecapIdleSeconds.
	autoRecapIdle time.Duration
	// theme selects the TUI color theme (auto|dark|light|dark-colorblind|
	// light-colorblind|dark-ansi|light-ansi). Precedence: --theme > config.toml
	// > auto.
	theme string
	// showThinking controls whether the TUI transcript renders model
	// thinking/reasoning blocks; config.toml show_thinking (default true).
	showThinking bool
	// showToolCalls controls whether the TUI transcript renders tool-call cards
	// and tool activity; config.toml show_tool_calls (default true).
	showToolCalls bool
	// predictPrompt enables next-prompt prediction in the TUI input;
	// config.toml predict_prompt (default false).
	predictPrompt bool
	// statusLine is the resolved [status_line] table for the TUI's external
	// bottom status line command.
	statusLine config.StatusLineConfig
	// allowedTools and disallowedTools are the --allowed-tools/--disallowed-tools
	// values: the tool-level admission boundary for the run, filling the gap
	// between "all tools" and --no-tools. Each is repeatable and each value may be
	// comma-separated. Names match case-insensitively, and deny wins over allow
	// when a name appears on both sides (fail-closed). The boundary is enforced at
	// the tool-registration layer in run.SetupEnv, strictly before the
	// BeforeToolCall confirmation gate, so --approve waives confirmation prompts
	// but can never widen the boundary.
	toolProfile     string
	allowedTools    []string
	disallowedTools []string
	// features holds the resolved [semantic]/[workspace]/[review] switches
	// (CLI > config.toml > defaults). Zero-valued means all disabled.
	features config.ResolvedFeatures
	// Raw CLI flag targets for feature switches, merged over config.toml in
	// applyFileConfig/dispatch so explicit flags always win.
	flagSemantic    bool
	flagNoSemantic  bool
	flagWorkspace   string
	flagReview      bool
	flagReviewLevel string
}

// wasSet reports whether name was explicitly provided on the command line.
func (o cliOptions) wasSet(name string) bool {
	return o.explicit != nil && o.explicit[name]
}

// resumePickerSentinel is substituted for a bare --resume/-r so pflag (which
// otherwise requires a value) preserves the "open the picker" intent.
const resumePickerSentinel = "\x00pigo-resume-picker\x00"

// preprocessResumeArgs rewrites a bare --resume/-r (at the end of argv or
// followed by another flag) into --resume=<sentinel>, leaving --resume <value>
// untouched so a session id, name, or path is consumed normally. It consults fs
// so a value position belonging to another flag (e.g. -p --resume) is never
// mistaken for the --resume option.
func preprocessResumeArgs(fs *flag.FlagSet, args []string) []string {
	out := make([]string, 0, len(args)+1)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			out = append(out, args[i:]...)
			break
		}
		if a == "-" || !strings.HasPrefix(a, "-") {
			out = append(out, a)
			continue
		}
		if strings.HasPrefix(a, "--") {
			name := strings.TrimPrefix(a, "--")
			hasValue := false
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				name = name[:eq]
				hasValue = true
			}
			f := fs.Lookup(name)
			if f == nil {
				out = append(out, a)
				continue
			}
			if name == "resume" && !hasValue && (i+1 >= len(args) || strings.HasPrefix(args[i+1], "-")) {
				out = append(out, "--resume="+resumePickerSentinel)
				continue
			}
			out = append(out, a)
			if f.NoOptDefVal == "" && !hasValue && i+1 < len(args) {
				i++
				out = append(out, args[i])
			}
			continue
		}
		if a == "-r" {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				out = append(out, "--resume="+resumePickerSentinel)
				continue
			}
			out = append(out, a, args[i+1])
			i++
			continue
		}
		// Other shorthand flags: when the first letter names a value-taking
		// flag, skip its following value so it cannot be mistaken for --resume.
		name := strings.TrimPrefix(a, "-")
		out = append(out, a)
		if len(name) == 1 {
			if f := fs.ShorthandLookup(name); f != nil && f.NoOptDefVal == "" && i+1 < len(args) {
				i++
				out = append(out, args[i])
			}
		}
	}
	return out
}

// printSubcommandHelp writes the positional subcommand summary appended to
// the global `-h`/`--help` output. Subcommands are peeled off before pflag
// parsing, so pflag's own flag list cannot show them; this block documents
// them alongside the flags.
func printSubcommandHelp(w io.Writer) {
	fmt.Fprint(w, `Subcommands:
  init        guided setup for config.toml
  doctor      check and repair config.toml
  verify      run project checks (--base, --deep, --agent, --json, --strict)
  auto        plan, run or resume evidence-based engineering tasks
  bench       compare verification strategies on historical Go changes
  cause       analyze, minimize and explain a repair (analyze|minimize|explain)
  behavior    compare behavior and judge candidates (diff|bisect|shrink|capture|contract|compete|distinguish)
  provider    inspect provider connections (list|status|models|check)
  session     list or export stored sessions (list|export <session-id>)
  subagents   show sub-agent status snapshots (--json, --pane, --session)
  install     install a package, e.g. pigo install npm:<pkg>
  list        list installed packages
  uninstall   remove an installed package
  update      self-update pigo, or update a package when a name is given
`)
}

func main() {
	// Tell providers and the gateways in front of them who is asking: pigo
	// sends "pigo/<version>" as its User-Agent (magpie names the agent in its
	// usage by it). Recorded before any subcommand so every path sends it.
	provider.SetVersion(version)

	// Session subcommands (pigo session export|list, issue #570) dispatch early
	// like the package-management ones: they are standalone actions that never
	// touch the interactive/headless flag surface.
	if len(os.Args) > 1 && os.Args[1] == "auto" {
		os.Exit(behaviorcmd.RunAuto(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "bench" {
		os.Exit(behaviorcmd.RunBench(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "cause" {
		os.Exit(behaviorcmd.RunCause(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "behavior" {
		os.Exit(behaviorcmd.Run(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "verify" {
		os.Exit(verifycmd.Run(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "subagents" {
		os.Exit(subagentscmd.Run(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "session" {
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: pigo session export <session-id> [flags] | pigo session list")
			os.Exit(2)
		}
		os.Exit(sessioncmd.Run(os.Args[2], os.Args[3:], os.Stdout, os.Stderr))
	}

	// Package-management subcommands (pigo install|list|uninstall|update ...) are
	// positional and distinct from the flag-driven agent modes, so peel them off
	// before pflag parsing — the agent flags don't apply to them.
	if len(os.Args) > 1 && pkgcmd.Subcommands[os.Args[1]] {
		// `pigo update` routes by whether a positional package name follows it:
		// none — or flags-only, e.g. `pigo update --check` — is binary self-update
		// (#466: download the latest release and replace this binary); a package
		// name stays package-update (handled by pkgcmd). This is the US-003 dispatch
		// split, with updateIsSelfUpdate as the pure classifier so routing is
		// unit-testable (TestUpdateIsSelfUpdate).
		if os.Args[1] == "update" && updateIsSelfUpdate(os.Args[2:]) {
			os.Exit(selfupdate.Run(context.Background(), version, os.Stdout, os.Stderr))
		}
		os.Exit(pkgcmd.Run(os.Args[1], os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "provider" {
		os.Exit(providercmd.Run(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "init" {
		os.Exit(initcmd.Run(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "doctor" {
		os.Exit(doctorcmd.Run(os.Args[2:], os.Stdout, os.Stderr))
	}

	// Automatic TUI recap is on by default even when config.toml is absent or
	// malformed (a parse warning must not silently turn it off).
	opts := cliOptions{
		autoRecap:     true,
		autoRecapIdle: config.DefaultRecapIdleSeconds * time.Second,
		showThinking:  true,
		showToolCalls: true,
		features:      config.DefaultResolvedFeatures(),
	}
	flag.StringVarP(&opts.prompt, "print", "p", "", "prompt to run in headless print mode")
	flag.StringVarP(&opts.model, "model", "m", "openrouter/free", "model id to run against (a well-known model name like claude-opus-4-8 or deepseek-chat auto-selects its provider when --provider/--protocol/--base-url are unset)")
	flag.StringVarP(&opts.baseURL, "base-url", "u", "", "override provider base URL (e.g. local Ollama)")
	flag.StringVarP(&opts.apiKey, "api-key", "k", "", "API key for the resolved provider (overrides env/config; else <PROVIDER>_API_KEY)")
	flag.StringVarP(&opts.protocol, "protocol", "P", "", "force wire protocol for a custom endpoint: openai | anthropic (default: inferred from model id)")
	flag.StringVar(&opts.provider, "provider", "", "select a built-in provider by name (e.g. deepseek, minimax); uses its default base URL, protocol, and API-key env var (see --help provider list)")
	flag.StringVar(&opts.connection, "connection", "", "select a named provider connection from config.toml")
	flag.BoolVar(&opts.githubReview, "github-review", false, "run the isolated GitHub ready-for-review webhook (issue #567): PR draft→ready creates a read-only review session and runs it")
	flag.StringVar(&opts.githubWebhookSecretEnv, "github-webhook-secret-env", "PIGO_GITHUB_WEBHOOK_SECRET", "name of the env var holding the high-entropy GitHub webhook secret (credential reference; never the secret itself)")
	flag.StringVar(&opts.githubWebhookAddr, "github-webhook-addr", "127.0.0.1:3081", "listen address for the GitHub review webhook (put a TLS reverse proxy/tunnel in front; the endpoint is plain HTTP)")
	flag.StringVar(&opts.githubWebhookRepo, "github-webhook-repo", "", "restrict review to this repository (owner/name); empty accepts any repo")
	flag.StringVarP(&opts.outputFmt, "output-format", "o", "text", "output format: text | stream-json")
	flag.BoolVarP(&opts.noTools, "no-tools", "n", false, "disable the built-in file/shell tools")
	flag.StringVar(&opts.toolProfile, "tool-profile", "", "tool preset: full | coding | minimal | bash-only (overrides config.toml; --allowed-tools overrides the preset allowlist and --disallowed-tools always applies)")
	flag.StringArrayVar(&opts.allowedTools, "allowed-tools", nil, "restrict the model to these tools (repeatable, comma-separated, case-insensitive); empty means no restriction and --disallowed-tools wins on conflict")
	flag.StringArrayVar(&opts.disallowedTools, "disallowed-tools", nil, "remove these tools from the model's set (repeatable, comma-separated, case-insensitive); takes precedence over --allowed-tools")
	flag.BoolVarP(&opts.listSessions, "list-sessions", "l", false, "list stored interactive sessions and exit")
	flag.StringVarP(&opts.resumeID, "resume", "r", "", "resume a session by id, name, or transcript path; bare --resume opens the session picker")
	flag.StringVar(&opts.sessionID, "session-id", "", "use this ID for a new session (cannot be combined with --resume/--continue/--fork-session)")
	flag.BoolVarP(&opts.continueLast, "continue", "c", false, "resume the most recent session in the current project")
	flag.StringVar(&opts.name, "name", "", "name this session (resume later with --resume <name>)")
	flag.BoolVar(&opts.forkSession, "fork-session", false, "with --resume/--continue, copy the session to a new id and leave the original unchanged")
	flag.BoolVarP(&opts.approve, "approve", "a", false, "trust the working directory for this run: skip the first-launch trust prompt and run side-effect tools without per-call confirmation")
	flag.BoolVar(&opts.noSkills, "no-skills", false, "disable skill discovery (do not load skills under ~/.agents/skills as /skill-name commands)")
	flag.BoolVar(&opts.noPromptTemplates, "no-prompt-templates", false, "disable prompt-template discovery (do not load ~/.pigo/{commands,prompts}, .pigo/prompts, config prompts, or --prompt-template); built-in slash commands are unaffected")
	flag.StringVar(&opts.systemPrompt, "system-prompt", "", "system prompt to use instead of the default coding-assistant prompt (mirrors pi --system-prompt)")
	flag.StringArrayVar(&opts.appendSystemPrompt, "append-system-prompt", nil, "append text or file contents to the system prompt; repeatable (mirrors pi --append-system-prompt)")
	flag.StringArrayVar(&opts.promptTemplates, "prompt-template", nil, "load a prompt template from a file or directory (non-recursive); repeatable (mirrors pi --prompt-template)")
	flag.StringVar(&opts.thinkingLevel, "thinking-level", "", "reasoning effort: off|minimal|low|medium|high|xhigh|max (overrides PIGO_THINKING_LEVEL and config; default medium)")
	flag.BoolVar(&opts.subagentRPC, "subagent-rpc", false, "internal: run as a process-isolated sub-agent JSON-RPC server over stdio (US-019)")
	flag.BoolVar(&opts.dream, "dream", false, "internal: run a memory-consolidation pass over the global/project memory scope, emit a Report JSON on stdout, and exit (SPEC §4.1)")
	flag.BoolVar(&opts.dreamDryRun, "dream-dry-run", false, "internal: with --dream, analyze and report without writing files or updating dream state (SPEC §5.5)")
	flag.BoolVar(&opts.noTUI, "no-tui", false, "use the line-based REPL instead of the full-screen TUI")
	flag.StringVar(&opts.theme, "theme", "", "TUI color theme: auto | dark | light | dark-colorblind | light-colorblind | dark-ansi | light-ansi (overrides config.toml)")
	flag.BoolVar(&opts.flagSemantic, "semantic", false, "enable task-aware semantic context tools (overrides config.toml)")
	flag.BoolVar(&opts.flagNoSemantic, "no-semantic", false, "disable task-aware semantic context tools (overrides config.toml)")
	flag.StringVar(&opts.flagWorkspace, "workspace", "", "workspace isolation mode: direct | worktree (overrides config.toml)")
	flag.BoolVar(&opts.flagReview, "review", false, "enable automatic delivery verification gate for affected projects (overrides config.toml)")
	flag.StringVar(&opts.flagReviewLevel, "review-level", "", "verification depth for delivery gate: minimal | standard | thorough (overrides config.toml)")
	flag.StringVarP(&opts.cwd, "cwd", "C", "", "run as if pigo was started in this directory (matches the Claude Agent SDK's cwd; like git -C): tool file access, trust, hooks, and project config all resolve against it")
	flag.BoolVarP(&opts.showVersion, "version", "v", false, "print version information and exit")
	// Extend the default pflag usage with a "Supported providers" block so
	// `--help` documents the values accepted by --provider (name → env var →
	// default base URL → protocol). The list is derived from the provider
	// registry, so it never drifts from the code.
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprintf(out, "Usage of %s:\n", os.Args[0])
		printSubcommandHelp(out)
		fmt.Fprintln(out, "\nFlags:")
		flag.PrintDefaults()
		cli.PrintProviderHelp(out)
	}
	if err := flag.CommandLine.Parse(preprocessResumeArgs(flag.CommandLine, os.Args[1:])); err != nil {
		fmt.Fprintf(os.Stderr, "pigo: %v\n", err)
		os.Exit(2)
	}
	opts.explicit = make(map[string]bool, 32)
	flag.CommandLine.Visit(func(f *flag.Flag) { opts.explicit[f.Name] = true })
	if opts.resumeID == resumePickerSentinel {
		opts.resumeID = ""
		opts.resumePicker = true
	}
	if opts.explicit["resume"] && opts.resumeID == "" {
		opts.resumePicker = true
	}

	// --cwd switches the process working directory before anything cwd-derived is
	// resolved (tool roots, trust, hooks, project config, git info). Doing it here
	// — after parse, before config overlay and dispatch — means every downstream
	// os.Getwd() sees the requested directory, so pigo behaves as if it had been
	// launched there. A bad path is a usage error (exit 2) rather than a silent
	// fall-through to the original directory.
	if opts.cwd != "" {
		if err := os.Chdir(opts.cwd); err != nil {
			fmt.Fprintf(os.Stderr, "pigo: --cwd: %v\n", err)
			os.Exit(2)
		}
	}

	// Overlay ~/.config/pigo/config.toml: file values replace built-in defaults,
	// but any flag the user set on the command line still wins (CLI > file >
	// default). A malformed file warns but does not abort — defaults apply.
	if cfg, err := config.LoadFileConfig(config.FileConfigPath()); err != nil {
		fmt.Fprintf(os.Stderr, "pigo: %v\n", err)
	} else {
		applyFileConfig(&opts, cfg, flag.CommandLine.Changed)
	}

	// A bare provider name ("zai", "deepseek") means that provider's default
	// model (issue #564): canonicalize once here so every downstream consumer —
	// SetupEnv, the REPL/TUI live seeds, sub-agent children — carries a real
	// model id instead of routing the literal name to OpenRouter.
	opts.model = provider.CanonicalizeModel(opts.model)

	// Resolve a credential reference into an API key (issue #568): the config
	// carries only a NAME; the literal secret lives in
	// $PIGO_HOME/.credentials.yaml (0600). A missing reference warns rather
	// than aborts — the provider may authenticate from the ambient environment.
	resolveCredentialReference(&opts, os.Stderr)

	// --version is a standalone action: print build metadata and exit.
	if opts.showVersion {
		fmt.Printf("pigo %s (commit %s, built %s)\n", version, commit, date)
		os.Exit(0)
	}

	// A prompt may also be supplied as positional args.
	if opts.prompt == "" {
		opts.prompt = strings.TrimSpace(strings.Join(flag.Args(), " "))
	}

	os.Exit(dispatch(context.Background(), opts, os.Stdout, os.Stderr))
}

// applyFileConfig overlays config.toml values onto opts, but only for flags the
// user did not set on the command line (changed reports whether a flag name was
// explicitly passed). This yields the precedence: CLI flag > config file >
// default. Zero-valued config fields never override.
func applyFileConfig(opts *cliOptions, cfg config.FileConfig, changed func(string) bool) {
	if cfg.Model != "" && !changed("model") {
		opts.model = cfg.Model
	}
	if cfg.BaseURL != "" && !changed("base-url") {
		opts.baseURL = cfg.BaseURL
	}
	if cfg.APIKey != "" && !changed("api-key") {
		opts.apiKey = cfg.APIKey
	}
	if cfg.Credential != "" && !changed("api-key") {
		// A direct api_key in the file wins over a reference when both are set;
		// a reference only fills the gap (issue #568).
		if cfg.APIKey == "" {
			opts.credentialRef = cfg.Credential
		}
	}
	if cfg.Protocol != "" && !changed("protocol") {
		opts.protocol = cfg.Protocol
	}
	if cfg.Provider != "" && !changed("provider") {
		opts.provider = cfg.Provider
	}
	if cfg.Connection != "" && !changed("connection") {
		opts.connection = cfg.Connection
	}
	applyProviderConnection(opts, cfg, changed)
	if cfg.ThinkingLevel != "" && !changed("thinking-level") {
		opts.thinkingLevel = cfg.ThinkingLevel
	}
	if cfg.OutputFormat != "" && !changed("output-format") {
		opts.outputFmt = cfg.OutputFormat
	}
	if cfg.Theme != "" && !changed("theme") {
		opts.theme = cfg.Theme
	}
	if cfg.NoTools && !changed("no-tools") {
		opts.noTools = true
	}
	if cfg.NoSkills && !changed("no-skills") {
		opts.noSkills = true
	}
	if cfg.Approve && !changed("approve") {
		opts.approve = true
	}
	if cfg.SystemPrompt != "" && !changed("system-prompt") {
		opts.systemPrompt = cfg.SystemPrompt
	}
	// The tool boundary follows the standard precedence (CLI > file > default)
	// rather than the additive treatment prompts get below. Merging would be the
	// wrong semantics for a security boundary: a user passing --allowed-tools to
	// widen what the file's allowed_tools narrowed must actually get the wider
	// set, not the intersection. Each flag overrides its own key independently:
	// --allowed-tools does not clear a file-level disallowed_tools, and because
	// deny wins on conflict a file deny survives a CLI allow — re-admitting a
	// file-denied tool requires overriding --disallowed-tools on the CLI.
	if cfg.ToolProfile != "" && !changed("tool-profile") {
		opts.toolProfile = cfg.ToolProfile
	}
	if len(cfg.AllowedTools) > 0 && !changed("allowed-tools") && !changed("tool-profile") {
		opts.allowedTools = cfg.AllowedTools
	}
	if len(cfg.DisallowedTools) > 0 && !changed("disallowed-tools") {
		opts.disallowedTools = cfg.DisallowedTools
	}
	// prompts (settings tier) are additive with --prompt-template (CLI tier,
	// wired in #339), so they are always passed through when present.
	if len(cfg.Prompts) > 0 {
		opts.configPrompts = cfg.Prompts
	}
	// The [memory]/[checkpoint]/[compaction] tables have no CLI flags, so they
	// are resolved (with defaults) and overlaid unconditionally — an absent set
	// of tables yields the default-safe MemorySettings.
	opts.memory = cfg.ResolveMemorySettings()
	// Save loaded config.toml so [dream].model can resolve aliases/connections.
	opts.fileCfg = cfg
	// The [dream] table also has no CLI flags; normalize it (defaults applied when
	// the table is absent) so the interactive startup trigger has a resolved
	// Config. NewConfig treats a nil enabled as true, so dream is on by default.
	opts.dreamCfg = dream.NewConfig(cfg.Dream.Enabled, cfg.Dream.IntervalDays, cfg.Dream.RecentSessions).WithModel(cfg.Dream.Model)
	// [recap] also has no CLI flag. An absent table or key defaults to on;
	// enabled = false disables only automatic TUI recaps. idle_seconds debounces
	// the trigger and falls back to config.DefaultRecapIdleSeconds.
	opts.autoRecap = cfg.Recap.IsEnabled()
	opts.autoRecapIdle = cfg.Recap.IdleDelay()
	opts.showThinking = cfg.IsShowThinking()
	opts.showToolCalls = cfg.IsShowToolCalls()
	opts.predictPrompt = cfg.IsPredictPrompt()
	opts.statusLine = cfg.StatusLine
	opts.features = config.DefaultResolvedFeatures()
	opts.features.SemanticEnabled = cfg.Semantic.IsEnabled()
	if mode := strings.ToLower(strings.TrimSpace(cfg.Workspace.Mode)); mode != "" {
		opts.features.WorkspaceMode = mode
	}
	opts.features.ReviewEnabled = cfg.Review.IsEnabled()
	opts.features.ReviewAdaptive, opts.features.ReviewLearn = cfg.Review.Adaptive, cfg.Review.Learn
	opts.features.ReviewAgentConnection = strings.TrimSpace(cfg.Review.AgentConnection)
	if level := strings.ToLower(strings.TrimSpace(cfg.Review.Level)); level != "" {
		opts.features.ReviewLevel = level
	}
	applyFeatureFlags(opts, changed)
}

func applyFeatureFlags(opts *cliOptions, changed func(string) bool) {
	if opts.features.WorkspaceMode == "" && opts.features.ReviewLevel == "" {
		opts.features = config.DefaultResolvedFeatures()
	}
	if changed("semantic") && opts.flagSemantic {
		opts.features.SemanticEnabled = true
	}
	if changed("no-semantic") && opts.flagNoSemantic {
		opts.features.SemanticEnabled = false
	}
	if changed("workspace") {
		opts.features.WorkspaceMode = strings.ToLower(strings.TrimSpace(opts.flagWorkspace))
	}
	if changed("review") {
		opts.features.ReviewEnabled = opts.flagReview
	}
	if changed("review-level") {
		opts.features.ReviewLevel = strings.ToLower(strings.TrimSpace(opts.flagReviewLevel))
	}
}

// applyProviderProfile overlays a named provider profile after the legacy flat
// fields. This makes profile fields more specific than top-level config values,
// while command-line flags retain the highest precedence.
func applyProviderConnection(opts *cliOptions, cfg config.FileConfig, changed func(string) bool) {
	profiles := cfg.ConnectionProfiles()
	if len(profiles) == 0 {
		return
	}
	name := strings.TrimSpace(opts.connection)
	if name == "" {
		name = strings.TrimSpace(opts.provider)
	}
	if name == "" {
		return
	}
	profile, ok := profiles[name]
	if !ok {
		return
	}

	if profile.Model != "" && !changed("model") {
		opts.model = profile.Model
	}
	if profile.BaseURL != "" && !changed("base-url") {
		opts.baseURL = profile.BaseURL
	}
	if profile.Protocol != "" && !changed("protocol") {
		opts.protocol = profile.Protocol
	}
	if profile.APIKey != "" && !changed("api-key") {
		opts.apiKey = profile.APIKey
	}
	if profile.Credential != "" && !changed("api-key") && profile.APIKey == "" {
		opts.apiKey = ""
		opts.credentialRef = profile.Credential
	}
	if profile.APIKeyEnv != "" && !changed("api-key") && profile.APIKey == "" && profile.Credential == "" {
		opts.apiKey = ""
		if key := os.Getenv(profile.APIKeyEnv); key != "" {
			opts.apiKey = key
		}
	}
	modelID := profile.Model
	if modelID == "" {
		modelID = opts.model
	}
	if metadata, ok := cfg.ConnectionModel(name, modelID); ok {
		if metadata.ContextWindow > 0 {
			opts.contextWindow = metadata.ContextWindow
		}
		if metadata.MaxOutputTokens > 0 {
			opts.maxOutputTokens = metadata.MaxOutputTokens
		}
		if metadata.ReasoningEffort != "" && !changed("thinking-level") {
			opts.thinkingLevel = metadata.ReasoningEffort
		}
		opts.serviceTier = metadata.ServiceTier
	}

	providerName := strings.TrimSpace(profile.Provider)
	if providerName == "" {
		if _, builtIn := provider.LookupProviderSpec(name); builtIn {
			providerName = name
		}
	}
	if providerName == "openai-chat" {
		providerName = ""
		if profile.Protocol == "" && !changed("protocol") {
			opts.protocol = provider.ProtocolOpenAI
		}
	}
	if providerName != "" {
		opts.provider = providerName
		if profile.Protocol == "" && !changed("protocol") {
			opts.protocol = ""
		}
	} else {
		if opts.connection != "" || !provider.IsProviderName(name) {
			opts.provider = ""
		}
		if opts.protocol == "" {
			opts.protocol = provider.ProtocolOpenAI
		}
	}
	if opts.connection != "" {
		opts.connection = name
	}
}

// resolveCredentialReference resolves opts.credentialRef into opts.apiKey when
// no direct key is already present. The literal secret is read from
// $PIGO_HOME/.credentials.yaml (0600); a missing reference warns rather than
// aborting because the provider may still authenticate from the environment.
func resolveCredentialReference(opts *cliOptions, errOut io.Writer) {
	if opts.credentialRef == "" || opts.apiKey != "" {
		return
	}
	path := provider.CredentialFilePath()
	if provider.CredentialFilePermissionsWarn(path) {
		fmt.Fprintf(errOut, "pigo: warning: %s is readable by group/other; chmod 600 recommended\n", path)
	}
	key, err := provider.ResolveCredentialReference(path, opts.credentialRef)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: credential %q: %v\n", opts.credentialRef, err)
		return
	}
	opts.apiKey = key
}

// sessionProvidesField reports whether a resumed session header carries a
// non-empty value for a CLI flag name. It lets a resumed session override
// config.toml for that field while still yielding to an explicit CLI flag.
func sessionProvidesField(h session.SessionHeader, name string) bool {
	switch name {
	case "model":
		return h.Model != ""
	case "base-url":
		return h.BaseURL != ""
	case "protocol":
		return h.Protocol != ""
	case "provider":
		return h.Provider != ""
	case "connection":
		return h.Connection != ""
	case "thinking-level":
		return h.ThinkingLevel != ""
	default:
		return false
	}
}

// applyResumedSessionConfig overlays a resumed session's non-secret runtime
// configuration onto opts for every field the user did not set explicitly on
// the command line. Precedence is CLI flag > resumed session > config.toml >
// built-in default. When the session names a connection that still exists in
// config.toml, its profile is re-applied for credentials and model metadata
// without overwriting fields the session already recorded.
func applyResumedSessionConfig(opts *cliOptions, h session.SessionHeader) {
	prevProvider := opts.provider
	prevConnection := opts.connection

	if h.Connection != "" && !opts.wasSet("connection") {
		opts.connection = h.Connection
	}
	if h.BaseURL != "" && !opts.wasSet("base-url") {
		opts.baseURL = h.BaseURL
	}
	if h.Protocol != "" && !opts.wasSet("protocol") {
		opts.protocol = h.Protocol
	}
	if h.ThinkingLevel != "" && !opts.wasSet("thinking-level") {
		opts.thinkingLevel = h.ThinkingLevel
	}
	if h.Model != "" && !opts.wasSet("model") {
		opts.model = h.Model
	}
	if h.Provider != "" && !opts.wasSet("provider") && !opts.wasSet("connection") {
		// A config.toml provider key belongs to the configured provider; do not
		// carry it to a different resumed provider. A named session connection
		// can re-supply credentials through its profile below.
		if !opts.wasSet("api-key") && prevProvider != "" && h.Provider != prevProvider {
			opts.apiKey = ""
			opts.credentialRef = ""
		}
		// An explicit custom endpoint is defined by protocol + base URL; leave
		// the provider empty so ResolveProvider takes the protocol branch instead
		// of conflicting with a generic provider spec (e.g. openai/resp_api).
		if h.Protocol != "" && h.BaseURL != "" {
			opts.provider = ""
		} else {
			opts.provider = h.Provider
		}
	}
	if opts.connection != "" && opts.connection != prevConnection && !opts.wasSet("connection") {
		if cfg, err := config.LoadFileConfig(config.FileConfigPath()); err == nil {
			applyProviderConnection(opts, cfg, func(name string) bool {
				if opts.wasSet(name) {
					return true
				}
				return sessionProvidesField(h, name)
			})
		}
	}
}

// dispatch runs the resolved command and returns a process exit code, writing
// diagnostics to errOut. It is the run-assembly seam: every path (list, REPL,
// headless, subagent-rpc) is reached from here, so the CLI's behavior can be
// exercised without re-parsing flags. A returned code of 0 is success.
func dispatch(ctx context.Context, opts cliOptions, out, errOut io.Writer) int {
	// --subagent-rpc is a fully separate mode: speak the sub-agent JSON-RPC
	// protocol over stdio and exit. It is the subprocess end of process-isolated
	// sub-agents and shares nothing with the interactive/headless paths.
	if opts.subagentRPC {
		return headless.RunSubAgentRPC(ctx, os.Stdin, out, errOut)
	}

	// --dream is the subprocess consolidation mode (SPEC §4.1/§4.2): run one
	// memory-consolidation pass to completion, emit a single-line Report JSON on
	// stdout (progress/logs go to stderr), and exit 0 on success / 1 on failure.
	// It runs before any interactive/headless session assembly and honors -C/--cwd
	// for the project scope (applied above via os.Chdir). It shares nothing with
	// the REPL/headless paths.
	if opts.dream {
		return runDream(ctx, opts, out, errOut)
	}

	// --github-review is a standalone long-running mode: the isolated webhook
	// listener (issue #567). It shares nothing with interactive/headless paths.
	if opts.githubReview {
		return runGitHubReview(ctx, opts, errOut)
	}

	// --list-sessions is a standalone action: print and exit.
	if opts.listSessions {
		if err := headless.PrintSessions(out); err != nil {
			fmt.Fprintf(errOut, "pigo: %v\n", err)
			return 1
		}
		return 0
	}

	// Ensure CLI feature overrides apply even when config.toml is absent or
	// callers construct cliOptions directly in tests.
	if opts.explicit != nil {
		applyFeatureFlags(&opts, func(name string) bool { return opts.explicit[name] })
	}
	if opts.features.WorkspaceMode == "" && opts.features.ReviewLevel == "" {
		opts.features = config.DefaultResolvedFeatures()
	}
	if err := opts.features.Validate(); err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return 2
	}

	if opts.forkSession && opts.resumeID == "" && !opts.continueLast && !opts.resumePicker {
		fmt.Fprintln(errOut, "pigo: --fork-session requires --resume or --continue")
		return 2
	}

	if opts.sessionID != "" || opts.explicit != nil && opts.explicit["session-id"] {
		id := strings.TrimSpace(opts.sessionID)
		if id == "" {
			fmt.Fprintln(errOut, "pigo: --session-id needs an id")
			return 2
		}
		if err := session.ValidateID(id); err != nil {
			fmt.Fprintf(errOut, "pigo: --session-id: %v\n", err)
			return 2
		}
		if opts.resumeID != "" || opts.continueLast || opts.resumePicker || opts.forkSession {
			fmt.Fprintln(errOut, "pigo: --session-id cannot be combined with --resume/--continue/--fork-session")
			return 2
		}
		store, err := headless.SessionStore()
		if err != nil {
			fmt.Fprintf(errOut, "pigo: %v\n", err)
			return 1
		}
		exists, err := store.Exists(id)
		if err != nil {
			fmt.Fprintf(errOut, "pigo: --session-id: %v\n", err)
			return 1
		}
		if exists {
			fmt.Fprintf(errOut, "pigo: session %q already exists (use --resume %q to continue it)\n", id, id)
			return 2
		}
		opts.sessionID = id
	}

	cwd, _ := os.Getwd()

	// --continue resolves to the most recently updated session in the current
	// project (unlike --resume <id>, which may reach any project).
	resumeID := opts.resumeID
	if opts.continueLast && resumeID == "" && !opts.resumePicker {
		id, err := headless.MostRecentProjectSessionID(cwd)
		if err != nil {
			fmt.Fprintf(errOut, "pigo: %v\n", err)
			return 1
		}
		if id == "" {
			fmt.Fprintf(errOut, "pigo: no sessions to continue in this project (%s)\n", cwd)
			return 1
		}
		resumeID = id
	}

	// Bare --resume opens an interactive picker over the current project's
	// sessions (falling back to all sessions when the project has none).
	if opts.resumePicker {
		if !ui.StdinIsTerminal() || !ui.StdoutIsTerminal() {
			fmt.Fprintln(errOut, "pigo: --resume needs a session id, name, or path when not interactive")
			return 2
		}
		store, err := headless.SessionStore()
		if err != nil {
			fmt.Fprintf(errOut, "pigo: %v\n", err)
			return 1
		}
		headers, err := store.ListForProject(cwd)
		if err != nil {
			fmt.Fprintf(errOut, "pigo: %v\n", err)
			return 1
		}
		if len(headers) == 0 {
			headers, err = store.List()
			if err != nil {
				fmt.Fprintf(errOut, "pigo: %v\n", err)
				return 1
			}
		}
		if len(headers) == 0 {
			fmt.Fprintln(errOut, "pigo: no sessions to resume")
			return 1
		}
		chosen, err := headless.PickSession(os.Stdin, out, headers)
		if err != nil {
			fmt.Fprintf(errOut, "pigo: %v\n", err)
			return 2
		}
		resumeID = chosen.ID
	}

	// Resolve the resume target (id, name, or transcript path) and apply its
	// non-secret runtime config before SetupEnv resolves the provider. Explicit
	// CLI flags always win over the resumed session, which wins over config.toml.
	if resumeID != "" {
		target, err := headless.ResolveSessionRef(resumeID, cwd)
		if err != nil {
			fmt.Fprintf(errOut, "pigo: cannot resume %q: %v\n", resumeID, err)
			return 1
		}
		applyResumedSessionConfig(&opts, target)
		resolveCredentialReference(&opts, errOut)
		opts.model = provider.CanonicalizeModel(opts.model)
		resumeID = target.ID

		store, err := headless.SessionStore()
		if err != nil {
			fmt.Fprintf(errOut, "pigo: %v\n", err)
			return 1
		}
		if opts.forkSession {
			res, err := store.LoadResumed(target.ID)
			if err != nil {
				fmt.Fprintf(errOut, "pigo: cannot fork session %s: %v\n", target.ID, err)
				return 1
			}
			newHeader, path, err := store.ForkWithOptions(target.ID, session.ForkOptions{
				LeafID: res.LeafID,
				Name:   strings.TrimSpace(opts.name),
				Now:    time.Now().UTC(),
			})
			if err != nil {
				fmt.Fprintf(errOut, "pigo: fork failed: %v\n", err)
				return 1
			}
			if newHeader.Name == "" {
				if derived := session.DefaultBranchName(path); derived != "" {
					if renamed, rerr := store.Rename(newHeader.ID, derived); rerr == nil {
						newHeader = renamed
					}
				}
			}
			resumeID = newHeader.ID
		} else if name := strings.TrimSpace(opts.name); name != "" && name != target.Name {
			if _, err := store.Rename(target.ID, name); err != nil {
				fmt.Fprintf(errOut, "pigo: rename failed: %v\n", err)
				return 1
			}
		}
	}

	// No prompt + an interactive terminal → start the interactive UI. By default
	// this is the full-screen TUI (US-001); --no-tui (or a non-terminal stdout)
	// forces the line-based REPL (US-003). A --resume id also enters the
	// interactive UI to continue an existing session. No prompt with a
	// non-terminal stdout (pipe/CI) and no resume is an error, since there is
	// nothing to run and nothing to interact with.
	if opts.prompt == "" {
		isTTY := ui.StdoutIsTerminal()
		if resumeID == "" && !isTTY {
			fmt.Fprintln(errOut, "pigo: no prompt (use -p \"...\" or positional args)")
			return 2
		}
		policy, err := resolveEffectiveToolPolicy(opts)
		if err != nil {
			fmt.Fprintf(errOut, "pigo: %v\n", err)
			return 2
		}
		env, err := run.SetupEnvWithFeatures(opts.model, opts.baseURL, opts.protocol, opts.provider, opts.apiKey, opts.noTools, opts.noSkills, opts.systemPrompt, opts.appendSystemPrompt, opts.memory.Memory.Enabled, policy, "", opts.features)
		if err != nil {
			fmt.Fprintf(errOut, "pigo: %v\n", err)
			return setupExitCode(err)
		}
		defer env.CloseFeatures()
		if env.Plugins != nil {
			defer env.Plugins.Close()
		}
		if env.Memory != nil {
			defer env.Memory.Close()
		}
		if env.Swarm != nil {
			defer env.Swarm.Close()
		}
		thinking, err := run.ResolveThinkingLevel(opts.thinkingLevel)
		if err != nil {
			fmt.Fprintf(errOut, "pigo: %v\n", err)
			return 2
		}
		if shouldUseTUI(opts, isTTY) {
			// Refresh the cached latest-release check off the hot path so the banner
			// can show an upgrade hint on this or the next launch without blocking
			// startup (US-004). No-ops for dev builds or a fresh cache.
			selfupdate.StartBackgroundCheck(version)
			if err := tui.Run(tui.Options{
				Model:             opts.model,
				ProviderName:      env.ProviderName,
				Provider:          env.Provider,
				Connection:        opts.connection,
				BaseURL:           opts.baseURL,
				APIKey:            opts.apiKey,
				Protocol:          opts.protocol,
				Name:              opts.name,
				Version:           version,
				ThinkingLevel:     thinking,
				ContextWindow:     opts.contextWindow,
				MaxOutputTokens:   opts.maxOutputTokens,
				ServiceTier:       opts.serviceTier,
				Tools:             env.Tools,
				SysPrompt:         env.SysPrompt,
				SubagentResolver:  env.Resolver,
				ResumeID:          resumeID,
				SessionID:         opts.sessionID,
				Approve:           opts.approve,
				Skills:            env.Skills,
				Plugins:           env.Plugins,
				Memory:            env.Memory,
				Swarm:             env.Swarm,
				ConfigPrompts:     opts.configPrompts,
				CliPrompts:        opts.promptTemplates,
				NoPromptTemplates: opts.noPromptTemplates,
				AutoRecap:         opts.autoRecap,
				AutoRecapIdle:     opts.autoRecapIdle,
				Theme:             opts.theme,
				HideThinking:      !opts.showThinking,
				HideToolCalls:     !opts.showToolCalls,
				PredictPrompt:     opts.predictPrompt,
				StatusLineCommand: opts.statusLine.EffectiveCommand(),
				StatusLineRefresh: opts.statusLine.RefreshInterval(),
				StatusLineTimeout: opts.statusLine.Timeout(),
				Dream:             opts.dreamCfg,
				DeliveryGate:      env.DeliveryGate,
			}); err != nil {
				fmt.Fprintf(errOut, "pigo: %v\n", err)
				return 1
			}
			return 0
		}
		if err := repl.Run(repl.Options{
			Model:             opts.model,
			ProviderName:      env.ProviderName,
			Provider:          env.Provider,
			Connection:        opts.connection,
			BaseURL:           opts.baseURL,
			APIKey:            opts.apiKey,
			Protocol:          opts.protocol,
			Name:              opts.name,
			ThinkingLevel:     thinking,
			ContextWindow:     opts.contextWindow,
			MaxOutputTokens:   opts.maxOutputTokens,
			ServiceTier:       opts.serviceTier,
			Tools:             env.Tools,
			SysPrompt:         env.SysPrompt,
			SubagentResolver:  env.Resolver,
			ResumeID:          resumeID,
			SessionID:         opts.sessionID,
			Approve:           opts.approve,
			Skills:            env.Skills,
			Plugins:           env.Plugins,
			ConfigPrompts:     opts.configPrompts,
			CliPrompts:        opts.promptTemplates,
			NoPromptTemplates: opts.noPromptTemplates,
			Dream:             opts.dreamCfg,
			DeliveryGate:      env.DeliveryGate,
		}); err != nil {
			fmt.Fprintf(errOut, "pigo: %v\n", err)
			return 1
		}
		return 0
	}

	mode, err := headless.ParseOutputMode(opts.outputFmt)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return 2
	}

	policy, err := resolveEffectiveToolPolicy(opts)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return 2
	}
	env, err := run.SetupEnvWithFeatures(opts.model, opts.baseURL, opts.protocol, opts.provider, opts.apiKey, opts.noTools, opts.noSkills, opts.systemPrompt, opts.appendSystemPrompt, opts.memory.Memory.Enabled, policy, "", opts.features)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return setupExitCode(err)
	}
	defer env.CloseFeatures()
	if env.Plugins != nil {
		defer env.Plugins.Close()
	}
	if env.Memory != nil {
		defer env.Memory.Close()
	}
	if env.Swarm != nil {
		defer env.Swarm.Close()
	}
	return headless.Run(ctx, headless.RunParams{
		Approve:         opts.approve,
		Mode:            mode,
		Env:             env,
		Prompt:          opts.prompt,
		Name:            opts.name,
		Model:           opts.model,
		APIKey:          opts.apiKey,
		Connection:      opts.connection,
		BaseURL:         opts.baseURL,
		Protocol:        opts.protocol,
		ThinkingLevel:   opts.thinkingLevel,
		ContextWindow:   opts.contextWindow,
		MaxOutputTokens: opts.maxOutputTokens,
		ServiceTier:     opts.serviceTier,
		ResumeID:        resumeID,
		SessionID:       opts.sessionID,
	}, out, errOut)
}

// resolveEffectiveToolPolicy combines --tool-profile / tool_profile with
// --allowed-tools / --disallowed-tools. An explicit allowedTools list overrides
// the profile allowlist; disallowedTools always applies on top (fail-closed).
func resolveEffectiveToolPolicy(opts cliOptions) (run.ToolPolicy, error) {
	profileAllow, err := run.ResolveToolProfile(opts.toolProfile)
	if err != nil {
		return run.ToolPolicy{}, err
	}
	allow := profileAllow
	fromProfile := len(profileAllow) > 0
	if len(opts.allowedTools) > 0 {
		allow = opts.allowedTools
		fromProfile = false
	}
	pol := run.NewToolPolicy(allow, opts.disallowedTools)
	pol.FromProfile = fromProfile
	return pol, nil
}

// setupExitCode maps a run.SetupEnv failure to a process exit code. A bad tool
// policy or profile is a usage error (2), matching --cwd and --output-format;
// everything else — provider resolution, prompt assembly — is a runtime failure (1).
func setupExitCode(err error) int {
	var policyErr *run.ToolPolicyError
	var profileErr *run.ToolProfileError
	if errors.As(err, &policyErr) || errors.As(err, &profileErr) {
		return 2
	}
	return 1
}

// runDream executes the subprocess memory-consolidation pass (SPEC §4.1/§4.2).
// It runs dream.Runner to completion, marshals the resulting Report as a single
// line of JSON on stdout (the parent/scheduler parses this), and returns the
// process exit code: 0 on success (including a "skipped" run when another dream
// holds the lock) or 1 on failure. Progress and diagnostics go to errOut. The
// project scope comes from the working directory, which -C/--cwd already applied
// via os.Chdir before dispatch, so an empty ProjectDir here resolves to cwd.
// runGitHubReview serves the isolated GitHub ready-for-review webhook
// (issue #567). The secret is resolved indirectly — the flag names the env var
// that carries the high-entropy shared secret — so it never sits in config or
// the process list. The provider/environment resolve through the normal
// SetupEnv chain, but each review run executes only the read-only tool subset.
func runGitHubReview(ctx context.Context, opts cliOptions, errOut io.Writer) int {
	secret := strings.TrimSpace(os.Getenv(strings.TrimSpace(opts.githubWebhookSecretEnv)))
	if secret == "" {
		fmt.Fprintf(errOut, "pigo: --github-review requires a webhook secret in $%s\n", opts.githubWebhookSecretEnv)
		return 2
	}
	policy, err := resolveEffectiveToolPolicy(opts)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return 2
	}
	env, err := run.SetupEnvWithFeatures(opts.model, opts.baseURL, opts.protocol, opts.provider, opts.apiKey, opts.noTools, opts.noSkills, opts.systemPrompt, opts.appendSystemPrompt, opts.memory.Memory.Enabled, policy, "", opts.features)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return setupExitCode(err)
	}
	defer env.CloseFeatures()
	if env.Plugins != nil {
		defer env.Plugins.Close()
	}
	if env.Memory != nil {
		defer env.Memory.Close()
	}
	if env.Swarm != nil {
		defer env.Swarm.Close()
	}
	store, err := headless.SessionStore()
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return 1
	}
	srv := &webhook.Server{
		Secret:       secret,
		Repo:         opts.githubWebhookRepo,
		Store:        store,
		Workspace:    env.Cwd,
		Model:        opts.model,
		ProviderName: env.ProviderName,
		SysPrompt:    env.SysPrompt,
		APIKey:       opts.apiKey,
		Provider:     env.Provider,
		ErrOut:       errOut,
		Runner:       nil, // set below via DefaultRunner once srv is built
	}
	srv.Runner = srv.DefaultRunner()
	fmt.Fprintf(errOut, "pigo: github review webhook listening on %s (repo filter: %q; TLS reverse proxy required in front)\n", opts.githubWebhookAddr, opts.githubWebhookRepo)
	httpSrv := &http.Server{Addr: opts.githubWebhookAddr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	errCh := make(chan error, 1)
	go func() { errCh <- httpSrv.ListenAndServe() }()
	select {
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(errOut, "pigo: webhook listener: %v\n", err)
			return 1
		}
	case <-ctx.Done():
		_ = httpSrv.Shutdown(context.Background())
	}
	return 0
}

func runDream(ctx context.Context, opts cliOptions, out, errOut io.Writer) int {
	projectDir, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(errOut, "pigo: dream: %v\n", err)
		return 1
	}
	// The dream pass reuses the main-session model (SPEC Q3): resolve the same
	// model/provider/api-key tuple cmd/pigo already overlaid from flags+config,
	// and inject a real LLM-backed Consolidator so `pigo --dream` performs the
	// semantic merge/prune step (not just the deterministic dedup/path-clean).
	thinking, err := run.ResolveThinkingLevel(opts.thinkingLevel)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: dream: %v\n", err)
		return 1
	}
	cons, err := resolveDreamConsolidator(opts, thinking)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: dream: %v\n", err)
		return 1
	}
	r := &dream.Runner{Consolidator: cons}
	report, err := r.Run(ctx, dream.RunOptions{
		DryRun:         opts.dreamDryRun,
		ProjectDir:     projectDir,
		RecentSessions: opts.dreamCfg.RecentSessions,
	})
	if err != nil {
		fmt.Fprintf(errOut, "pigo: dream: %v\n", err)
		return 1
	}
	// Single-line JSON on stdout is the stdout contract (SPEC §4.2). Encoder
	// writes a trailing newline, keeping the report one line.
	if err := json.NewEncoder(out).Encode(report); err != nil {
		fmt.Fprintf(errOut, "pigo: dream: encode report: %v\n", err)
		return 1
	}
	return 0
}

// resolveDreamConsolidator selects the LLM Consolidator for `pigo --dream`.
// Precedence: explicit CLI flags (--model/--provider/--connection/--base-url)
// > [dream].model in config.toml > inherited main-session model.
func resolveDreamConsolidator(opts cliOptions, thinking agentcore.ThinkingLevel) (dream.Consolidator, error) {
	explicitCLI := opts.explicit["model"] || opts.explicit["provider"] || opts.explicit["connection"] || opts.explicit["base-url"]
	dreamModel := strings.TrimSpace(opts.dreamCfg.Model)
	if explicitCLI || dreamModel == "" {
		return dream.NewLLMConsolidator(opts.model, opts.baseURL, opts.protocol, opts.provider, opts.apiKey, thinking)
	}
	parentProv := strings.TrimSpace(opts.provider)
	if parentProv == "" {
		if inferred, ok := provider.InferProviderFromModel(opts.model); ok {
			parentProv = inferred
		}
	}
	creds := provider.NewCredentialStore(nil)
	if parentProv != "" && opts.apiKey != "" {
		creds.SetOverride(parentProv, opts.apiKey)
	}
	resolver := swarm.NewLLMResolver(func() swarm.ParentLLM {
		return swarm.ParentLLM{
			Model:         opts.model,
			ProviderName:  parentProv,
			BaseURL:       opts.baseURL,
			Protocol:      opts.protocol,
			ThinkingLevel: thinking,
			GetAPIKey:     creds.GetAPIKey,
		}
	}, opts.fileCfg, os.Getenv)
	resolved, err := resolver.Resolve(swarm.ModelRequest{Model: dreamModel})
	if err != nil {
		return nil, fmt.Errorf("resolve dream.model %q: %w", dreamModel, err)
	}
	return dream.NewStreamConsolidator(resolved.Model, resolved.Stream, resolved.GetAPIKey, resolved.ProviderName, resolved.ThinkingLevel)
}

// shouldUseTUI is the pure entry-gating predicate for the no-prompt path
// (US-001, SPEC 4.2/5.2): the full-screen TUI is used only when stdout is a TTY
// and --no-tui was not set. --no-tui or a non-terminal stdout always forces the
// line-based REPL. Keeping the decision in a side-effect-free function lets the
// gating be unit-tested without a real terminal or spawning Bubble Tea (see
// TestDispatchTUIGating); dispatch handles the non-TTY/no-resume usage error
// before calling this, so it only decides TUI-vs-REPL for the interactive case.
func shouldUseTUI(opts cliOptions, isTTY bool) bool {
	return isTTY && !opts.noTUI
}

// updateIsSelfUpdate classifies the arguments that follow `pigo update` (US-003)
// to route between binary self-update and pkgmgr package-update. It returns true
// — self-update — when no positional package name is present: any argument that
// does not begin with '-' is treated as a package name and routes to
// package-update, while flags-only invocations (e.g. `pigo update --check`) stay
// on the self-update path. Keeping the decision side-effect-free lets the routing
// be unit-tested without spawning either update path (see TestUpdateIsSelfUpdate).
func updateIsSelfUpdate(rest []string) bool {
	for _, a := range rest {
		if !strings.HasPrefix(a, "-") {
			return false
		}
	}
	return true
}
