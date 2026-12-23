package jsonrpc

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const maxHeaderBodyBytes = 32 * 1024 * 1024

type headerCodec struct {
	r *bufio.Reader
	w io.Writer
}

// NewHeaderTestCodec exposes Content-Length header framing for tests and
// callers implementing peer servers.
func NewHeaderTestCodec(r io.Reader, w io.Writer) *ExportedHeaderCodec {
	return &ExportedHeaderCodec{inner: newHeaderCodec(r, w)}
}

// ExportedHeaderCodec wraps headerCodec with exported Read/Write methods.
type ExportedHeaderCodec struct {
	inner *headerCodec
}

func (c *ExportedHeaderCodec) Read() ([]byte, error) { return c.inner.read() }
func (c *ExportedHeaderCodec) Write(msg any) error   { return c.inner.write(msg) }

func newHeaderCodec(r io.Reader, w io.Writer) *headerCodec {
	return &headerCodec{r: bufio.NewReaderSize(r, 64*1024), w: w}
}

func (hc *headerCodec) read() ([]byte, error) {
	contentLength := -1
	for {
		line, err := hc.r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			break
		}
		if idx := strings.IndexByte(trimmed, ':'); idx > 0 {
			name := strings.ToLower(strings.TrimSpace(trimmed[:idx]))
			val := strings.TrimSpace(trimmed[idx+1:])
			if name == "content-length" {
				n, convErr := strconv.Atoi(val)
				if convErr != nil || n < 0 || n > maxHeaderBodyBytes {
					return nil, fmt.Errorf("jsonrpc: invalid Content-Length %q", val)
				}
				contentLength = n
			}
		}
	}
	if contentLength < 0 {
		return nil, fmt.Errorf("jsonrpc: missing Content-Length header")
	}
	body := make([]byte, contentLength)
	if _, err := io.ReadFull(hc.r, body); err != nil {
		return nil, err
	}
	return body, nil
}

func (hc *headerCodec) write(msg any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("jsonrpc: marshal message: %w", err)
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(data))
	if _, err := io.WriteString(hc.w, header); err != nil {
		return err
	}
	_, err = hc.w.Write(data)
	return err
}
