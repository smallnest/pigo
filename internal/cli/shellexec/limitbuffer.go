package shellexec

import (
	"fmt"
	"io"
)

// LimitBuffer is an io.Writer that captures at most Limit bytes of output while
// always accepting the full input, so a runaway command cannot grow memory
// without bound. Like the bash tool's output budget it keeps a fixed head and a
// rolling tail — the start of a command's output (a prompt, a header) and its
// end (an error) both survive truncation — and String reports how many middle
// bytes were dropped. It is the TUI's buffered capture path; the REPL writes
// straight to the terminal and needs no cap.
type LimitBuffer struct {
	Limit int

	head     []byte
	tail     []byte
	tailPos  int
	tailFull bool
	dropped  int64
}

// NewLimitBuffer returns a LimitBuffer that keeps at most limit bytes (a quarter
// as a head, the rest as a rolling tail). A limit <= 0 keeps everything.
func NewLimitBuffer(limit int) *LimitBuffer { return &LimitBuffer{Limit: limit} }

func (b *LimitBuffer) headCap() int {
	if b.Limit <= 0 {
		return 0
	}
	return b.Limit / 4
}

func (b *LimitBuffer) tailCap() int {
	if b.Limit <= 0 {
		return 0
	}
	return b.Limit - b.headCap()
}

// Write implements io.Writer. It never fails and always reports the full length,
// so the wrapped shell keeps running while the excess is counted as dropped.
func (b *LimitBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.Limit <= 0 {
		b.head = append(b.head, p...)
		return n, nil
	}
	if room := b.headCap() - len(b.head); room > 0 {
		take := min(n, room)
		b.head = append(b.head, p[:take]...)
		p = p[take:]
	}
	tailCap := b.tailCap()
	if len(p) == 0 || tailCap == 0 {
		return n, nil
	}
	if len(p) >= tailCap {
		if b.tailFull {
			b.dropped += int64(tailCap)
		} else {
			b.dropped += int64(len(b.tail))
		}
		b.dropped += int64(len(p) - tailCap)
		if len(b.tail) != tailCap {
			b.tail = make([]byte, tailCap)
		}
		copy(b.tail, p[len(p)-tailCap:])
		b.tailPos = 0
		b.tailFull = true
		return n, nil
	}
	for _, c := range p {
		if !b.tailFull && len(b.tail) < tailCap {
			b.tail = append(b.tail, c)
			if len(b.tail) == tailCap {
				b.tailFull = true
				b.tailPos = 0
			}
			continue
		}
		b.dropped++
		b.tail[b.tailPos] = c
		b.tailPos = (b.tailPos + 1) % tailCap
	}
	return n, nil
}

// String returns the captured output in order: the head, a truncation marker
// when bytes were dropped, then the rolling tail.
func (b *LimitBuffer) String() string {
	tail := b.tail
	if b.tailFull && len(b.tail) > 0 {
		tail = make([]byte, len(b.tail))
		m := copy(tail, b.tail[b.tailPos:])
		copy(tail[m:], b.tail[:b.tailPos])
	}
	if b.dropped == 0 {
		return string(b.head) + string(tail)
	}
	return string(b.head) + fmt.Sprintf("\n… [truncated %d bytes] …\n", b.dropped) + string(tail)
}

var _ io.Writer = (*LimitBuffer)(nil)
