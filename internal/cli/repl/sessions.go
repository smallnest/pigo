// This file implements the session-management slash commands shared by the
// line-based REPL: /resume, /rename, /branch, and /clear. They follow Claude
// Code's session model: every switch keeps the previous session intact on disk,
// branches get a fresh id, and /clear saves the old conversation before opening
// an empty one.
package repl

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli"
	"github.com/smallnest/pigo/internal/cli/headless"
	"github.com/smallnest/pigo/internal/session"
)

// applyResumedSession swaps the live REPL onto an already-loaded session state:
// runtime config, header, context, branch cursor, hook binding, side-thread,
// and telemetry. It rolls nothing into place if the session's transport cannot
// be resolved.
func applyResumedSession(deps *replDeps, res session.Resumed) error {
	if err := cli.RestoreSessionRuntime(deps.live, res.Header, nil); err != nil {
		return err
	}
	deps.header = res.Header
	deps.agentCtx.Messages = res.Messages
	if res.Header.SystemPrompt != "" {
		deps.agentCtx.SystemPrompt = res.Header.SystemPrompt
	}
	deps.curLeaf = res.LeafID
	deps.persisted = len(res.Messages)
	deps.hookDeps.SessionID = res.Header.ID
	if p, err := deps.store.Path(res.Header.ID); err == nil {
		deps.hookDeps.TranscriptPath = p
	} else {
		deps.hookDeps.TranscriptPath = ""
	}
	deps.lastBtw = nil
	deps.lastBtwBase = 0
	if deps.telemetry != nil {
		deps.telemetry.Reset()
	}
	return nil
}

// runResume handles "/resume" (list the current project's sessions),
// "/resume --all" (list every project), and "/resume <n|id|name>" (switch).
func runResume(out io.Writer, deps *replDeps, line string) {
	args := strings.TrimSpace(strings.TrimPrefix(line, "/resume"))
	showAll := false
	if args == "--all" || strings.HasPrefix(args, "--all ") {
		showAll = true
		args = strings.TrimSpace(strings.TrimPrefix(args, "--all"))
	}

	headers, err := sessionChoices(deps, showAll)
	if err != nil {
		fmt.Fprintf(out, "pigo: cannot list sessions: %v\n", err)
		return
	}

	if args == "" {
		if len(headers) == 0 {
			if showAll {
				fmt.Fprintln(out, "no sessions")
			} else {
				fmt.Fprintln(out, "no sessions in this project (run /resume --all to list all sessions)")
			}
			return
		}
		fmt.Fprintln(out, "sessions (most recent first):")
		fmt.Fprint(out, headless.FormatSessionList(headers, true))
		fmt.Fprintln(out, "switch with /resume <n> or /resume <id|name>")
		return
	}

	cli.PersistTurn(out, deps)

	var target session.SessionHeader
	if n, convErr := strconv.Atoi(args); convErr == nil {
		if n < 1 || n > len(headers) {
			fmt.Fprintf(out, "invalid selection %q — run /resume to list sessions (1..%d)\n", args, len(headers))
			return
		}
		target = headers[n-1]
	} else {
		target, err = headless.ResolveSessionRefInStore(deps.store, args, deps.cwd, time.Now().UTC())
		if err != nil {
			fmt.Fprintf(out, "pigo: cannot resume %q: %v\n", args, err)
			return
		}
	}

	res, err := deps.store.LoadResumed(target.ID)
	if err != nil {
		fmt.Fprintf(out, "pigo: cannot load session %s: %v\n", target.ID, err)
		return
	}
	if err := applyResumedSession(deps, res); err != nil {
		fmt.Fprintf(out, "pigo: cannot restore session %s runtime: %v\n", target.ID, err)
		return
	}
	fmt.Fprintf(out, "resumed session %s (%d messages)\n", res.Header.DisplayName(), len(res.Messages))
}

// sessionChoices returns the current project's sessions, or every session when
// all is true.
func sessionChoices(deps *replDeps, all bool) ([]session.SessionHeader, error) {
	if all {
		return deps.store.List()
	}
	return deps.store.ListForProject(deps.cwd)
}

// runRename handles "/rename" (show) and "/rename <name>" (set).
func runRename(out io.Writer, deps *replDeps, line string) {
	name := strings.TrimSpace(strings.TrimPrefix(line, "/rename"))
	if name == "" {
		if deps.header.Name == "" {
			fmt.Fprintf(out, "session %s has no name (run /rename <name>)\n", deps.header.ID)
		} else {
			fmt.Fprintf(out, "session %s is named %q\n", deps.header.ID, deps.header.Name)
		}
		return
	}
	renamed, err := deps.store.Rename(deps.header.ID, name)
	if err != nil {
		fmt.Fprintf(out, "pigo: rename failed: %v\n", err)
		return
	}
	deps.header = renamed
	fmt.Fprintf(out, "renamed session %s to %q\n", renamed.ID, renamed.Name)
}

