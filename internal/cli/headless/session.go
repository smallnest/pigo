// Package headless drives pigo's non-interactive run paths: the print /
// stream-json headless run, the session listing/resume helpers, and the
// process-isolated sub-agent JSON-RPC server (--subagent-rpc).
//
// This file gives headless / stream-json runs the same session persistence and
// resume the interactive REPL has (cmd/pigo/interactive.go). Before this, a
// headless run built an in-memory AgentContext and threw it away on exit, so
// `--output-format stream-json` emitted no session id and `--resume`/`--continue`
// only worked in the REPL.
//
// Now a headless run is backed by a session file: resuming seeds the context
// from a prior session (and re-anchors the branch leaf), a fresh run creates a
// new session, and in both cases the run's newly produced messages are appended
// after it completes. The session id is threaded into the run so it appears in
// the first stream-json event (mirrors pi/Claude Code) and can be passed back via
// --resume to continue the run.
package headless

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/session"
)

// SessionStore returns the session store rooted at ~/.pigo/sessions (or under
// PIGO_HOME when set), creating the directory on first use. It is shared by the
// headless run path and the interactive REPL.
func SessionStore() (*session.Store, error) {
	dir := os.Getenv("PIGO_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("resolve home dir: %w", err)
		}
		dir = filepath.Join(home, ".pigo")
	}
	return session.NewStore(filepath.Join(dir, "sessions"))
}

// PrintSessions prints all stored sessions, most-recent first, to out.
func PrintSessions(out io.Writer) error {
	store, err := SessionStore()
	if err != nil {
		return err
	}
	headers, err := store.List()
	if err != nil {
		return err
	}
	if len(headers) == 0 {
		fmt.Fprintln(out, "no sessions")
		return nil
	}
	PrintSessionList(out, headers, false)
	return nil
}

// PrintSessionsForProject prints the sessions attributed to cwd, most-recent
// first. It is the default scope for the resume picker and for `pigo session
// list --project`.
func PrintSessionsForProject(out io.Writer, cwd string) error {
	store, err := SessionStore()
	if err != nil {
		return err
	}
	headers, err := store.ListForProject(cwd)
	if err != nil {
		return err
	}
	if len(headers) == 0 {
		fmt.Fprintln(out, "no sessions in this project")
		return nil
	}
	PrintSessionList(out, headers, false)
	return nil
}

