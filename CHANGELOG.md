# Changelog

All notable changes to **pigo** are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

pigo is a Go re-implementation of the [pi](https://pi.dev) AI coding agent — a
command-line coding assistant with both a headless script mode and an
interactive REPL/TUI.

## [Unreleased]

## [0.5.47] - 2027-01-01

### Added
- In the TUI or REPL, ask Pigo in Chinese to export a smaller patch, replay
  Go history, or save and resume a verification checkpoint. For example,
  `回放最近 30 组历史改动` runs `/bench --count 30`. Supported phrases are
  matched locally and the session shows the equivalent slash command.
- For alternative phrasing of minimization, replay or recovery, prefix a
  request with `验收助手，`. If local matching fails, Pigo can ask the current
  model to extract parameters from that one request, without tools, code or
  chat history. Pigo validates the response against the request and enforces
  the usual trust and plan-mode restrictions. See the
  [session examples](https://github.com/smallnest/pigo/blob/v0.5.47/README.md#直接说出要检查的行为).

## [0.5.46] - 2027-01-01

### Added
- Run `/auto`, `/behavior`, `/cause` and `/bench` in the TUI or REPL. Use
  `/verify --status` to check the active review settings and permission limits.
- Use supported Chinese requests to inspect verification results or compare
  branches. When choosing between two implementations, Pigo can resolve a
  unique merge base and run the comparison against the pinned commits.
- Include up to four integer input/output examples in a coding request, such as
  `Price(-2) 应该返回 0，Price(1) 仍然返回 1`. Review checks these examples in
  temporary worktrees and reports unclear targets as unknown. See the
  [session examples](https://github.com/smallnest/pigo/blob/v0.5.46/README.md#直接说出要检查的行为).

### Fixed
- Deep Go verification now collects race-enabled test results even when a
  named regression fails on the original code. Matching assertion failures
  can establish a repair while build errors and detected races still block it.

## [0.5.45] - 2027-01-01

### Added
- **Delivery checks** with `/verify` in a session and `pigo verify` in scripts
  and CI. Review named test results, baseline failures and unverified cases
  across supported project types. Opt in to automatic checks with `--review`.
- **Versioned behavior contracts** with `pigo behavior`. Compare revisions,
  locate regressions, shrink reproductions and review changes to expectations.
  Use `compete` to judge alternative implementations under the same checks and
  `distinguish` to find an input that separates them.
- **Repair analysis** with `pigo cause`. Remove or isolate edits, replay the
  resulting changes and export a patch when every remaining group is required
  by the selected checks. Saved reports can be explained offline.
- **Task planning and recovery** with `pigo auto plan`, `run`, `resume` and
  `history`. Schedule checks using task risk, budgets and project-local
  outcomes. Use `--learn=false` to disable outcome storage and lookup.
  Optional checkpoints can contain generated source. Model generation requires
  an explicit connection, selected files and `--allow-generated`.
- **Paired evaluation** with `pigo bench`. Replay historical Go changes with
  held-out tests or summarize paired measurements offline with `--pairs`.
  See the [guide and 30-case evaluation](docs/pigo-2077.html#bench).

## [0.5.44] - 2027-01-01

### Added
- **Plugins can ask the user questions through the host**: while handling a tool
  or command call, a plugin may send the host a `ui/ask` JSON-RPC request
  (`{question, header?, options?, multiSelect?}`) and wait for
  `{answer, cancelled?}`. The full-screen TUI opens a question dialog (↑/↓
  select, Space toggles multi-select, Enter confirms, typed text is accepted,
  Esc cancels) and the `--no-tui` REPL prints the question with numbered
  options on the terminal. A headless `-p` session has no interactive UI and
  answers with an error the plugin can surface to the model. Front-ends install
  the handler with `Manager.SetAsker`; `AskRequest`, `AskResponse`, and `Asker`
  live in `internal/plugin/ask.go`.

### Fixed
- **The skills loader follows symlinks**: `LoadSkillsDir` now resolves symlinked
  `<name>/SKILL.md` directories and symlinked `*.md` skill files, so skills
  linked in by package managers and installers (for example pstack's
  `~/.agents/skills/` links) load like real entries. A broken link is reported
  without hiding the other skills.
- **REPL output is serialized**: `teeWriter` now serializes primary
  writes with a dedicated mutex while the secondary swap stays atomic, fixing a data race between the
  stream renderer and hook warnings when the primary is an unsynchronized
  writer such as a `bytes.Buffer`.

## [0.5.43] - 2026-12-31

### Changed
- **New pigo brand mark**: the site, its favicon and the README now render the
  magpie-pigo icon instead of the text pi glyph, so the web presence and the
  repository share one logo.
- **The TUI startup splash is no longer a filled black tile**: it draws a
  colored ASCII jet — an azure nose sweeping down to the brand-violet tail,
  with an amber cockpit and intake — floating on the terminal background beside
  the session panel. A deeper shade ramp keeps the mark legible on light
  terminals.

## [0.5.42] - 2026-12-31

### Added
- **Shell escape with `!` in the REPL and TUI**: a line that starts with `!`
  runs the rest as a local shell command in the session working directory
  (mirroring Claude Code / Codex) instead of going to the model. The command's
  combined stdout/stderr is streamed (REPL) or appended to the transcript as a
  system block (TUI), and a non-zero exit is reported. Output never enters the
  conversation — it is neither persisted nor sent to the model, so no agent turn
  is started. A bare `!` prints usage, and a second shell escape is refused while
  one is still running.

## [0.5.41] - 2026-12-31

### Added
- **pigo identifies itself to providers with a `pigo/<version>` User-Agent**:
  every request pigo makes to a model endpoint — Chat Completions, Anthropic
  Messages, the Responses API, and the `/models` discovery call — now carries it
  instead of Go's blank `Go-http-client/1.1` (and instead of the OpenAI SDK's own
  on the Responses path). A gateway in front of the provider (magpie, a LiteLLM
  proxy, a coding plan that serves only the agents it names, a relay of your own)
  can then name the agent that asked, and magpie's usage numbers attribute the
  calls to pigo. A build from source reports `pigo/dev`.

## [0.5.40] - 2026-12-31

### Added
- **`tool_profile` is now editable from `/config`**: the Config tab leads with a
  `Tool profile` row whose value is picked from `full`, `coding`, `minimal`, and
  `bash-only` — Enter expands the option list, ↑/↓ move the highlight, and Enter
  persists the preset to `config.toml` (taking effect on the next launch, like
  the other boundary settings). `/config tool_profile [<preset>]` sets it
  directly or advances to the next preset, `/config list` reports it, and an
  unknown preset is rejected without touching the file.

### Fixed
- **Startup banner no longer prints twice on terminals that answer the OSC 11
  background probe**: the banner is now held in the live inline region until the
  reply (or a 500ms safety valve) lands, so a dark→light theme flip repaints it
  in place instead of clearing the frame and replaying it — an inline-mode
  `ClearScreen` never erases scrollback, so the replay used to leave two banners
  on screen. Reproduced in a pty with an injected `OSC 11` reply: 2 scrollback
  prints before, 1 after.

## [0.5.39] - 2026-12-30

### Changed
- **Automatic session recaps no longer wait for the terminal to lose focus**: a
  recap used to be armed only by `BlurMsg`, so anyone who kept the TUI in front of
  them never saw one. The timer is now armed when a turn finishes (and after a
  `/compact` or `/rebuild` rewrites the context) and fires once the model has sat
  idle for `[recap] idle_seconds` (default 60), printing the recap line right in
  the transcript; terminal focus events neither arm nor cancel it. The TUI also
  stops requesting focus reports, since nothing reads them anymore.

## [0.5.38] - 2026-12-30

### Changed
- **A batch of tool calls renders as one merged row, in source order**: one
  assistant message that asks for several independent calls used to produce one
  full card per call in arrival order — a parallel batch starts its calls from
  concurrent goroutines, so the rows shuffled from run to run, and a many-call
  batch pushed the height-bounded live frame past its cap. Consecutive
  same-tool calls of one batch now collapse into a single `bash × N` row with
  the arguments previewed, the count kept, and Ctrl+O expanding every call in
  full; a run containing a failure is never merged. Cards of a batch whose
  calls have not all reported stay compact and out of scrollback, since a
  card's final form is not settled until the batch completes.
- **Tool cards that fail keep their error visible while collapsed**: the status
  marker alone was too little to act on, so a failed card now shows the first
  row of its error. The todo checklist ignores the collapse preference, and a
  card carrying a diff gets its own row budget (20 rows) instead of competing
  with the plain response rows for the ten-line cap.

### Fixed
- **`OneLine` truncates by display width instead of byte count**: a long CJK or
  emoji tool argument could be cut mid-rune and garble the terminal; it now
  counts display columns and cuts on a rune boundary.
- **A `diff --git` preamble is dimmed like the `---`/`+++` file headers**, and
  unified-diff line classification now lives in one place shared by the REPL
  printer and the TUI tool card instead of two drifting copies.

## [0.5.37] - 2026-12-30

### Changed
- **`/recap` now waits up to 3 minutes** (was 60s) before reporting a timeout, so
  slow reasoning models can finish a recap instead of being abandoned mid-flight.
  Ctrl-C (REPL) and quitting (TUI) still cancel immediately.
- **One shared conversation digest for `/recap` and next-prompt prediction**: the
  bounded transcript rendering, per-role clipping, rune truncation, and tool-call
  summary used to be duplicated (and already drifting) between `internal/recap`
  and `internal/predict`; they now live in `internal/digest`.
- **Independent tool calls are batched into one round trip**: the OpenAI Chat
  Completions and Responses request encoders now send `parallel_tool_calls: true`
  explicitly (previously omitted, leaving the gateway default in charge — several
  OpenAI-compatible gateways default it off) for the model families that accept
  the field, and only when tools are actually present. The base system prompt
  gained matching guidance: emit several independent tool calls in one assistant
  message (or chain commands with `&&` in one bash call) rather than one call per
  turn, and never batch a call whose arguments depend on an earlier result.

### Fixed
- **Empty tool results no longer print a `⎿ (no output)` row**: a completed tool
  card whose result was empty rendered a dim placeholder under its header in
  both collapsed and expanded states. The header already says which tool ran
  with what argument, so an empty result is now silent.
- **Manual `/recap` no longer goes silent when the conversation moves on**: a
  stale recap result used to be dropped without a word, leaving the user who
  asked for it with nothing. It now reports that the recap was discarded and
  clears the working state; automatic recaps stay quiet as before.
- **`/recap <args>` prints a usage note** instead of falling through to the
  shared registry's no-op placeholder builtin (which printed nothing at all).
- **Recaps on reasoning models no longer come back empty**: the 512-token cap was
  routinely consumed by the hidden reasoning channel on o-series/gpt-5 models
  (a 512 `max_completion_tokens` budget with no `reasoning_effort`). Reasoning
  models now get a 4096-token cap, and a `stop_reason=length` reply with no text
  reports "output truncated before a recap was produced" instead of a vague
  "produced empty output".
- **Recap errors are prefixed once**: the recap package dropped its internal
  `recap: ` prefix, so callers rendering `recap failed: <err>` no longer print
  `recap failed: recap: ...`.

## [0.5.36] - 2026-12-30

### Changed
- **Collapsed tool cards no longer print a `⎿ ... (ctrl+o to expand)` row**: every
  collapsed card used to add a dim hint row under its header, which flooded the
  transcript once a turn ran a handful of tools. A collapsed card is now exactly
  its header line — hidden output adds no row, and `Ctrl+O` still expands the
  latest prompt's cards (the toggle is unchanged, it just is not advertised on
  every card).

## [0.5.35] - 2026-12-30

### Added
- **Automatic session recaps are configurable and fire sooner**: `[recap] idle_seconds`
  (default 60) sets how long the terminal must stay unfocused before pigo requests
  a background recap, replacing the hardcoded three-minute delay. Automatic recaps
  now also need only one completed turn instead of three, so returning to a fresh
  session produces a recap as well.

### Fixed
- **`/compact` now works in the TUI**: the status bar hinted `→ /compact` once the
  context passed 90%, but the TUI never intercepted the command — it fell through to
  the shared registry's placeholder builtin, whose action is a no-op, so typing it
  did nothing at all. `/compact` is now intercepted like `/rebuild`: the
  summarization runs off the tea loop under the pinned "Compacting conversation…"
  spinner, replaces the context with the summary plus the retained tail, reports the
  before/after token counts, and flags the session so `persist()` re-saves the
  flattened context linearly (resetting the branch cursor). A failure is reported and
  leaves the context unchanged, matching the REPL's `runManualCompact`.

## [0.5.34] - 2026-12-28

### Fixed
- **Expanding a long activity group no longer hides most of its cards**: the
  live inline region is capped to the terminal height and kept only its bottom
  rows, while an activity group stays one unflushable live block for the whole
  run. A dozen finished `bash` calls therefore showed thirteen cards collapsed
  but only three or four after `Ctrl+O` — each expanded card grows to eleven
  rows — with the group's summary line and the earlier cards silently cut off
  and reachable by no key (`pgup`/`pgdown` are no-ops inline, and the rows were
  not in scrollback yet). The finished prefix of an overflowing group is now
  printed into scrollback instead of being hidden: the summary line and the
  contiguous prefix of completed cards move up, only a still-running card stays
  live, and the remaining cards keep streaming below in order. A thought that
  arrives after the summary was printed renders separately rather than being
  dropped, a spilled group never re-prints its head or its cards when it
  closes, and `Ctrl+O` clears the screen and replays the whole transcript so the
  new expanded state is never mixed with stale scrollback.

## [0.5.33] - 2026-12-28

### Added
- **Provider-side `web_search` on the OpenAI Responses wire**: a new
  `web_search` tool is declared to the provider as
  `{"type":"web_search_preview"}`, so the search happens inside the same
  request — the model emits a `web_search_call` item that the backend resolves
  itself and folds into the response. No extra round trip, no new prompt to
  re-pay the per-turn prefix. The tool is wired through a `NativeTool` marker
  interface (`AgentTool` + `NativeType`) rather than a new tool kind, so the
  registry, tool policy and tool profiles need no special cases; the Chat
  Completions and Anthropic encoders skip native tools, an unknown
  `NativeType` is skipped rather than downgraded into an unexecutable function
  tool, and `Execute` is only a defensive backstop.
- **Repeatable harness token-efficiency benchmark**: `docs/token-efficiency-bench.sh`
  runs pigo, claude code, codex and opencode in empty directories against the
  same gateway, model and prompt, normalizes usage across harnesses, and writes
  per-run logs plus `results.tsv`; `docs/token-efficiency-benchmark.md` records
  the normalization rules, the measured rounds and the caveats.

### Changed
- **Skills index is one line per skill**: the `<available_skills>` block used to
  inject every skill's full description across four XML fields
  (name/description/location), so a 66-skill directory shipped 33KB — about 8.4k
  of a 9.4k-token system prompt — on every turn, with the per-field markup alone
  costing more than the summaries it wrapped. Each skill now occupies one dense
  line: name, a description summary bounded to 80 runes, and the absolute
  `SKILL.md` path. The skill's own file still carries the full description, so
  progressive disclosure becomes two-tier — the prompt shortlists candidates,
  the model reads the file for the spec. Descriptions collapse to a single line
  (a YAML block scalar would otherwise restructure the block) and are cut on a
  word boundary with an ellipsis; `disable-model-invocation`, `/skill-name` and
  the tool policy are unchanged.

### Fixed
- **Empty completed tool cards show a placeholder**: a finished tool with an
  empty result now renders a dim `(no output)` row in both collapsed and
  expanded states instead of looking blank after toggling `Ctrl+O`.
- **New tool cards keep the current `Ctrl+O` mode**: cards created while a
  prompt is still running inherit that prompt's expanded/collapsed preference
  instead of always starting collapsed. A new prompt resets the preference, and
  a `Ctrl+O` fallback into an earlier prompt does not change the current one.

## [0.5.32] - 2026-12-28

### Changed
- **Activity groups stay expanded**: `Ctrl+O` now only expands or collapses
  tool-card output (and standalone thought blocks) within the latest prompt.
  Collapsed cards keep their command headers and `... (ctrl+o to expand)` hint
  visible, and activity groups no longer collapse to a summary-only line.

## [0.5.31] - 2026-12-28

### Changed
- **Collapsible TUI tool cards**: tool calls now render collapsed by default as
  their header plus a dim `... (ctrl+o to expand)` hint. `Ctrl+O` expands the
  cards to show the response/diff output — capped at 10 physical rows with a
  trailing ellipsis instead of dumping every line — and collapses them again.
- **Prompt-scoped `Ctrl+O`**: expand/collapse applies only to the most recent
  prompt that has collapsible blocks, leaving earlier prompts untouched (falling
  back to the previous prompt when the latest has none). Mid-run `/steer` and
  `/goal` echoes, and replayed steering messages (via `runtime.IsSteeringPrompt`),
  no longer split the in-flight prompt's scope.
- **Merged activity groups**: consecutive assistant turns that only call tools
  with no visible assistant text between them now share one activity group and a
  single summary line (for example `ran 2 shell commands`). Activity groups stay
  expanded by default while the tool cards inside them remain collapsed, and a
  group extends until visible assistant text arrives or the run ends.

## [0.5.30] - 2026-12-28

### Added
- **Git shadow-index `/rewind` and bash mutation tracking**: foreground `bash`
  commands inside a git repository now capture pre/post tree snapshots through a
  temporary `GIT_INDEX_FILE` without touching the user's real `.git/index` or
  commit history. `/rewind` restores modified/deleted tracked files and removes
  newly created untracked files made via `bash`, while read-only commands create
  no restore points.
- **Bash unified diffs and compaction file tracking**: foreground `bash` edits
  attach `Details["modified_files"]` and a bounded unified `Details["diff"]`
  (32 KB cap), enabling colored diff rendering in REPL/TUI, statusline `+/-`
  line counts, and `<modified-files>` tracking during compaction (supporting
  both live `[]string` and JSON-reloaded `[]any` shapes).
- **Read-only `/plan` fallback for `bash-only`**: when tools are enabled but
  `FilterPlanTools` removes every tool (such as `tool_profile = "bash-only"`),
  Plan Mode temporarily provides read-only `read`, `grep`, and `find` tools and
  restores the original tool set on exit (`--no-tools` stays empty).

### Changed
- **Decoupled `memory`, `/swarm`, and review invalidation from
  `read`/`write`/`edit`**:
  - Memory auto-recall reminders and compaction checkpoint roots now bind
    directly to `env.Memory` even when `memory_search` is hidden by a profile.
  - Under `tool_profile` presets (`FromProfile = true`), `env.Swarm` stays
    available and attaches the `swarm` tool on demand when `/swarm` launches,
    while workers inherit the profile's tool set (e.g. `bash`-only). Explicit
    `--disallowed-tools swarm` and explicit `--allowed-tools` remain strictly
    fail-closed.
  - Post-`bash` mutation detection now notifies `DeliveryGate`, invalidates
    `EvidenceStore`, and triggers semantic invalidation just like `write`/`edit`.

## [0.5.29] - 2026-12-28

### Added
- **Tool profiles (`--tool-profile` / `tool_profile`)**: named presets to cut
  per-turn tool-schema token overhead — `full` (default, no restriction),
  `coding` (`read`, `write`, `edit`, `grep`, `find`, `bash`, `bash_output`,
  `kill_bash`), `minimal` (alias `four-tools`: `read`, `write`, `edit`, `bash`)
  and `bash-only` (alias `bash`). The CLI flag overrides `config.toml`, an
  explicit `--allowed-tools` overrides the preset allowlist, and
  `--disallowed-tools` always applies on top (deny wins). An unknown profile is
  a usage error (exit code 2), and `pigo doctor` flags an invalid `tool_profile`.
- **Toolset evaluation harness** (`internal/eval/toolset_bench.go`): deterministic
  file-editing scenarios run across tool-availability arms (default/full,
  coding, four-tools, bash-only), reporting pass/fail, protected-file checks,
  token usage and indicative cost estimates.

### Changed
- **Slimmer tool schemas and system prompt**: tool descriptions and JSON schemas
  for `read`, `write`, `edit`, `bash`, `grep`, `find`, `webfetch`, `websearch`,
  `memory`, `schedule`, `task` and `swarm` were tightened to reduce prompt
  tokens. The default base instruction now includes only the guidance for tools
  actually present in the run's tool set (`EnabledTools`), and skills are
  advertised whenever either `read` or `bash` can load them (with bash loading
  instructions when only `bash` is available).

### Removed
- **Breaking: the `todo` tool, `todoGuide` prompt text and
  `TodoReminderProvider` were removed.** The `coding` profile no longer lists
  `todo`, and existing `--allowed-tools` / `--disallowed-tools` / `allowed_tools`
  / `disallowed_tools` entries naming `todo` now fail tool-policy validation as
  an unknown tool.

## [0.5.28] - 2026-12-25

### Added
- **Next-prompt prediction mirrors the user's own tone from historical memory**:
  before predicting, pigo now reads the user's durable `user` / `feedback`
  memories relevant to the current topic plus the prompts they actually typed in
  recent sessions of the same project, then feeds a deduped, character-budgeted
  `<user_style>` block to the isolated prediction request and instructs the model
  to mirror how the user writes (language, wording, brevity, punctuation, tone)
  without changing what it predicts. Every source is optional and fail-open — a
  disabled memory store, unreadable session or failing search degrades to the
  previous plain prediction, and the lookup never bumps memory recall counts.

## [0.5.27] - 2026-12-25

### Added
- **Model-backed hooks (`prompt` / `agent`)**: alongside `command` hooks, a hook
  may now be `type = "prompt"` (one isolated, tool-free model completion over the
  hook instruction plus the event JSON) or `type = "agent"` (a sub-agent that may
  use the session's tools before deciding). Both answer with the same JSON
  decision protocol as command hooks (`decision` / `reason` / `additionalContext`
  / `updatedInput`), tolerating fenced or prose-wrapped replies; model or parse
  failures stay fail-open (warn and skip, never block). Evaluations run under the
  hook's timeout and re-read live session model state, so a mid-session `/model`
  switch applies to the next evaluation.
- **`[hooks]` in `config.toml`**: lifecycle hooks can now be declared in the
  global `config.toml` `[hooks]` table using the same `event → [{matcher, hooks}]`
  shape as `config.json`. Layers append-merge in firing order — global
  `config.json` < global `config.toml` < project `.pigo/config.json` (project
  hooks remain trust-gated).
- **`/hooks` slash command** (REPL and TUI): lists the hooks that actually apply
  in the current session — event, matcher, type, command or prompt summary,
  timeout and source file — and supports filtering by event name or free text.

### Changed
- Hook resolution now goes through a shared `ResolveHookLayers` / `MergeHookLayers`
  seam used by both the runtime and `/hooks`, and the model evaluator is wired
  into the REPL, TUI, headless and process-isolated sub-agent (`subagent_rpc`)
  drivers.

### Documentation
- README Hooks section documents the hook types, `config.toml` `[hooks]` syntax,
  layered resolution and `/hooks`; `config.toml.example` gains a commented
  `[hooks]` example.

## [0.5.26] - 2026-12-25

### Fixed
- **`/effort` thinking level now persists**: switching the reasoning-effort
  level with `/effort` (or its alias `/think`) now writes `thinking_level` to
  `config.toml`, so the choice survives the next launch; comments, ordering,
  and unrelated keys are preserved and the command reports the saved path.

## [0.5.25] - 2026-12-25

### Fixed
- **Slash command alias renamed to `/effort`**: corrected the reasoning-effort
  alias from `/effect` to `/effort` (still an alias of `/think`), including the
  CLI docs.

### Documentation
- Added impermanence-inspired interactive animations to the documentation web
  pages.

## [0.5.24] - 2026-12-24

### Fixed
- **Inline TUI scrollback & rendering stability**: deferred and chunked
  `tea.Println` scrollback flushes whenever live output or inline frame height
  shrinks to eliminate duplicate unrendered/rendered Markdown and chrome leaks;
  made `TruncateToWidth` / `WrapToWidth` ANSI-safe; fixed `subagentPanel`
  slice-bounds panic and narrow-width/single-line bounds across TUI panels;
  flushed buffered scrollback on quit, redrew flushed collapsibles on `Ctrl+O`,
  repainted startup banner on theme flip, and updated composer width before
  measuring height in `relayout`.
- **Single-tilde numeric range rendering**: prevented GFM single-tilde `~...~`
  parsing from turning numeric ranges (e.g. `2~3℃`, `-4~-6℃`, `1~2 级`) into
  strikethrough while preserving `~~strikethrough~~`, code spans/blocks, and
  URLs.
- **Markdown table cell inline-only rendering**: prevented cells starting with
  block-level Markdown syntax (such as `#`, `##`, `-`, `1.`, `>`, `---`) from
  rendering as headers/blocks or producing blank borderless rows under table
  headers.

## [0.5.23] - 2026-12-24

### Added
- **Task-aware Go semantic context (`[semantic]` / `--semantic`)**: opt-in
  `repo_map`, `symbol_inspect`, `blast_radius`, and syntax/version-checked
  `semantic_edit` tools backed by L0 `go/parser`, L1 `go/types`, and lazy
  single-workspace `gopls` (`Content-Length` JSON-RPC framing in
  `internal/jsonrpc`), automatically falling back to L0 when `gopls` is absent.
- **Silent automatic delivery verification gate (`[review]` / `--review`)**:
  runs `go build`, uncached `go test -json -count=1` (plus `-race` on
  `thorough`), and deterministic AST risk scanning (`test_weakened`,
  `//go:build`/`//go:embed`, exported API & concurrency checks) whenever Go
  files change in a run; automatically bounces build/test/test-weakening
  failures back to the agent (up to 2 retries) and prints a concise verified
  summary at run end with zero slash commands required.
- **Immutable Git baseline workspace & hardened recovery (`[workspace]` /
  `--workspace=worktree`)**: `internal/workspace` baseline snapshots, isolated
  candidate worktrees, complete `PatchSet` diffs, conflict-checked journaled
  patch application, `MutationService` optimistic SHA-256 checks,
  `BashJobStore.KillAndWait` process-group cleanup, and hardened `/rewind`.
- **Claude Code-style TUI `/btw` bottom overlay**: works both idle and mid-run
  without polluting the main transcript or persisted session, supports `c` to
  copy, `↑`/`↓`/`PgUp`/`PgDn` scrolling, bare `/btw` replay, and closes only on
  `Esc` (without interrupting an active run).

### Changed
- **Inline primary-screen TUI mode**: switched TUI from `AltScreen` + custom
  character-cell scrollbar to primary-screen inline rendering
  (`AltScreen: false`, `MouseModeNone`), flushing committed turns to native
  terminal scrollback via `tea.Println` so the terminal renders its native
  scrollbar, inertial scrolling, and text selection (full-screen modals
  `/theme`, `/config`, `/swarm` still declaratively use `AltScreen`).
- **Built-in slash commands ranked before skills**: TUI `/` autocomplete, REPL
  Tab completion, and `/help` now rank built-in commands ahead of installed
  skills, and registered previously missing `/memory` and `/rebuild` built-ins
  with a regression test.
- Updated bilingual docs (`docs/index.html`, `docs/web/features.html`,
  `docs/web/configuration.html`, `docs/web/slash-commands.html`) and
  `pigo doctor` feature validation.

## [0.5.22] - 2026-12-23

### Added
- **`/steer` non-interrupting guidance**: queue mid-run instructions via
  `/steer <instructions>` (or `/steer clear`) across runtime, REPL, TUI, and
  remote-control without interrupting an active run. Directives coalesce cleanly
  at turn boundaries via `GetSteeringMessages` / `GetFollowUpMessages`, and the
  TUI keeps the composer editable mid-run with a queued-steer badge on the
  spinner.
- **Antigravity-style `/plan` and `/goal`**:
  - `/plan [<task> | on | off | status | proceed | goal]` (plus idle
    `Shift+Tab` toggling in TUI) enters read-only Plan Mode, filtering mutating
    tools (`write`, `edit`, `bash`, `task`, `swarm`, `schedule_*`), capturing
    the drafted plan, and handing off cleanly to execution or an autonomous
    goal.
  - Upgraded `/goal [--tokens N] <objective> | pause | resume | cancel | clear`
    across both REPL and TUI with evidence-audit stop-hook continuation,
    per-run tool advertisement via `LoopConfig.TransformTools`, session
    reminder cloning, `Esc` pause support, and status bar mode indicators.
- **`/dream` enhancements**:
  - Wired `/dream`, `/dream --dry-run`, `/dream status`, and startup background
    consolidation into the TUI (via shared `internal/cli/dreamcmd`), with `Esc`
    cancellation for manual runs.
  - Added `[dream].model` config override in `config.toml` (resolved via
    `swarm.LLMResolver`, supporting built-in models, `connection:model`,
    `[swarm.models]` aliases, and `@<effort>`; CLI `--model` flags retain
    precedence).
  - Added lightweight SQLite recall tracking (`recall_count`,
    `last_recalled_at`) updated on `memory.Store.Search` hits and surfaced as
    advisory metadata in `/dream` consolidation prompts without creating
    `index.db` on dry-runs.
  - Added `/dream status` (REPL & TUI) and a `dream:` status block in `/memory`.

## [0.5.21] - 2026-12-23

### Added
- **`/swarm` multi-agent orchestration**: Antigravity & Claude Code-inspired
  `/swarm` command and `swarm` / `swarm_board` tools supporting named worker
  rosters, parallel fan-out (`n`, `tasks`, multi-model `models`), isolated git
  worktrees (`workspace="worktree"`), follow-up `send`, mid-session `model`
  switching, `wait`, `kill`, `status`, and `reset`, plus `[swarm]` /
  `[swarm.models]` configuration in `config.toml`.
- **Multi-LLM sub-agents**: both `swarm` workers and `task` sub-agents can run
  on a different model, provider, named connection (`<connection>:<model>`),
  `[swarm.models]` alias, or reasoning effort (`@<effort>`) than the main
  agent, with credential and `BaseURL` isolation and live `/model` & `/think`
  inheritance when omitted. Subagent status panels, headless stderr progress,
  and `pigo subagents` now display each worker's model.
- **`/swarm board`**: interactive full-screen TUI Swarm Board modal (Board /
  Workers / Models tabs, live 500ms refresh, inline expansion, `/` filtering,
  `p` posting, async `k` kill, `c` clear) and CLI/REPL/headless subcommands
  (`/swarm board [N] [--from <name>] [--kind <kind>]`,
  `/swarm board post [@target|--to <target>] <msg>`, `/swarm board clear`).

### Fixed
- Skip blank and carriage-return-only lines in TUI tool card output (`d3b35b1`).

## [0.5.20] - 2026-12-22

### Added
- `--session-id <id>` pins the id of a new session across headless, TUI, and
  REPL runs, mirroring Claude Code and Pi. It validates the id, rejects
  conflicts with `--resume`/`--continue`/`--fork-session`, and refuses an id
  that already exists.

## [0.5.19] - 2026-12-22

### Added
- Stop and SubagentStop hook inputs now include `last_assistant_message`,
  carrying the text of the final assistant message.
- PreToolUse `additionalContext` is appended to the executed tool's result as
  feedback text.
- Telemetry now reports `output_tokens` in the run summary, telemetry schema,
  and stream-json telemetry envelope; stream-json `turn_end` events also carry
  the response `model`.

## [0.5.18] - 2026-12-22

### Added
- **SDK per-session working directory**: `agent.WithWorkingDir(dir)` roots a
  session at an existing directory instead of the process cwd — the built-in
  file tools bound their workspace there, bash runs there, and the system
  prompt's Environment block and AGENTS.md discovery anchor there
  (`Session.WorkingDir()` reports the effective root). Task sub-agents inherit
  the root for tool access, so concurrent sessions can each work in their own
  checkout directory. The directory is validated and canonicalized
  (symlink-resolved) at `agent.New`; omitting the option keeps the previous
  behavior. Note the boundary: only the file tools are confined to the session
  root — bash is not sandboxed, same as the CLI. (#586)

## [0.5.17] - 2026-12-22

### Added
- **TUI themes**: built-in `auto`, `dark`, `light`, `dark-colorblind`,
  `light-colorblind`, `dark-ansi`, and `light-ansi` palettes, the `/theme`
  command, and an interactive picker with live preview, syntax-highlight toggle
  (`Ctrl+T`), Esc restore, and persistence to `config.toml`.
- **Claude Code-style `/config` command**: tabbed settings panel with search,
  scrolling indicators, right-aligned on/off values, direct
  `/config <key> [on|off]` updates, and `/config list`. Boolean changes are
  persisted back to `config.toml`; `show_thinking`, `show_tool_calls`, and
  `predict_prompt` were added.
- **External TUI status line**: `[status_line]` in `config.toml` runs an
  external command with Claude Code-compatible JSON on stdin (model, workspace,
  context, thinking/effort, cost/duration, session, transcript path). Output
  supports up to 6 ANSI-styled lines, and pigo mirrors the active session as a
  Claude JSONL transcript for commands such as `claude-powerline`.
- **Next-prompt prediction**: when `predict_prompt` is enabled, a completed
  response triggers an isolated background request that prefills the next
  prompt into the input box without overwriting a draft. Disabled by default.
- **Subagent status for Hyla**: the `task` tool publishes lifecycle snapshots
  under `$PIGO_HOME/subagents`, and `pigo subagents [--json] [--pane] [--session]`
  exposes them for Hyla's Subagents view.
- **Full-border Markdown tables** in TUI/REPL output, shared through the
  Markdown document renderer.
- `/theme` saves the selected palette to `config.toml`; `/config` adds live
  toggles for recap, thinking, tool-call display, and prompt prediction.

### Changed
- TUI status bar now follows the pigo-statusline powerline layout by default,
  with tool activity, subagent rows, and working spinner spacing refined.
- Tool-call cards can be hidden via `show_tool_calls = false`; Bash tool headers
  are capped at three lines instead of printing long scripts.
- Inline code no longer gets a dark background in rendered Markdown.
- Resumed TUI sessions replay persisted tool calls as real cards with inputs,
  results, and diffs instead of empty `· bash` placeholders.

### Fixed
- Corrected Anthropic cache token accounting in compaction/status usage.
- Enforced TUI project-trust gating for side-effect tools while keeping
  `--approve` and remote confirmation behavior working.
- Forwarded TUI `max_output_tokens` and `service_tier` through `RunConfig`.
- Rejected HTML and unknown formats on the `pigo session export` stdout path.

## [0.5.16] - 2026-12-22

### Added
- **Prompt-cache friendly LLM requests**:
  - Anthropic requests send the system prompt as a `cache_control` block and
    place ephemeral cache breakpoints on the last tool and last message block.
  - OpenAI Chat Completions and Responses requests carry `prompt_cache_key`
    set to the session id, so every turn of a session hits the same cache node.
- `agentcore.Usage` reports `CacheReadTokens` and `CacheWriteTokens`, parsed
  from OpenAI `prompt_tokens_details.cached_tokens` (and DeepSeek
  `prompt_cache_hit_tokens`), Anthropic `cache_read_input_tokens` /
  `cache_creation_input_tokens`, and Responses `input_tokens_details.cached_tokens`.
- Telemetry now exposes `input_tokens`, `cache_read_tokens`, and
  `cache_write_tokens` in `TelemetrySummary`, the stream-json `telemetry`
  envelope, and the `/status` telemetry block (`cache reads: read/input (%)`).

### Changed
- The current date is no longer embedded in the system prompt. It is delivered
  as an ephemeral per-turn `<system-reminder>` so the cached system prefix
  stays stable across days.

## [0.5.15] - 2026-12-22

### Fixed
- A bare ordered-list marker such as `2.` returned as the whole TUI reply is no
  longer rendered as a Markdown list item (which put it on a new indented
  line); it now stays on the reply line.

## [0.5.14] - 2026-12-22

### Added
- **Status bar**: the TUI bottom bar now renders the pigo-statusline powerline
  ribbon (directory, git, model, context usage) instead of the old ribbon.

### Changed
- TUI renders are cached and stream updates are batched, which reduces render
  work during token streaming.

### Fixed
- Reduced per-token allocations in the agent loop, compaction cutpoint, and
  provider hot paths.

## [0.5.13] - 2026-12-21

### Added
- **Claude Code-style session management**: sessions are attributed to their
  project (`sha256(abs cwd)` project id, shared with memory/dream), named with
  `--name`, and resumed by id, name, or transcript path. A bare `--resume`
  opens a project-scoped picker; `--continue` resumes the current project's
  most recent session; `--fork-session` copies a resumed conversation to a new
  id without touching the original. Session headers persist the name,
  connection, base URL, protocol, thinking level, system prompt, and active
  leaf, and resume restores non-secret runtime config with precedence
  CLI > session > `config.toml` > defaults. REPL and TUI gain `/resume`,
  `/rename`, `/branch`, and `/clear`; switching resets per-session view state.
  Hook payloads now include `transcript_path` for every event.
- **Tool-level admission control**: `--allowed-tools` / `--disallowed-tools`
  (repeatable, comma-separated, case-insensitive) narrow the tool set handed to
  the model, filling the gap between the full set and `--no-tools`. Deny wins
  over allow on conflict; task sub-agents inherit the boundary; an unknown tool
  name aborts with exit code 2 instead of being silently ignored. Because
  filtering happens at the tool-registration layer — before the side-effect
  confirmation gate — `--approve` waives confirmation prompts but cannot widen
  the boundary. Also configurable as `allowed_tools` / `disallowed_tools` in
  `config.toml`.
- **Self-update**: `pigo update` with no package name (or flags-only calls such
  as `pigo update --check`) now upgrades the pigo binary itself to the latest
  GitHub Release, replacing the executable in place (with a `sudo` hint when the
  target path needs elevated permissions). (#465, #466, #468)
- **Startup upgrade hint**: the TUI banner shows the version row and, when a
  newer release is available, a `Run pigo update to upgrade` hint backed by a
  24h cached background release check. (#467)

### Changed
- **`pigo update` semantics**: a no-argument `pigo update` no longer updates
  every installed package; it now self-updates the binary. Update packages
  individually with `pigo update <name>`. (#468)
- Internationalized the codebase: all user-facing strings and internal comments
  were translated from Chinese to English.
- Documented self-update and the revised `update` semantics in the README and
  the docs site.

## [0.4.3] - 2026-07-31

### Added
- Generic **task tool** for sub-agent fan-out, with a concurrency semaphore and
  a nesting guard; advertised in the system prompt. (#454, #458)
- **Sub-agent progress reporting**: `SubAgentProgressEvent` and a context-carried
  progress emitter (#453), surfaced through a loop-injected emitter (#455),
  printed to stderr in headless mode (#457), and shown in a multi-line sub-agent
  status panel in the TUI. (#456)
- TUI prompt-history navigation, plus sub-agent panel and credential fixes.
- Subagent-orchestration PRD and SPEC.

## [0.4.2] - 2026-07-31

### Added
- **Remote control**: pair a phone/browser with a running REPL over LAN. Includes
  a pairing token and session credential store (#438), LAN address / free-port
  resolver (#439), terminal Unicode QR renderer (#440), HTTP + WebSocket server
  (#441), a REPL bridge seam (#442), a responsive web SPA (#444), and REPL
  wiring with server hardening. (#443, #445)
- `--cwd`/`-C` flag to run pigo as if launched in a given working directory.
- `/think` slash command to switch reasoning effort at runtime.

### Fixed
- Avoid a slice panic when persisting a session after compaction.
- Auto-scroll the TUI to the newest output on submit.

## [0.4.1] - 2026-07-30

### Added
- **User-extensible hooks**: core `internal/hooks` infrastructure (#417), layered
  `ConfigLayer.Hooks` with append-merge (#418), an `InstallHooks` assembly helper
  (#419), and wiring for PreToolUse/PostToolUse (#420), UserPromptSubmit with
  block + one-shot injection (#421), Stop/SubagentStop (#422), SessionStart (#423),
  and a `HookNotifier` for observer events (#424), converged across all six
  drivers (#425).
- Runnable hook examples, README Hooks section, and security notes (#426).
- `config.toml.example` template and a TUI screenshot for the README.

### Fixed
- Bound the hook runner timeout with `WaitDelay` so orphaned grandchildren can't
  block `Run`. (#437)
- Show tool arguments in the TUI tool-card header.

## [0.4.0] - 2026-07-29

### Added
- **Full-screen TUI** (Bubble Tea v2): skeleton with default entry gating (#384),
  theme layer and width-aware rendering (#385), a persistent bottom status bar
  (#386), an AgentEvent→`tea.Msg` bridge (#387), streaming transcript with
  viewport scrolling (#388), rich tool-call cards (#389), multi-line input with
  CJK editing and two-stage interrupt (#390), slash commands with an autocomplete
  popup (#391), and real run-seam binding with session resume/persistence. (#392)
- Startup logo + config splash, image paste (Ctrl+V/Cmd+V), multi-line paste
  collapsed into a placeholder, and mouse-selection copy.
- lipgloss v2 upgrade; slash-command registry sunk into `internal/cli/prompts`. (#393)
- TUI agent PRD and SPEC.

### Fixed
- Numerous TUI rendering fixes: scrollbar visibility and alignment across
  reflows, Shift+Enter newline reliability (with Ctrl+J/Alt+Enter fallbacks),
  CJK/IME input, terminal query-reply leakage into the input box, and blank-line
  turn separation. (#403–#416)

## [0.3.7] - 2026-07-28

### Added
- **Prompt templates**: shell-style arg tokenizer (#344) and expansion engine
  (#332) with tiered slash-command priority (#335), argument-hint frontmatter
  (#334), `--prompt-template`/`--no-prompt-templates` flags (#339), settings-tier
  `prompts` from `config.toml` (#338), project-level `.pigo/prompts` when trusted
  (#337), `~/.pigo/prompts` alongside legacy `~/.pigo/commands` (#336), and
  autocomplete/`/help` listings with argument-hint and source tier. (#340, #341)
- Install prompt packages to `~/.pigo/prompts`. (#342)
- Honor `~/.config/pigo/config.toml` over built-in defaults.

### Changed
- Large CLI refactor: `cmd/pigo/main.go` converged to a thin entry, with the REPL,
  `/status`, `/btw`, `/goal`, headless/subagent paths, pkgcmd, run-assembly,
  provider resolution, config loading, trust glue, and UI helpers each migrated
  into dedicated `internal/cli/*` packages. (#357–#369)

### Fixed
- Include the model in the Anthropic Messages request body.
- Gitignore pigo config files to avoid committing API keys.

## [0.3.6] - 2026-07-27

### Fixed
- Handle Ctrl+D/Ctrl+C as CSI-u reports in the REPL. (#329)
- Allow file tools to reach the advertised skills dir. (#327)
- Align the cursor with wide CJK runes in the line editor.

### Added
- Documented the interactive REPL and slash commands in `index.html`.

## [0.3.5] - 2026-07-27

### Added
- **Multi-line REPL input**: multi-line buffer with a cursor (#313), Shift+Enter
  newline / plain-Enter submit (#314), cross-line cursor movement and
  Home/End/Ctrl+A/E (#315), mid-line editing and line-merging backspace (#316),
  trailing-backslash line continuation (#317), full-line rendering with cursor
  repositioning (#318), and history record/restore. (#319)
- **Model-invoked skills**: name/description validation and
  disable-model-invocation (#301), a `FormatSkillsForPrompt` renderer (#302),
  `<available_skills>` injection into the system prompt (#303), and run-assembly
  wiring. (#304)
- `/status` slash command with env/credentials/telemetry sections and runtime
  config + context rendering, retaining telemetry across runs. (#291–#297)

## [0.3.4] - 2026-07-24

### Added
- **`/btw` side-thread**: command skeleton (#279), multi-turn follow-up and exit
  interaction (#280), bare `/btw` to reopen the most recent side thread (#281),
  and per-thread model/thinking overrides. (#282)
- **`/goal` autonomous mode** (mirrors pi-goal / Claude Code goal). (#278)
- Bundle built-in skills and install them on first run. (#277)
- Browse prior REPL inputs with up/down arrows on a blank line.

## [0.3.3] - 2026-07-24

### Added
- Render assistant replies as Markdown in the REPL. (#276)
- Cycle REPL input suggestions with the up/down arrows. (#275)

## [0.3.2] - 2026-07-24

### Added
- Recent-input suggestions in the REPL. (#274)

## [0.3.1] - 2026-07-24

### Added
- **pi-extension hosting**: an embedded Node host (`pihost.mjs`) to run pi
  extensions (#263), routing extension launchers through it (#264), plus
  `Plugin.CallCommand` / `Manager.Commands` command aggregation (#262) and
  `commands/call` wire types (#268), registering plugin commands as slash
  commands with prompt injection. (#265)

## [0.3.0] - 2026-07-23

### Added
- **Harness engineering**: a generic system-reminder dynamic-context injection
  mechanism (#248), a unified tool-result trimming budget in the tool executor
  (#250), structured harness telemetry collection (#251), and classification
  with bounded retries for tool-execution failures. (#252)
- `--thinking-level` flag with layered config resolution. (#246)
- **Model-name → provider inference**: an inference table (#234) wired into
  `resolveProvider` (#235) and documented in the README/`--help`. (#236)
- Output byte cap and head/tail preview truncation for the bash tool. (#249)
- Harness capability matrix and baseline docs; `internal` package diagrams.

### Fixed
- Model-quality degradation and strict-gateway compatibility issues. (#240–#244)

## [0.2.1] - 2026-07-22

### Added
- Chinese-market providers: Qianfan, Volcengine Ark, DashScope (Bailian), and
  Hunyuan. (#232)
- README architecture overview with the two-layer agent-loop flowchart and the
  runtime layering diagram.

## [0.2.0] - 2026-07-22

### Added
- **Provider registry**: a central registry as the single source of truth (#182),
  provider-derived API-key resolution (#183), a `--provider` flag to select a
  built-in provider (#184), base-URL override precedence (#185), and wiring for
  all OpenAI-protocol (#186) and Anthropic-Messages (#187) providers, with
  special-auth parameter validation. (#188)
- Curated model catalog expanded with 11 providers and curated models. (#189)
- **The companion book** *Writing the pi Agent in Go*: `book/` scaffolding with a
  pandoc + xelatex + ElegantBook build pipeline (#200), a full 10-chapter outline
  (#201), the introduction (#202), all chapters 1–10 and the afterword
  (#204, #212–#221), sample figures, and a PDF pipeline with SVG embedding. (#205)

### Changed
- Renamed `manual.html` to `index.html` and made the docs site bilingual (zh/en).

## [0.1.2] - 2026-07-20

### Added
- One-click install script (`install.sh`).
- REPL tool-status line coloring: green on success, red on failure.

## [0.1.1] - 2026-07-20

### Added
- CI GitHub Action and goreleaser support.

## [0.1.0] - 2026-07-20

Initial public release. pigo lands as a working Go re-implementation of the pi
coding agent.

### Added
- **Agent core**: an `EventStream` mechanism (#18), a tool registry with JSON
  Schema validation (#19), streaming backfill (#20), three-phase tool execution
  (#21), parallel & sequential batch tool execution (#22), and the two-layer
  agent loop `runLoop`. (#23)
- **Provider layer**: a unified `Provider` interface with a dual failure model
  (#25), a shared transport driver (SSE + retry + dual watchdogs) (#26),
  three-stage thinking normalization (#27), decoders for Anthropic Messages
  (#63), OpenAI-compatible (#29), and Gemini (#30), and the first concrete
  providers — Bedrock/OpenRouter/Ollama. (#33)
- **Built-in tools**: `read` (#34), `write` (#35), `edit` with diff (#36),
  `bash` with streaming/timeout/cancellation (#37), `grep`/`find`/`ls` honoring
  `.gitignore` (#38), `todo` task tracking (#127), and `webfetch`. (#128)
- **Model & auth**: a model registry and provider directory (#31), plus OAuth
  and API-key resolution. (#32)
- **Security**: an in-process sandbox gate and secret redaction. (#44)
- **Run modes**: a headless/stdio mode and the `pigo` CLI entry (#39),
  headless/stream-json runs carrying a session id with resume support (#176),
  and `--system-prompt` / `--append-system-prompt`. (#180)
- **System prompt & config**: system-prompt assembly with `AGENTS.md` injection
  (#40) and a layered configuration system. (#42)
- **Sessions**: local JSONL persistence and resume (#43); a session tree with
  id/parentId and v3 migration (#121); `/fork`, `/clone` (#122), `/tree`
  navigation (#123), `/export`/`/import` (#124), and `/copy` + `/session`. (#125)
- **Context compaction**: token accounting and trigger detection (#117),
  `FindCutPoint` (#118), summary generation with on-disk `CompactionEntry` (#119),
  and the `/compact` command with automatic loop compaction. (#120)
- **Extensibility**: sub-agent orchestration, skills, and slash-commands (#45);
  a plugin system with a subprocess JSON-RPC 2.0 protocol (#132) and lifecycle
  event subscription (#133); project trust (#134); and process-isolated
  sub-agent mode. (#135)
- **Package manager**: a lockfile and install-dir conventions (#154), `npm:<name>`
  reference parsing (#155), npm detection and content fetch (#156), pi package
  classification (#157), distribution of extensions (#158), skills (#159),
  prompts/commands (#160), and themes (#161), plus `pigo install` (#162),
  `list` + `uninstall` (#163), and `update`. (#164)
- **Interactive TUI** (bubbletea v2) with a lipgloss theme layer, width-aware
  rendering, Markdown output, streaming spinners, tool-call cards, viewport
  scrolling, role-styled transcripts, action slash-commands, and a model picker.
  (#41, #89–#95, #103)
- Image input as content blocks with two-provider encoding. (#126)
- Switched to `spf13/pflag` (#87) and split `internal/agent` into `agentcore`,
  `provider`, `agenttool`, and `runtime` leaf packages with a verified layering
  DAG. (#74–#79)

[Unreleased]: https://github.com/smallnest/pigo/compare/v0.5.47...HEAD
[0.5.47]: https://github.com/smallnest/pigo/compare/v0.5.46...v0.5.47
[0.5.46]: https://github.com/smallnest/pigo/compare/v0.5.45...v0.5.46
[0.5.45]: https://github.com/smallnest/pigo/compare/v0.5.44...v0.5.45
[0.5.44]: https://github.com/smallnest/pigo/compare/v0.5.43...v0.5.44
[0.5.43]: https://github.com/smallnest/pigo/compare/v0.5.42...v0.5.43
[0.5.42]: https://github.com/smallnest/pigo/compare/v0.5.41...v0.5.42
[0.5.41]: https://github.com/smallnest/pigo/compare/v0.5.40...v0.5.41
[0.5.40]: https://github.com/smallnest/pigo/compare/v0.5.39...v0.5.40
[0.5.39]: https://github.com/smallnest/pigo/compare/v0.5.38...v0.5.39
[0.5.38]: https://github.com/smallnest/pigo/compare/v0.5.37...v0.5.38
[0.5.37]: https://github.com/smallnest/pigo/compare/v0.5.36...v0.5.37
[0.5.36]: https://github.com/smallnest/pigo/compare/v0.5.35...v0.5.36
[0.5.32]: https://github.com/smallnest/pigo/compare/v0.5.31...v0.5.32
[0.5.31]: https://github.com/smallnest/pigo/compare/v0.5.30...v0.5.31
[0.5.30]: https://github.com/smallnest/pigo/compare/v0.5.29...v0.5.30
[0.5.29]: https://github.com/smallnest/pigo/compare/v0.5.28...v0.5.29
[0.5.28]: https://github.com/smallnest/pigo/compare/v0.5.27...v0.5.28
[0.5.27]: https://github.com/smallnest/pigo/compare/v0.5.26...v0.5.27
[0.5.26]: https://github.com/smallnest/pigo/compare/v0.5.25...v0.5.26
[0.5.25]: https://github.com/smallnest/pigo/compare/v0.5.24...v0.5.25
[0.5.24]: https://github.com/smallnest/pigo/compare/v0.5.23...v0.5.24
[0.5.23]: https://github.com/smallnest/pigo/compare/v0.5.22...v0.5.23
[0.5.22]: https://github.com/smallnest/pigo/compare/v0.5.21...v0.5.22
[0.5.21]: https://github.com/smallnest/pigo/compare/v0.5.20...v0.5.21
[0.5.20]: https://github.com/smallnest/pigo/compare/v0.5.19...v0.5.20
[0.5.19]: https://github.com/smallnest/pigo/compare/v0.5.18...v0.5.19
[0.5.18]: https://github.com/smallnest/pigo/compare/v0.5.17...v0.5.18
[0.5.17]: https://github.com/smallnest/pigo/compare/v0.5.16...v0.5.17
[0.5.16]: https://github.com/smallnest/pigo/compare/v0.5.15...v0.5.16
[0.5.15]: https://github.com/smallnest/pigo/compare/v0.5.14...v0.5.15
[0.5.14]: https://github.com/smallnest/pigo/compare/v0.5.13...v0.5.14
[0.5.13]: https://github.com/smallnest/pigo/compare/v0.4.3...v0.5.13
[0.4.3]: https://github.com/smallnest/pigo/compare/v0.4.2...v0.4.3
[0.4.2]: https://github.com/smallnest/pigo/compare/v0.4.1...v0.4.2
[0.4.1]: https://github.com/smallnest/pigo/compare/v0.4.0...v0.4.1
[0.4.0]: https://github.com/smallnest/pigo/compare/v0.3.7...v0.4.0
[0.3.7]: https://github.com/smallnest/pigo/compare/v0.3.6...v0.3.7
[0.3.6]: https://github.com/smallnest/pigo/compare/v0.3.5...v0.3.6
[0.3.5]: https://github.com/smallnest/pigo/compare/v0.3.4...v0.3.5
[0.3.4]: https://github.com/smallnest/pigo/compare/v0.3.3...v0.3.4
[0.3.3]: https://github.com/smallnest/pigo/compare/v0.3.2...v0.3.3
[0.3.2]: https://github.com/smallnest/pigo/compare/v0.3.1...v0.3.2
[0.3.1]: https://github.com/smallnest/pigo/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/smallnest/pigo/compare/v0.2.1...v0.3.0
[0.2.1]: https://github.com/smallnest/pigo/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/smallnest/pigo/compare/v0.1.2...v0.2.0
[0.1.2]: https://github.com/smallnest/pigo/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/smallnest/pigo/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/smallnest/pigo/releases/tag/v0.1.0