// runBranch handles "/branch [name]": copy the current conversation up to its
// active leaf into a new session and switch to it, leaving the original intact.
func runBranch(out io.Writer, deps *replDeps, line string) {
	cli.PersistTurn(out, deps)
	if len(deps.agentCtx.Messages) == 0 {
		fmt.Fprintln(out, "nothing to branch yet — send a message first")
		return
	}
	sourceID := deps.header.ID
	name := strings.TrimSpace(strings.TrimPrefix(line, "/branch"))
	newHeader, path, err := deps.store.ForkWithOptions(sourceID, session.ForkOptions{
		LeafID: deps.curLeaf,
		Name:   name,
		Now:    time.Now().UTC(),
	})
	if err != nil {
		fmt.Fprintf(out, "pigo: branch failed: %v\n", err)
		return
	}
	if newHeader.Name == "" {
		if derived := session.DefaultBranchName(path); derived != "" {
			if renamed, rerr := deps.store.Rename(newHeader.ID, derived); rerr == nil {
				newHeader = renamed
			}
		}
	}
	leaf := ""
	if len(path) > 0 {
		leaf = path[len(path)-1].ID
	}
	res := session.Resumed{Header: newHeader, Entries: path, Messages: messagesFromEntries(path), LeafID: leaf}
	if err := applyResumedSession(deps, res); err != nil {
		fmt.Fprintf(out, "pigo: branch created as %s but runtime restore failed: %v\n", newHeader.ID, err)
		return
	}
	label := newHeader.ID
	if newHeader.Name != "" {
		label = newHeader.Name + " (" + newHeader.ID + ")"
	}
	fmt.Fprintf(out, "branched session %s → %s (%d messages); original unchanged\n", sourceID, label, len(path))
}

// runClear handles "/clear [name]". It saves the current conversation and opens
// a fresh, empty session. With an argument, that name is left on the session
// being cleared and the new session starts unnamed; without an argument, a name
// the current session already has moves to the new session.
func runClear(out io.Writer, deps *replDeps, line string) {
	cli.PersistTurn(out, deps)
	arg := strings.TrimSpace(strings.TrimPrefix(line, "/clear"))
	oldID := deps.header.ID
	newName := ""
	if arg != "" {
		if _, err := deps.store.Rename(oldID, arg); err != nil {
			fmt.Fprintf(out, "pigo: cannot name previous session: %v\n", err)
			return
		}
	} else if deps.header.Name != "" {
		newName = deps.header.Name
		if _, err := deps.store.Rename(oldID, ""); err != nil {
			fmt.Fprintf(out, "pigo: cannot move session name: %v\n", err)
			return
		}
	}
	now := time.Now().UTC()
	header := session.SessionHeader{
		ID:            session.NewID(now),
		CreatedAt:     now,
		UpdatedAt:     now,
		Name:          newName,
		Model:         deps.live.Model,
		Provider:      deps.live.ProviderName,
		Connection:    deps.live.Connection,
		BaseURL:       deps.live.BaseURL,
		Protocol:      deps.live.Protocol,
		ThinkingLevel: string(deps.live.ThinkingLevel),
		SystemPrompt:  deps.agentCtx.SystemPrompt,
		Cwd:           deps.cwd,
	}
	if err := deps.store.Save(header, nil); err != nil {
		fmt.Fprintf(out, "pigo: cannot create cleared session: %v\n", err)
		return
	}
	// Reload so the in-memory header carries the persisted ActiveLeaf marker.
	res := session.Resumed{Header: header, LeafID: ""}
	if stored, err := deps.store.LoadResumed(header.ID); err == nil {
		res = stored
	}
	if err := applyResumedSession(deps, res); err != nil {
		fmt.Fprintf(out, "pigo: cleared session created as %s but runtime restore failed: %v\n", header.ID, err)
		return
	}
	fmt.Fprintf(out, "cleared: previous session %s saved; new session %s\n", oldID, header.ID)
}

// messagesFromEntries extracts the message list from a root→leaf entry path.
func messagesFromEntries(entries []session.Entry) agentcore.MessageList {
	msgs := make(agentcore.MessageList, len(entries))
	for i, e := range entries {
		msgs[i] = e.Message
	}
	return msgs
}
