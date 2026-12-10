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
	conns     []net.Conn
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
		c.Close()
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
		s.mu.Lock()
		s.conns = append(s.conns, c)
		s.mu.Unlock()
		s.wg.Add(1)
		go func() { defer s.wg.Done(); s.serve(c) }()
	}
}

func (s *Server) serve(c net.Conn) {
	defer c.Close()
	w := &lockedWriter{c: c}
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
	conns := append([]net.Conn(nil), s.conns...)
	s.mu.Unlock()
	n := 0
	for _, c := range conns {
		_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Write(frame); err == nil {
			n++
		}
	}
	return n
}

// BroadcastRaw writes pre-encoded bytes.
func (s *Server) BroadcastRaw(b []byte) {
	s.mu.Lock()
	conns := append([]net.Conn(nil), s.conns...)
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, _ = c.Write(b)
	}
}

// Connected reports the number of live connections.
func (s *Server) Connected() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}
