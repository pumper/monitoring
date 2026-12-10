// Package esl is a small, purpose-built FreeSWITCH event socket (inbound mode)
// client. It is read-mostly: the only commands it can send are auth, event
// subscription, and an allowlist of read-only "api" commands (see allowlist.go).
//
// The reader parses frames only; it never enriches or normalizes, so that a
// slow consumer cannot slow the socket (FreeSWITCH queues events in memory for
// slow clients).
package esl

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
)

// MaxFrameBytes bounds a single frame body; FreeSWITCH HANGUP_COMPLETE events
// are typically 5-20 KiB. Larger frames are rejected (connection is reset).
const MaxFrameBytes = 4 << 20

// Frame is one ESL protocol message: outer headers plus optional body.
type Frame struct {
	Headers map[string]string
	Body    []byte
}

// ContentType returns the frame's Content-Type header.
func (f *Frame) ContentType() string { return f.Headers["Content-Type"] }

var errFrameTooLarge = errors.New("esl: frame too large")

// readFrame reads one frame. Outer headers are not URL-encoded.
func readFrame(r *bufio.Reader) (*Frame, error) {
	h := make(map[string]string, 4)
	for {
		line, err := r.ReadSlice('\n')
		if err != nil {
			if errors.Is(err, bufio.ErrBufferFull) {
				return nil, errFrameTooLarge
			}
			return nil, err
		}
		line = bytes.TrimRight(line, "\r\n")
		if len(line) == 0 {
			if len(h) == 0 {
				continue // stray blank line between frames
			}
			break
		}
		k, v, ok := bytes.Cut(line, []byte(": "))
		if !ok {
			k, v, _ = bytes.Cut(line, []byte(":"))
		}
		h[string(k)] = string(bytes.TrimSpace(v))
	}
	f := &Frame{Headers: h}
	if cl, ok := h["Content-Length"]; ok {
		n, err := strconv.Atoi(cl)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("esl: bad Content-Length %q", cl)
		}
		if n > MaxFrameBytes {
			return nil, errFrameTooLarge
		}
		f.Body = make([]byte, n)
		if _, err := io.ReadFull(r, f.Body); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// Event is a parsed text/event-plain body. Header values are URL-decoded.
type Event struct {
	Headers map[string]string
	Body    []byte // event body (e.g. for BACKGROUND_JOB), usually empty
	Size    int    // raw size in bytes, used for byte-bounded queues
}

// Name returns Event-Name.
func (e *Event) Name() string { return e.Headers["Event-Name"] }

// Get returns a header value or "".
func (e *Event) Get(k string) string { return e.Headers[k] }

// ParseEventPlain parses a text/event-plain body.
func ParseEventPlain(b []byte) (*Event, error) {
	ev := &Event{Headers: make(map[string]string, 64), Size: len(b)}
	rest := b
	for len(rest) > 0 {
		var line []byte
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			line, rest = rest, nil
		} else {
			line, rest = rest[:i], rest[i+1:]
		}
		line = bytes.TrimRight(line, "\r")
		if len(line) == 0 {
			// Header block ended; remainder is the event body (if any).
			if cl := ev.Headers["Content-Length"]; cl != "" {
				n, err := strconv.Atoi(cl)
				if err == nil && n >= 0 && n <= len(rest) {
					ev.Body = append([]byte(nil), rest[:n]...)
				}
			}
			break
		}
		k, v, ok := bytes.Cut(line, []byte(": "))
		if !ok {
			continue
		}
		val := string(v)
		if strings.ContainsAny(val, "%+") {
			if d, err := url.QueryUnescape(val); err == nil {
				val = d
			}
		}
		ev.Headers[string(k)] = val
	}
	if ev.Headers["Event-Name"] == "" {
		return nil, errors.New("esl: event without Event-Name")
	}
	return ev, nil
}
