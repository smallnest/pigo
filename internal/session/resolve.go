// This file adds the session-discovery layer shared by every front-end:
// project attribution, project-scoped listing, name/id resolution, renaming,
// and a default branch name derived from the conversation's first prompt.
//
// The store layout stays flat (~/.pigo/sessions/<id>.jsonl) for compatibility
// with existing sessions. Project attribution is derived from SessionHeader.Cwd
// using the same stable project id rule as internal/dream (the first 12 hex
// characters of sha256(abs cwd)), so project-scoped session listing agrees with
// project-scoped memory without moving files or breaking older sessions.
package session

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/smallnest/pigo/internal/agentcore"
)

// ErrSessionNotFound is returned (wrapped) when a session reference matches no
// stored session.
var ErrSessionNotFound = errors.New("session not found")

// ErrSessionAmbiguous is returned (wrapped) when a name reference matches more
// than one session in the same scope.
var ErrSessionAmbiguous = errors.New("ambiguous session reference")

// AmbiguousError names the competing sessions so a caller can print a useful
// disambiguation list instead of silently choosing one.
type AmbiguousError struct {
	Ref        string
	Candidates []SessionHeader
}

func (e *AmbiguousError) Error() string {
	ids := make([]string, 0, len(e.Candidates))
	for _, c := range e.Candidates {
		id := c.ID
		if c.Name != "" {
			id += " (" + c.Name + ")"
		}
		ids = append(ids, id)
	}
	return fmt.Sprintf("session name %q matches %d sessions: %s", e.Ref, len(e.Candidates), strings.Join(ids, ", "))
}

// Unwrap makes errors.Is(err, ErrSessionAmbiguous) true.
func (e *AmbiguousError) Unwrap() error { return ErrSessionAmbiguous }

// ProjectID derives the stable project id for a working directory: the first
// 12 hex characters of sha256(abs path). An empty or unresolvable path yields
// "" so unattributed sessions never match a project.
func ProjectID(cwd string) string {
	if strings.TrimSpace(cwd) == "" {
		return ""
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = cwd
	}
	sum := sha256.Sum256([]byte(abs))
	return hex.EncodeToString(sum[:])[:12]
}

// MatchesProject reports whether h belongs to the project rooted at cwd. A
// session or directory without a resolvable path is unattributed and matches
// nothing.
func (h SessionHeader) MatchesProject(cwd string) bool {
	if strings.TrimSpace(cwd) == "" || strings.TrimSpace(h.Cwd) == "" {
		return false
	}
	return ProjectID(h.Cwd) == ProjectID(cwd)
}

// DisplayName returns the user-facing session label: the explicit name when
// set, otherwise the session id.
func (h SessionHeader) DisplayName() string {
	if name := strings.TrimSpace(h.Name); name != "" {
		return name
	}
	return h.ID
}

// ListForProject returns the headers of sessions attributed to cwd, most
// recently updated first. Sessions without a Cwd (legacy files) are excluded
// rather than guessed into a project.
func (s *Store) ListForProject(cwd string) ([]SessionHeader, error) {
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	out := make([]SessionHeader, 0, len(all))
	for _, h := range all {
		if h.MatchesProject(cwd) {
			out = append(out, h)
		}
	}
	return out, nil
}

// Resolve finds a session by exact id or by name. An exact id always wins and
// may reach sessions from any project. Name lookup is scoped before it is
// case-folded: it tries exact project matches, case-insensitive project
// matches, exact matches in other projects, then case-insensitive matches in
// other projects. Multiple matches in the winning scope return *AmbiguousError.
func (s *Store) Resolve(ref, cwd string) (SessionHeader, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return SessionHeader{}, fmt.Errorf("%w: empty reference", ErrSessionNotFound)
	}
	if validateSessionID(ref) == nil {
		if h, err := s.loadHeader(ref); err == nil {
			return h, nil
		}
	}
	headers, err := s.List()
	if err != nil {
		return SessionHeader{}, err
	}
	for _, projectScoped := range []bool{true, false} {
		for _, fold := range []bool{false, true} {
			var matches []SessionHeader
			for _, h := range headers {
				if h.Name == "" || !equalName(h.Name, ref, fold) {
					continue
				}
				if h.MatchesProject(cwd) != projectScoped {
					continue
				}
				matches = append(matches, h)
			}
			if len(matches) == 1 {
				return matches[0], nil
			}
			if len(matches) > 1 {
				return SessionHeader{}, &AmbiguousError{Ref: ref, Candidates: matches}
			}
		}
	}
	return SessionHeader{}, fmt.Errorf("%w: %q", ErrSessionNotFound, ref)
}

func equalName(have, want string, fold bool) bool {
	if fold {
		return strings.EqualFold(have, want)
	}
	return have == want
}

// Rename sets (or clears, with an empty name) a session's user-facing name
// without touching its entries or UpdatedAt, so renaming an old session does
// not make it look like the most recently used one.
func (s *Store) Rename(id, name string) (SessionHeader, error) {
	header, entries, err := s.LoadEntries(id)
	if err != nil {
		return SessionHeader{}, err
	}
	header.Name = strings.TrimSpace(name)
	if err := s.SaveEntries(header, entries); err != nil {
		return SessionHeader{}, err
	}
	return header, nil
}

// DefaultBranchName derives a session name from a conversation path's first
// user message, collapsed to one line and truncated to a readable length.
func DefaultBranchName(entries []Entry) string {
	for _, e := range entries {
		u, ok := e.Message.(agentcore.UserMessage)
		if !ok {
			continue
		}
		text := strings.Join(strings.Fields(agentcore.ContentToText(u.Content)), " ")
		if text == "" {
			continue
		}
		const maxRunes = 48
		runes := []rune(text)
		if len(runes) > maxRunes {
			return string(runes[:maxRunes-1]) + "…"
		}
		return text
	}
	return ""
}