// FormatSessionList renders session headers in the shared listing format used
// by `pigo session list`, `--list-sessions`, the resume picker, and the REPL /
// TUI `/resume` listing. When numbered is true each row starts with a 1-based
// selector so the user can pick with `/resume <n>`.
func FormatSessionList(headers []session.SessionHeader, numbered bool) string {
	var b strings.Builder
	for i, h := range headers {
		if numbered {
			fmt.Fprintf(&b, "%3d. ", i+1)
		}
		label := h.DisplayName()
		if h.Name != "" {
			label += " (" + h.ID + ")"
		}
		model := h.Model
		if h.Provider != "" {
			if model != "" {
				model += " (" + h.Provider + ")"
			} else {
				model = "(" + h.Provider + ")"
			}
		}
		if model == "" {
			model = "-"
		}
		fmt.Fprintf(&b, "%s  %s  %s", label, h.UpdatedAt.Local().Format("2006-01-02 15:04"), model)
		if h.Cwd != "" {
			fmt.Fprintf(&b, "  %s", h.Cwd)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// PrintSessionList writes FormatSessionList to out.
func PrintSessionList(out io.Writer, headers []session.SessionHeader, numbered bool) {
	fmt.Fprint(out, FormatSessionList(headers, numbered))
}

// MostRecentSessionID returns the id of the most recently updated session, or
// "" if there are none. It spans every project and is kept for callers that
// explicitly want a global view; --continue uses MostRecentProjectSessionID.
func MostRecentSessionID() (string, error) {
	store, err := SessionStore()
	if err != nil {
		return "", err
	}
	headers, err := store.List()
	if err != nil {
		return "", err
	}
	if len(headers) == 0 {
		return "", nil
	}
	return headers[0].ID, nil
}

// MostRecentProjectSessionID returns the id of the most recently updated session
// attributed to cwd, or "" when the project has no sessions.
func MostRecentProjectSessionID(cwd string) (string, error) {
	store, err := SessionStore()
	if err != nil {
		return "", err
	}
	headers, err := store.ListForProject(cwd)
	if err != nil {
		return "", err
	}
	if len(headers) == 0 {
		return "", nil
	}
	return headers[0].ID, nil
}

// ResolveSessionRef resolves a --resume reference to a stored session header.
// A reference naming an existing file is imported as a new session (the
// original transcript is left untouched), which gives --resume <path.jsonl>
// Claude Code's transcript-path entry point without writing outside the store.
// Otherwise the reference is resolved as an exact session id or a session name
// (current project preferred).
func ResolveSessionRef(ref, cwd string) (session.SessionHeader, error) {
	store, err := SessionStore()
	if err != nil {
		return session.SessionHeader{}, err
	}
	return ResolveSessionRefInStore(store, ref, cwd, time.Now().UTC())
}

// ResolveSessionRefInStore is ResolveSessionRef against an explicit store, so
// tests and embedders can supply their own directory.
func ResolveSessionRefInStore(store *session.Store, ref, cwd string, now time.Time) (session.SessionHeader, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return session.SessionHeader{}, fmt.Errorf("%w: empty reference", session.ErrSessionNotFound)
	}
	if info, err := os.Stat(ref); err == nil && !info.IsDir() {
		abs, absErr := filepath.Abs(ref)
		if absErr == nil && filepath.Dir(abs) == store.Dir() && strings.HasSuffix(abs, ".jsonl") {
			id := strings.TrimSuffix(filepath.Base(abs), ".jsonl")
			if h, err := store.LoadResumed(id); err == nil {
				return h.Header, nil
			}
		}
		h, _, err := store.Import(ref, now)
		if err != nil {
			return session.SessionHeader{}, fmt.Errorf("import transcript %s: %w", ref, err)
		}
		return h, nil
	}
	return store.Resolve(ref, cwd)
}

// PickSession prints a numbered list of headers and reads a 1-based selection
// from in. It is used by `--resume` with no argument on an interactive
// terminal.
func PickSession(in io.Reader, out io.Writer, headers []session.SessionHeader) (session.SessionHeader, error) {
	if len(headers) == 0 {
		return session.SessionHeader{}, fmt.Errorf("no sessions to resume")
	}
	fmt.Fprintln(out, "sessions (most recent first):")
	PrintSessionList(out, headers, true)
	fmt.Fprint(out, "resume which session? ")
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return session.SessionHeader{}, err
	}
	choice := strings.TrimSpace(line)
	if choice == "" {
		return session.SessionHeader{}, fmt.Errorf("no session selected")
	}
	n, convErr := strconv.Atoi(choice)
	if convErr != nil || n < 1 || n > len(headers) {
		return session.SessionHeader{}, fmt.Errorf("invalid selection %q (want 1..%d)", choice, len(headers))
	}
	return headers[n-1], nil
}

// headlessSession is the session state backing one headless run: the store, the
// header (whose ID is the session id emitted and used for resume), and the
// branch-tracking cursor (curLeaf/persisted) so the run's messages append as a
// branch descending from the resumed leaf rather than flattening the tree.
type headlessSession struct {
	store   *session.Store
	header  session.SessionHeader
	curLeaf string // active leaf id to descend from; "" for a fresh session
	// persisted is the number of agentCtx.Messages already on disk before the
	// run; persist appends only Messages[persisted:] as a new branch.
	persisted int
	// The fields below are the runtime configuration the run actually used,
	// refreshed onto the header before persisting so a resumed run does not
	// write back the original session's stale values (matching the REPL/TUI).
	model         string
	provider      string
	connection    string
	baseURL       string
	protocol      string
	thinkingLevel string
}

// sessionOpenConfig carries the session identity and non-secret runtime config
// a headless run stamps onto a fresh header (or refreshes on resume).
type sessionOpenConfig struct {
	ResumeID      string
	SessionID     string
	Name          string
	Model         string
	ProviderName  string
	Connection    string
	BaseURL       string
	Protocol      string
	ThinkingLevel string
	SystemPrompt  string
}

// openHeadlessSession resolves the session backing a headless run: it resumes an
// existing session when resumeID is set (seeding priorMsgs and re-anchoring the
// branch leaf) or creates a fresh session header otherwise. It returns the prior
// messages to seed into the context ahead of the new prompt, plus the session
// state used to persist the run afterward.
func openHeadlessSession(resumeID, model, providerName, sysPrompt string) (agentcore.MessageList, headlessSession, error) {
	return openHeadlessSessionWithConfig(sessionOpenConfig{
		ResumeID:     resumeID,
		Model:        model,
		ProviderName: providerName,
		SystemPrompt: sysPrompt,
	})
}

// openHeadlessSessionWithConfig is the full form of openHeadlessSession.
func openHeadlessSessionWithConfig(cfg sessionOpenConfig) (agentcore.MessageList, headlessSession, error) {
	store, err := SessionStore()
	if err != nil {
		return nil, headlessSession{}, err
	}
	if cfg.ResumeID != "" && cfg.SessionID != "" {
		return nil, headlessSession{}, fmt.Errorf("--session-id cannot be combined with --resume")
	}
	now := time.Now().UTC()

	if cfg.ResumeID != "" {
		res, err := store.LoadResumed(cfg.ResumeID)
		if err != nil {
			return nil, headlessSession{}, err
		}
		h := res.Header
		// A resumed header keeps its own SystemPrompt when present so the run is
		// faithful to the original session.
		if h.SystemPrompt == "" {
			h.SystemPrompt = cfg.SystemPrompt
		}
		applyHeadlessConfig(&h, cfg)
		return res.Messages, headlessSession{
			store:         store,
			header:        h,
			curLeaf:       res.LeafID,
			persisted:     len(res.Messages),
			model:         cfg.Model,
			provider:      cfg.ProviderName,
			connection:    cfg.Connection,
			baseURL:       cfg.BaseURL,
			protocol:      cfg.Protocol,
			thinkingLevel: cfg.ThinkingLevel,
		}, nil
	}

	id, err := store.NewSessionID(cfg.SessionID, now)
	if err != nil {
		return nil, headlessSession{}, err
	}
	header := session.SessionHeader{
		ID:            id,
		CreatedAt:     now,
		UpdatedAt:     now,
		Name:          strings.TrimSpace(cfg.Name),
		Model:         cfg.Model,
		Provider:      cfg.ProviderName,
		Connection:    cfg.Connection,
		BaseURL:       cfg.BaseURL,
		Protocol:      cfg.Protocol,
		ThinkingLevel: cfg.ThinkingLevel,
		SystemPrompt:  cfg.SystemPrompt,
		Cwd:           headlessCwd(),
	}
	return nil, headlessSession{
		store:         store,
		header:        header,
		curLeaf:       "",
		persisted:     0,
		model:         cfg.Model,
		provider:      cfg.ProviderName,
		connection:    cfg.Connection,
		baseURL:       cfg.BaseURL,
		protocol:      cfg.Protocol,
		thinkingLevel: cfg.ThinkingLevel,
	}, nil
}

// applyHeadlessConfig refreshes the resolved non-secret runtime config onto a
// resumed header so the file records what the run actually used.
func applyHeadlessConfig(h *session.SessionHeader, cfg sessionOpenConfig) {
	if cfg.Model != "" {
		h.Model = cfg.Model
	}
	if cfg.ProviderName != "" {
		h.Provider = cfg.ProviderName
	}
	if cfg.Connection != "" {
		h.Connection = cfg.Connection
	}
	if cfg.BaseURL != "" {
		h.BaseURL = cfg.BaseURL
	}
	if cfg.Protocol != "" {
		h.Protocol = cfg.Protocol
	}
	if cfg.ThinkingLevel != "" {
		h.ThinkingLevel = cfg.ThinkingLevel
	}
}

// headlessCwd returns the absolute working directory the run executes in, used
// to attribute the session to a project (SessionHeader.Cwd → project id) so a
// later /dream pass can distill this session under the right project scope. An
// unresolvable cwd yields "" (the session stays unattributed) rather than
// aborting the run.
func headlessCwd() string {
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return wd
}

// persist appends the messages produced during the run — everything in
// agentCtx.Messages past what was already on disk — as a branch descending from
// the resumed leaf, matching how the REPL grows a session tree (AppendBranch).
// It is a no-op when the run produced nothing new. Errors are returned for the
// caller to surface; the run's output has already been emitted regardless.
func (hs *headlessSession) persist(agentCtx *agentcore.AgentContext) error {
	// Compaction can rebuild agentCtx.Messages to fewer entries than were on disk
	// before the run (loop.go maybeAutoCompact replaces the slice). Clamp the
	// cursor so the tail slice stays in bounds; when the context shrank there is
	// nothing new to append past what compaction kept.
	if hs.persisted > len(agentCtx.Messages) {
		hs.persisted = len(agentCtx.Messages)
	}
	tail := agentCtx.Messages[hs.persisted:]
	if len(tail) == 0 {
		return nil
	}
	// Refresh the header with the model/provider the run actually used so a
	// resumed session's metadata is not written back stale (matching the REPL).
	if hs.model != "" {
		hs.header.Model = hs.model
	}
	if hs.provider != "" {
		hs.header.Provider = hs.provider
	}
	if hs.connection != "" {
		hs.header.Connection = hs.connection
	}
	if hs.baseURL != "" {
		hs.header.BaseURL = hs.baseURL
	}
	if hs.protocol != "" {
		hs.header.Protocol = hs.protocol
	}
	if hs.thinkingLevel != "" {
		hs.header.ThinkingLevel = hs.thinkingLevel
	}
	hs.header.UpdatedAt = time.Now().UTC()
	leaf, err := hs.store.AppendBranch(hs.header, hs.curLeaf, tail)
	if err != nil {
		return err
	}
	hs.curLeaf = leaf
	hs.persisted = len(agentCtx.Messages)
	return nil
}
