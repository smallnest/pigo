package jsonrpc

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
)

// Framing selects how JSON-RPC messages are delimited over stdio.
type Framing int

const (
	// FramingLine uses newline-delimited JSON messages (MCP, plugins, subagents).
	FramingLine Framing = iota
	// FramingHeader uses LSP-style Content-Length header framing.
	FramingHeader
)

type lineCodec struct {
	scanner *bufio.Scanner
	w       io.Writer
}

func newLineCodec(r io.Reader, w io.Writer) *lineCodec {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	return &lineCodec{scanner: s, w: w}
}

func (lc *lineCodec) read() ([]byte, error) {
	for lc.scanner.Scan() {
		line := lc.scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		out := make([]byte, len(line))
		copy(out, line)
		return out, nil
	}
	if err := lc.scanner.Err(); err != nil {
		return nil, err
	}
	return nil, io.EOF
}

func (lc *lineCodec) write(msg any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("jsonrpc: marshal message: %w", err)
	}
	data = append(data, '\n')
	_, err = lc.w.Write(data)
	return err
}
