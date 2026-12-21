package programstatus

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func b64(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}

func TestEncodeReports(t *testing.T) {
	progress := 42
	tests := []struct {
		name string
		rep  Report
		want string
	}{
		{
			name: "working",
			rep:  Report{State: StateWorking, App: "make", Msg: "Building docs"},
			want: OSCStart + "state=working:app=make:msg=" + b64("Building docs") + ST,
		},
		{
			name: "blocked with id progress title",
			rep: Report{
				State:    StateBlocked,
				ID:       "build/test",
				Kind:     KindPermission,
				Progress: &progress,
				App:      "pigo",
				Title:    "Build",
				Msg:      "Approve bash",
			},
			want: OSCStart + "state=blocked:id=build/test:kind=permission:progress=42:app=pigo:title=" +
				b64("Build") + ":msg=" + b64("Approve bash") + ST,
		},
		{
			name: "done",
			rep:  Report{State: StateDone, App: "pigo", Title: "pigo", Msg: "Response ready"},
			want: OSCStart + "state=done:app=pigo:title=" + b64("pigo") + ":msg=" + b64("Response ready") + ST,
		},
		{
			name: "error",
			rep:  Report{State: StateError, App: "pigo", Msg: "failed"},
			want: OSCStart + "state=error:app=pigo:msg=" + b64("failed") + ST,
		},
		{
			name: "clear root",
			rep:  Report{State: StateClear},
			want: OSCStart + "state=clear" + ST,
		},
		{
			name: "clear id",
			rep:  Report{State: StateClear, ID: "pigo/task"},
			want: OSCStart + "state=clear:id=pigo/task" + ST,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Encode(tt.rep)
			if err != nil {
				t.Fatalf("Encode: %v", err)
			}
			if got != tt.want {
				t.Errorf("Encode = %q, want %q", got, tt.want)
			}
			if strings.Contains(got, "\a") {
				t.Errorf("Encode used BEL terminator: %q", got)
			}
			if !strings.HasSuffix(got, ST) {
				t.Errorf("Encode missing ST terminator: %q", got)
			}
		})
	}
}

func TestEncodeRejectsInvalidReports(t *testing.T) {
	progress := 10
	negative := -1
	tooHigh := 101
	tests := []struct {
		name string
		rep  Report
	}{
		{name: "empty state", rep: Report{}},
		{name: "unknown state", rep: Report{State: "running"}},
		{name: "kind on idle", rep: Report{State: StateIdle, Kind: KindPermission}},
		{name: "invalid kind", rep: Report{State: StateBlocked, Kind: "approval"}},
		{name: "progress negative", rep: Report{State: StateWorking, Progress: &negative}},
		{name: "progress high", rep: Report{State: StateWorking, Progress: &tooHigh}},
		{name: "progress on done", rep: Report{State: StateDone, Progress: &progress}},
		{name: "bad app char", rep: Report{State: StateWorking, App: "pi/go"}},
		{name: "app comma", rep: Report{State: StateWorking, App: "pi,go"}},
		{name: "app too long", rep: Report{State: StateWorking, App: strings.Repeat("a", 33)}},
		{name: "id too long", rep: Report{State: StateWorking, ID: strings.Repeat("a", 129)}},
		{name: "id too deep", rep: Report{State: StateWorking, ID: "a/b/c/d/e/f/g/h/i"}},
		{name: "id empty segment", rep: Report{State: StateWorking, ID: "a//b"}},
		{name: "id segment too long", rep: Report{State: StateWorking, ID: strings.Repeat("a", 33)}},
		{name: "id bad char", rep: Report{State: StateWorking, ID: "a:b"}},
		{name: "msg control", rep: Report{State: StateWorking, Msg: "a\nb"}},
		{name: "title tab", rep: Report{State: StateWorking, Title: "a\tb"}},
		{name: "title invalid utf8", rep: Report{State: StateWorking, Title: "\xff"}},
		{name: "title too long", rep: Report{State: StateWorking, Title: strings.Repeat("a", MaxTitleBytes+1)}},
		{name: "msg too long", rep: Report{State: StateWorking, Msg: strings.Repeat("a", MaxMsgBytes+1)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := Encode(tt.rep); err == nil {
				t.Errorf("Encode succeeded with %q, want error", got)
			}
		})
	}
}

func TestSequenceSanitizesText(t *testing.T) {
	seq := Sequence(Report{
		State: StateWorking,
		App:   DefaultApp,
		Title: "  pigo\n\ttitle  ",
		Msg:   "line one\n\tline two\x07  ",
	})
	if seq == "" {
		t.Fatal("Sequence returned empty for sanitizable report")
	}
	if !strings.Contains(seq, ":title="+b64("pigo title")) {
		t.Errorf("title was not single-line sanitized: %q", seq)
	}
	if !strings.Contains(seq, ":msg="+b64("line one line two")) {
		t.Errorf("msg was not single-line sanitized: %q", seq)
	}
	if strings.ContainsAny(seq, "\n\r\t\x07") {
		t.Errorf("sequence still contains control characters: %q", seq)
	}
}

