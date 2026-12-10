// Package mockesl is a test-only FreeSWITCH event socket server. It records
// every command received so tests can prove what the client sent.
package mockesl

import (
	"bufio"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// Server is a mock ESL server.
type Server struct {
	ln        net.Listener
	Password  string
	mu        sync.Mutex
	commands  []string
	conns     []*lockedWriter // subscribed clients only (after "event ...")
	APIReply  func(cmd string) string
	SlowWrite time.Duration
	wg        sync.WaitGroup
}

// Start listens on 127.0.0.1:0.
func Start(password string) (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{ln: ln, Password: password}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

// Addr returns host:port.
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Commands returns a copy of received commands.
func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

// Close stops the server and all connections.
func (s *Server) Close() {
	s.ln.Close()
	s.DropAll()
	s.wg.Wait()
}

// DropAll closes active connections (simulates FreeSWITCH restart).
func (s *Server) DropAll() {
	s.mu.Lock()
	for _, c := range s.conns {
		c.c.Close()
	}
	s.conns = nil
	s.mu.Unlock()
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.wg.Add(1)
		go func() { defer s.wg.Done(); s.serve(c) }()
	}
}

func (s *Server) serve(c net.Conn) {
	w := &lockedWriter{c: c}
	defer func() {
		c.Close()
		s.mu.Lock()
		for i, x := range s.conns {
			if x == w {
				s.conns = append(s.conns[:i], s.conns[i+1:]...)
				break
			}
		}
		s.mu.Unlock()
	}()
	w.write("Content-Type: auth/request\n\n")
	br := bufio.NewReader(c)
	for {
		cmd, err := readCmd(br)
		if err != nil {
			return
		}
		s.mu.Lock()
		s.commands = append(s.commands, cmd)
		s.mu.Unlock()
		switch {
		case strings.HasPrefix(cmd, "auth "):
			if strings.TrimPrefix(cmd, "auth ") == s.Password {
				w.write("Content-Type: command/reply\nReply-Text: +OK accepted\n\n")
			} else {
				w.write("Content-Type: command/reply\nReply-Text: -ERR invalid\n\n")
				return
			}
		case strings.HasPrefix(cmd, "event "):
			w.write("Content-Type: command/reply\nReply-Text: +OK event listener enabled plain\n\n")
			// Like FreeSWITCH, events flow only after the subscription.
			s.mu.Lock()
			registered := false
			for _, x := range s.conns {
				registered = registered || x == w
			}
			if !registered {
				s.conns = append(s.conns, w)
			}
			s.mu.Unlock()
		case strings.HasPrefix(cmd, "api "):
			body := "-ERR no reply\n"
			if s.APIReply != nil {
				body = s.APIReply(strings.TrimPrefix(cmd, "api "))
			}
			w.write(fmt.Sprintf("Content-Type: api/response\nContent-Length: %d\n\n%s", len(body), body))
		default:
			w.write("Content-Type: command/reply\nReply-Text: -ERR command not found\n\n")
		}
	}
}

func readCmd(br *bufio.Reader) (string, error) {
	var lines []string
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			return "", err
		}
		l = strings.TrimRight(l, "\r\n")
		if l == "" {
			if len(lines) == 0 {
				continue
			}
			return strings.Join(lines, "\n"), nil
		}
		lines = append(lines, l)
	}
}

type lockedWriter struct {
	mu sync.Mutex
	c  net.Conn
}

// writeBytes writes a whole frame under the lock, so frames never interleave
// with command replies.
func (w *lockedWriter) writeBytes(b []byte, timeout time.Duration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.c.SetWriteDeadline(time.Now().Add(timeout))
	_, err := w.c.Write(b)
	return err
}

func (w *lockedWriter) write(s string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.c.Write([]byte(s))
	return err
}

// EncodeEvent renders headers as a text/event-plain frame.
func EncodeEvent(h map[string]string) []byte {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + ": " + url.PathEscape(h[k]) + "\n")
	}
	b.WriteString("\n")
	body := b.String()
	return []byte(fmt.Sprintf("Content-Length: %d\nContent-Type: text/event-plain\n\n%s", len(body), body))
}

// Broadcast sends an event to all connected clients. Returns number of
// clients written.
func (s *Server) Broadcast(h map[string]string) int {
	frame := EncodeEvent(h)
	s.mu.Lock()
	conns := append([]*lockedWriter(nil), s.conns...)
	s.mu.Unlock()
	n := 0
	for _, c := range conns {
		if c.writeBytes(frame, 5*time.Second) == nil {
			n++
		}
	}
	return n
}

// BroadcastRaw writes pre-encoded bytes.
func (s *Server) BroadcastRaw(b []byte) {
	s.mu.Lock()
	conns := append([]*lockedWriter(nil), s.conns...)
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.writeBytes(b, 10*time.Second)
	}
}

// Connected reports the number of live connections.
func (s *Server) Connected() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}
