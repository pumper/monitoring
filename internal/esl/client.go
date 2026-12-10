package esl

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

// Config for one ESL connection.
type Config struct {
	Addr         string        // host:port, default 127.0.0.1:8021
	Password     string        // never logged
	Events       []string      // event names, never ALL
	Subclasses   []string      // CUSTOM subclasses, e.g. sofia::gateway_state
	DialTimeout  time.Duration // default 5s
	ReadTimeout  time.Duration // idle read deadline; HEARTBEAT keeps it alive. default 60s
	WriteTimeout time.Duration // default 5s
	CmdTimeout   time.Duration // api command reply wait, default 5s
}

func (c *Config) defaults() {
	if c.Addr == "" {
		c.Addr = "127.0.0.1:8021"
	}
	if c.DialTimeout == 0 {
		c.DialTimeout = 5 * time.Second
	}
	if c.ReadTimeout == 0 {
		c.ReadTimeout = 60 * time.Second
	}
	if c.WriteTimeout == 0 {
		c.WriteTimeout = 5 * time.Second
	}
	if c.CmdTimeout == 0 {
		c.CmdTimeout = 5 * time.Second
	}
}

// EventHandler receives every parsed event on the reader goroutine. It MUST
// NOT block: hand the event to a bounded queue and return.
type EventHandler func(ev *Event)

// Conn is one authenticated, subscribed ESL connection.
type Conn struct {
	cfg     Config
	nc      net.Conn
	br      *bufio.Reader
	wmu     sync.Mutex // serializes writes + reply ownership
	replies chan *Frame
	done    chan struct{}
	errOnce sync.Once
	err     error
}

// Dial connects, authenticates and subscribes. It does not start reading
// events; call Run.
func Dial(ctx context.Context, cfg Config) (*Conn, error) {
	cfg.defaults()
	cmd, err := buildEventCmd(cfg.Events, cfg.Subclasses)
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: cfg.DialTimeout}
	nc, err := d.DialContext(ctx, "tcp", cfg.Addr)
	if err != nil {
		return nil, err
	}
	c := &Conn{cfg: cfg, nc: nc, br: bufio.NewReaderSize(nc, 64<<10),
		replies: make(chan *Frame, 1), done: make(chan struct{})}
	if err := c.handshake(cmd); err != nil {
		nc.Close()
		return nil, err
	}
	return c, nil
}

func (c *Conn) handshake(eventCmd string) error {
	_ = c.nc.SetDeadline(time.Now().Add(c.cfg.DialTimeout + c.cfg.CmdTimeout))
	defer c.nc.SetDeadline(time.Time{})
	f, err := readFrame(c.br)
	if err != nil {
		return fmt.Errorf("esl: reading greeting: %w", err)
	}
	if f.ContentType() == "text/rude-rejection" {
		return errors.New("esl: rejected by FreeSWITCH ACL (text/rude-rejection)")
	}
	if f.ContentType() != "auth/request" {
		return fmt.Errorf("esl: unexpected greeting %q", f.ContentType())
	}
	if err := c.writeLine("auth " + c.cfg.Password); err != nil {
		return err
	}
	if err := expectOK(c.br, "auth"); err != nil {
		return err
	}
	if err := c.writeLine(eventCmd); err != nil {
		return err
	}
	return expectOK(c.br, "event")
}

func expectOK(br *bufio.Reader, what string) error {
	for {
		f, err := readFrame(br)
		if err != nil {
			return fmt.Errorf("esl: %s reply: %w", what, err)
		}
		if f.ContentType() != "command/reply" {
			continue
		}
		rt := f.Headers["Reply-Text"]
		if strings.HasPrefix(rt, "+OK") {
			return nil
		}
		// Do not echo anything that could contain the password.
		return fmt.Errorf("esl: %s failed: %s", what, firstWord(rt))
	}
}

func firstWord(s string) string {
	if i := strings.IndexByte(s, ' '); i > 0 {
		return s[:i] + " " + strings.SplitN(s[i+1:], " ", 2)[0]
	}
	return s
}

func (c *Conn) writeLine(s string) error {
	_ = c.nc.SetWriteDeadline(time.Now().Add(c.cfg.WriteTimeout))
	_, err := c.nc.Write([]byte(s + "\n\n"))
	return err
}

// Run is the reader loop. It only parses frames and calls h. It returns when
// the connection fails, the context is cancelled, or FreeSWITCH disconnects.
func (c *Conn) Run(ctx context.Context, h EventHandler) error {
	stop := context.AfterFunc(ctx, func() { c.nc.Close() })
	defer stop()
	defer close(c.done)
	for {
		_ = c.nc.SetReadDeadline(time.Now().Add(c.cfg.ReadTimeout))
		f, err := readFrame(c.br)
		if err != nil {
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			c.fail(err)
			c.nc.Close()
			return err
		}
		switch f.ContentType() {
		case "text/event-plain":
			ev, perr := ParseEventPlain(f.Body)
			if perr == nil {
				h(ev)
			}
		case "api/response", "command/reply":
			select {
			case c.replies <- f:
			default: // nobody waiting (timed out caller); discard
			}
		case "text/disconnect-notice":
			err := errors.New("esl: disconnect notice from FreeSWITCH")
			c.fail(err)
			c.nc.Close()
			return err
		}
	}
}

func (c *Conn) fail(err error) { c.errOnce.Do(func() { c.err = err }) }

// Api sends one allowlisted read-only api command and waits for its reply.
// Run must be active on another goroutine.
func (c *Conn) Api(ctx context.Context, cmd string) (string, error) {
	if err := CheckAllowed(cmd); err != nil {
		return "", err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	// Drain a stale reply from a previously timed-out command.
	select {
	case <-c.replies:
	default:
	}
	if err := c.writeLine("api " + cmd); err != nil {
		return "", err
	}
	t := time.NewTimer(c.cfg.CmdTimeout)
	defer t.Stop()
	select {
	case f := <-c.replies:
		return string(f.Body), nil
	case <-t.C:
		return "", errors.New("esl: api command timeout")
	case <-c.done:
		return "", errors.New("esl: connection closed")
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Close closes the connection.
func (c *Conn) Close() error { return c.nc.Close() }