func TestSequenceTruncatesUTF8AtByteCap(t *testing.T) {
	longTitle := strings.Repeat("中", 100) // 300 bytes
	longMsg := strings.Repeat("中", 1000)  // 3000 bytes

	seq := Sequence(Report{State: StateWorking, App: DefaultApp, Title: longTitle, Msg: longMsg})
	if seq == "" {
		t.Fatal("Sequence returned empty for truncatable report")
	}
	title := decodeField(t, seq, "title")
	msg := decodeField(t, seq, "msg")
	if len(title) > MaxTitleBytes || len(title) == 0 {
		t.Errorf("title decoded bytes = %d, want 1..%d", len(title), MaxTitleBytes)
	}
	if len(msg) > MaxMsgBytes || len(msg) == 0 {
		t.Errorf("msg decoded bytes = %d, want 1..%d", len(msg), MaxMsgBytes)
	}
	if !utf8.ValidString(title) || !utf8.ValidString(msg) {
		t.Errorf("truncation split a UTF-8 rune: title=%q msg=%q", title, msg)
	}
}

func TestSequenceInvalidReportReturnsEmpty(t *testing.T) {
	if got := Sequence(Report{State: StateWorking, App: "bad/app"}); got != "" {
		t.Errorf("Sequence invalid app = %q, want empty", got)
	}
	if got := Sequence(Report{State: "bogus", App: DefaultApp}); got != "" {
		t.Errorf("Sequence invalid state = %q, want empty", got)
	}
}

func decodeField(t *testing.T, seq, key string) string {
	t.Helper()
	if !strings.HasPrefix(seq, OSCStart) || !strings.HasSuffix(seq, ST) {
		t.Fatalf("not an OSC 7501 sequence: %q", seq)
	}
	body := strings.TrimSuffix(strings.TrimPrefix(seq, OSCStart), ST)
	for _, pair := range strings.Split(body, ":") {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || k != key {
			continue
		}
		decoded, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			t.Fatalf("decode %s = %q: %v", key, v, err)
		}
		return string(decoded)
	}
	t.Fatalf("field %q not found in %q", key, seq)
	return ""
}

func TestReporterLifecycle(t *testing.T) {
	var out strings.Builder
	r := New(func(seq string) { out.WriteString(seq) })
	r.Idle("Ready")
	r.Working("Thinking")
	r.Blocked(KindPermission, "Approve bash")
	r.WorkingProgress(50, "Halfway")
	r.Done("Response ready")
	r.Error("boom")
	r.Clear()

	got := out.String()
	wantStates := []string{
		"state=idle",
		"state=working",
		"state=blocked:kind=permission",
		"state=working:progress=50",
		"state=done",
		"state=error",
		"state=clear",
	}
	remainder := got
	for _, want := range wantStates {
		i := strings.Index(remainder, want)
		if i < 0 {
			t.Fatalf("missing %q in reports: %q", want, got)
		}
		remainder = remainder[i+len(want):]
	}
	if !strings.Contains(got, "state=working:app=pigo:title="+b64("pigo")+":msg="+b64("Thinking")) {
		t.Errorf("working report did not repeat app/title: %q", got)
	}
	if strings.Contains(got, "?") {
		t.Errorf("reporter must not send a support query: %q", got)
	}
}

func TestReporterOptions(t *testing.T) {
	var out strings.Builder
	r := New(func(seq string) { out.WriteString(seq) }, WithApp("my_app"), WithTitle("My App"))
	r.Idle("Ready")
	got := out.String()
	if !strings.Contains(got, "app=my_app:title="+b64("My App")) {
		t.Errorf("options not applied: %q", got)
	}
}

func TestWriterReporterSkipsNonTerminal(t *testing.T) {
	var buf bytes.Buffer
	r := NewWriter(&buf)
	if r.Enabled() {
		t.Fatal("bytes.Buffer must not be treated as a terminal")
	}
	r.Working("Thinking")
	r.Done("Response ready")
	if buf.Len() != 0 {
		t.Errorf("non-terminal writer received %q", buf.String())
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pr.Close()
	defer pw.Close()
	rp := NewWriter(pw)
	if rp.Enabled() {
		t.Fatal("pipe must not be treated as a terminal")
	}
	rp.Working("Thinking")
}

func TestNilReporterIsNoop(t *testing.T) {
	var r *Reporter
	r.Idle("Ready")
	r.Working("Thinking")
	r.Blocked(KindPermission, "Approve")
	r.Done("done")
	r.Error("boom")
	r.Clear()
	if r.Enabled() {
		t.Error("nil reporter should not be enabled")
	}
}

func TestReporterContext(t *testing.T) {
	r := New(func(string) {})
	ctx := WithReporter(context.Background(), r)
	if got := FromContext(ctx); got != r {
		t.Fatalf("FromContext = %p, want %p", got, r)
	}
	if got := FromContext(context.Background()); got != nil {
		t.Fatalf("FromContext(background) = %v, want nil", got)
	}
	if got := FromContext(nil); got != nil {
		t.Fatalf("FromContext(nil) = %v, want nil", got)
	}
}
