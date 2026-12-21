// Package programstatus emits Program Status Protocol (OSC 7501) reports.
//
// A report tells the terminal whether the program is idle, working, blocked
// on the user, done, or failed. Reports are deliberately emitted only to a
// real terminal; non-terminal writers are no-ops so pipes, tests, and
// stream-json output never receive escape sequences.
package programstatus

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"
)

const (
	// OSCStart opens an OSC 7501 report. ST (ESC \) closes it.
	OSCStart = "\x1b]7501;"
	ST       = "\x1b\\"

	MaxSequenceBytes     = 4096
	MaxTitleBytes        = 192
	MaxTitleEncodedBytes = 256
	MaxMsgBytes          = 2048
	MaxMsgEncodedBytes   = 2732
	MaxAppBytes          = 32
	MaxIDBytes           = 128
	MaxIDSegments        = 8
	MaxIDSegmentBytes    = 32

	DefaultApp   = "pigo"
	DefaultTitle = "pigo"
)

// State is a Program Status Protocol state.
type State string

const (
	StateIdle    State = "idle"
	StateWorking State = "working"
	StateBlocked State = "blocked"
	StateDone    State = "done"
	StateError   State = "error"
	StateClear   State = "clear"
)

// Kind explains why a record is blocked.
type Kind string

const (
	KindPermission Kind = "permission"
	KindQuestion   Kind = "question"
	KindAuth       Kind = "auth"
)

// Report is one record update. Each report replaces the record completely.
type Report struct {
	State    State
	ID       string
	Kind     Kind
	Progress *int
	App      string
	Title    string
	Msg      string
}

// Root builds a root-record report for state with the default pigo identity.
func Root(state State, msg string) Report {
	return Report{State: state, App: DefaultApp, Title: DefaultTitle, Msg: msg}
}

// RootBlocked builds a blocked root-record report.
func RootBlocked(kind Kind, msg string) Report {
	return Report{State: StateBlocked, Kind: kind, App: DefaultApp, Title: DefaultTitle, Msg: msg}
}

// Encode validates r and returns its OSC 7501 sequence, terminated by ST.
func Encode(r Report) (string, error) {
	if !validState(r.State) {
		return "", fmt.Errorf("programstatus: invalid state %q", r.State)
	}
	if r.ID != "" {
		if err := validateID(r.ID); err != nil {
			return "", err
		}
	}

	// clear removes the record; only state and an optional id are meaningful.
	if r.State == StateClear {
		seq := OSCStart + "state=clear"
		if r.ID != "" {
			seq += ":id=" + r.ID
		}
		seq += ST
		if len(seq) > MaxSequenceBytes {
			return "", fmt.Errorf("programstatus: sequence exceeds %d bytes", MaxSequenceBytes)
		}
		return seq, nil
	}

	if r.Kind != "" {
		if r.State != StateBlocked {
			return "", fmt.Errorf("programstatus: kind is only valid with blocked, got %q", r.State)
		}
		if !validKind(r.Kind) {
			return "", fmt.Errorf("programstatus: invalid kind %q", r.Kind)
		}
	}
	if r.Progress != nil {
		if r.State != StateWorking && r.State != StateBlocked {
			return "", fmt.Errorf("programstatus: progress is not valid with state %q", r.State)
		}
		if *r.Progress < 0 || *r.Progress > 100 {
			return "", fmt.Errorf("programstatus: progress %d out of range 0..100", *r.Progress)
		}
	}
	if r.App != "" && !validApp(r.App) {
		return "", fmt.Errorf("programstatus: invalid app %q", r.App)
	}
	if r.App != "" && len(r.App) > MaxAppBytes {
		return "", fmt.Errorf("programstatus: app exceeds %d bytes", MaxAppBytes)
	}

	title, err := encodeText("title", r.Title, MaxTitleBytes, MaxTitleEncodedBytes)
	if err != nil {
		return "", err
	}
	msg, err := encodeText("msg", r.Msg, MaxMsgBytes, MaxMsgEncodedBytes)
	if err != nil {
		return "", err
	}

	pairs := make([]string, 0, 7)
	pairs = append(pairs, "state="+string(r.State))
	if r.ID != "" {
		pairs = append(pairs, "id="+r.ID)
	}
	if r.Kind != "" {
		pairs = append(pairs, "kind="+string(r.Kind))
	}
	if r.Progress != nil {
		pairs = append(pairs, fmt.Sprintf("progress=%d", *r.Progress))
	}
	if r.App != "" {
		pairs = append(pairs, "app="+r.App)
	}
	if title != "" {
		pairs = append(pairs, "title="+title)
	}
	if msg != "" {
		pairs = append(pairs, "msg="+msg)
	}

	seq := OSCStart + strings.Join(pairs, ":") + ST
	if len(seq) > MaxSequenceBytes {
		return "", fmt.Errorf("programstatus: sequence exceeds %d bytes", MaxSequenceBytes)
	}
	return seq, nil
}

