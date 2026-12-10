package esl_test

import (
	"bufio"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/esl"
	"github.com/pumper/monitoring/internal/testutil/mockesl"
)

func TestAllowlist(t *testing.T) {
	ok := []string{"status", "show channels count", "show calls count", "sofia status", "sofia xmlstatus",
		"sofia xmlstatus gateway Trunk-1", "sofia xmlstatus profile internal", "sofia xmlstatus gateway trunk_361ccc3c-7f96-481f-a8e3-3425eb4ed560"}
	for _, c := range ok {
		if err := esl.CheckAllowed(c); err != nil {
			t.Errorf("%q should be allowed: %v", c, err)
		}
	}
	bad := []string{"originate sofia/x &park", "uuid_kill abc", "hupall", "reloadxml", "sofia profile internal restart",
		"bgapi status", "uuid_bridge a b", "uuid_transfer a b", "sofia xmlstatus gateway a b", "status\napi hupall",
		"sofia xmlstatus gateway x;hupall", "sofia xmlstatus profile internal\n\nhupall", " status", "status ",
		"shutdown", "fsctl shutdown", "reload mod_sofia", "show channels", "sofia xmlstatus gateway ", "killgw x",
		"sofia profile external killgw x", "unload mod_sofia", "sofia xmlstatus gateway $(x)", "system rm -rf /"}
	for _, c := range bad {
		if err := esl.CheckAllowed(c); err == nil {
			t.Errorf("%q must be refused", c)
		}
	}
}

// TestNonAllowlistedCommandNeverSent proves at the socket level that a refused
// command never reaches FreeSWITCH.
func TestNonAllowlistedCommandNeverSent(t *testing.T) {
	srv, err := mockesl.Start("pw")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	srv.APIReply = func(cmd string) string { return "+OK " + cmd }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, err := esl.Dial(ctx, esl.Config{Addr: srv.Addr(), Password: "pw", Events: []string{"HEARTBEAT"}})
	if err != nil {
		t.Fatal(err)
	}
	go c.Run(ctx, func(*esl.Event) {})
	for _, cmd := range []string{"hupall", "originate user/1000 &park", "reloadxml", "status\napi hupall"} {
		if _, err := c.Api(ctx, cmd); err == nil {
			t.Fatalf("%q accepted", cmd)
		}
	}
	if r, err := c.Api(ctx, "status"); err != nil || r != "+OK status" {
		t.Fatalf("status: %q %v", r, err)
	}
	time.Sleep(50 * time.Millisecond)
	cmds := srv.Commands()
	want := []string{"auth pw", "event plain HEARTBEAT", "api status"}
	if strings.Join(cmds, "|") != strings.Join(want, "|") {
		t.Fatalf("commands sent: %q want %q", cmds, want)
	}
}

func TestSubscriptionNeverAll(t *testing.T) {
	ctx := context.Background()
	for _, ev := range [][]string{{"ALL"}, {"CHANNEL_CREATE", "ALL"}, {"CUSTOM"}, {"channel create"}} {
		if _, err := esl.Dial(ctx, esl.Config{Addr: "127.0.0.1:1", Events: ev}); err == nil || !strings.Contains(err.Error(), "invalid event") {
			t.Errorf("%v: expected invalid event error, got %v", ev, err)
		}
	}
}

func TestBadPasswordAndRudeRejection(t *testing.T) {
	srv, _ := mockesl.Start("right")
	defer srv.Close()
	_, err := esl.Dial(context.Background(), esl.Config{Addr: srv.Addr(), Password: "wrong", Events: []string{"HEARTBEAT"}})
	if err == nil || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("expected auth error without echoing the password, got %v", err)
	}
}

func TestParseEventPlainDecodes(t *testing.T) {
	ev, err := esl.ParseEventPlain([]byte("Event-Name: CHANNEL_CREATE\nCaller-Caller-ID-Name: John%20Doe\nvariable_x: a%2Bb\n\n"))
	if err != nil {
		t.Fatal(err)
	}
	if ev.Get("Caller-Caller-ID-Name") != "John Doe" || ev.Get("variable_x") != "a+b" {
		t.Fatalf("%v", ev.Headers)
	}
	if _, err := esl.ParseEventPlain([]byte("Foo: bar\n\n")); err == nil {
		t.Fatal("expected error for missing Event-Name")
	}
}

func TestReaderReceivesEventsAndDisconnect(t *testing.T) {
	srv, _ := mockesl.Start("pw")
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := esl.Dial(ctx, esl.Config{Addr: srv.Addr(), Password: "pw", Events: []string{"HEARTBEAT"}})
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 10)
	done := make(chan error)
	go func() { done <- c.Run(ctx, func(e *esl.Event) { got <- e.Name() }) }()
	time.Sleep(20 * time.Millisecond)
	srv.Broadcast(map[string]string{"Event-Name": "HEARTBEAT", "Event-Date-Timestamp": "1"})
	if n := <-got; n != "HEARTBEAT" {
		t.Fatal(n)
	}
	srv.DropAll()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected error on disconnect")
		}
	case <-ctx.Done():
		t.Fatal("reader did not return on disconnect")
	}
}

func TestReadDeadline(t *testing.T) {
	srv, _ := mockesl.Start("pw")
	defer srv.Close()
	ctx := context.Background()
	c, err := esl.Dial(ctx, esl.Config{Addr: srv.Addr(), Password: "pw", Events: []string{"HEARTBEAT"}, ReadTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := c.Run(ctx, func(*esl.Event) {}); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("expected timeout error, got %v after %v", err, time.Since(start))
	}
}

var _ = bufio.NewReader