// Sequence sanitizes free-text fields (single line, control characters
// removed, decoded byte caps enforced) and returns the encoded sequence. It
// returns "" when the report is invalid.
func Sequence(r Report) string {
	r.Title = sanitizeText(r.Title, MaxTitleBytes)
	r.Msg = sanitizeText(r.Msg, MaxMsgBytes)
	seq, err := Encode(r)
	if err != nil {
		return ""
	}
	return seq
}

func validState(s State) bool {
	switch s {
	case StateIdle, StateWorking, StateBlocked, StateDone, StateError, StateClear:
		return true
	default:
		return false
	}
}

func validKind(k Kind) bool {
	switch k {
	case KindPermission, KindQuestion, KindAuth:
		return true
	default:
		return false
	}
}

func validIDValue(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '_', '.', ',', '+', '=', '-':
		default:
			return false
		}
	}
	return true
}

func validateID(id string) error {
	if len(id) > MaxIDBytes {
		return fmt.Errorf("programstatus: id exceeds %d bytes", MaxIDBytes)
	}
	segments := strings.Split(id, "/")
	if len(segments) > MaxIDSegments {
		return fmt.Errorf("programstatus: id has %d segments, max %d", len(segments), MaxIDSegments)
	}
	for _, segment := range segments {
		if !validIDValue(segment) {
			return fmt.Errorf("programstatus: invalid id segment %q", segment)
		}
		if len(segment) > MaxIDSegmentBytes {
			return fmt.Errorf("programstatus: id segment exceeds %d bytes", MaxIDSegmentBytes)
		}
	}
	return nil
}

func validApp(app string) bool {
	if app == "" {
		return false
	}
	for i := 0; i < len(app); i++ {
		c := app[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '_', '.', '+', '-':
		default:
			return false
		}
	}
	return true
}

func encodeText(name, s string, maxDecoded, maxEncoded int) (string, error) {
	if s == "" {
		return "", nil
	}
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("programstatus: %s is not valid UTF-8", name)
	}
	for _, r := range s {
		if forbiddenTextRune(r) {
			return "", fmt.Errorf("programstatus: %s contains control character U+%04X", name, r)
		}
	}
	if len(s) > maxDecoded {
		return "", fmt.Errorf("programstatus: %s exceeds %d decoded bytes", name, maxDecoded)
	}
	encoded := base64.StdEncoding.EncodeToString([]byte(s))
	if len(encoded) > maxEncoded {
		return "", fmt.Errorf("programstatus: %s exceeds %d encoded bytes", name, maxEncoded)
	}
	return encoded, nil
}

func forbiddenTextRune(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
}

// sanitizeText produces a single-line UTF-8 string capped at maxBytes without
// splitting a rune. Newlines, tabs, and other control characters become
// spaces (then runs of spaces are collapsed and trimmed).
func sanitizeText(s string, maxBytes int) string {
	if s == "" || maxBytes <= 0 {
		return ""
	}
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	pendingSpace := false
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' || r == ' ' || r == '\u2028' || r == '\u2029' || unicode.IsControl(r) {
			if b.Len() > 0 {
				pendingSpace = true
			}
			continue
		}
		n := utf8.RuneLen(r)
		if n < 0 {
			continue
		}
		if pendingSpace {
			if b.Len()+1+n > maxBytes {
				break
			}
			b.WriteByte(' ')
			pendingSpace = false
		}
		if b.Len()+n > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Option configures a Reporter.
type Option func(*Reporter)

// WithApp overrides the record's app identifier.
func WithApp(app string) Option {
	return func(r *Reporter) { r.app = app }
}

// WithTitle overrides the record's default title.
func WithTitle(title string) Option {
	return func(r *Reporter) { r.title = title }
}

// Reporter emits root-record reports through emit. It is safe for concurrent
// use; the sink is serialized so reports never interleave.
type Reporter struct {
	mu    sync.Mutex
	emit  func(string)
	app   string
	title string
}

// New returns a Reporter that sends each encoded sequence to emit. A nil emit
// disables reporting (all methods become no-ops).
func New(emit func(string), opts ...Option) *Reporter {
	r := &Reporter{emit: emit, app: DefaultApp, title: DefaultTitle}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	return r
}

// NewWriter returns a Reporter that writes to w only when w is a terminal.
func NewWriter(w io.Writer, opts ...Option) *Reporter {
	r := New(nil, opts...)
	if IsTerminal(w) {
		r.emit = func(seq string) {
			_, _ = io.WriteString(w, seq)
		}
	}
	return r
}

// IsTerminal reports whether w is backed by a terminal file descriptor.
func IsTerminal(w io.Writer) bool {
	if w == nil {
		return false
	}
	f, ok := w.(interface{ Fd() uintptr })
	if !ok {
		return false
	}
	return term.IsTerminal(int(f.Fd()))
}

// Enabled reports whether reports will be delivered.
func (r *Reporter) Enabled() bool {
	return r != nil && r.emit != nil
}

// Report emits a complete record replacement. Free-text fields are sanitized
// before encoding; invalid reports are dropped rather than partially emitted.
func (r *Reporter) Report(rep Report) {
	if r == nil || r.emit == nil {
		return
	}
	if rep.State != StateClear {
		if rep.App == "" {
			rep.App = r.app
		}
		if rep.Title == "" {
			rep.Title = r.title
		}
	}
	seq := Sequence(rep)
	if seq == "" {
		return
	}
	r.mu.Lock()
	r.emit(seq)
	r.mu.Unlock()
}

func (r *Reporter) Idle(msg string)    { r.Report(Report{State: StateIdle, Msg: msg}) }
func (r *Reporter) Working(msg string) { r.Report(Report{State: StateWorking, Msg: msg}) }
func (r *Reporter) Done(msg string)    { r.Report(Report{State: StateDone, Msg: msg}) }
func (r *Reporter) Error(msg string)   { r.Report(Report{State: StateError, Msg: msg}) }
func (r *Reporter) Clear()             { r.Report(Report{State: StateClear}) }

func (r *Reporter) Blocked(kind Kind, msg string) {
	r.Report(Report{State: StateBlocked, Kind: kind, Msg: msg})
}

func (r *Reporter) WorkingProgress(progress int, msg string) {
	rep := Report{State: StateWorking, Msg: msg}
	rep.Progress = &progress
	r.Report(rep)
}

func (r *Reporter) BlockedProgress(kind Kind, progress int, msg string) {
	rep := Report{State: StateBlocked, Kind: kind, Msg: msg}
	rep.Progress = &progress
	r.Report(rep)
}

type reporterKey struct{}

// WithReporter attaches r to ctx for components (such as the trust prompt)
// that need to report blocked/working transitions while a run is in flight.
func WithReporter(ctx context.Context, r *Reporter) context.Context {
	if ctx == nil || r == nil {
		return ctx
	}
	return context.WithValue(ctx, reporterKey{}, r)
}

// FromContext returns the Reporter attached to ctx, or nil.
func FromContext(ctx context.Context) *Reporter {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(reporterKey{}).(*Reporter)
	return r
}
