// Command esl-capture is an M0 verification helper: it connects read-only to a
// FreeSWITCH event socket, subscribes to the events this project uses, and
// writes each raw event as one JSON object per line. It sends no command other
// than auth, the event subscription and allowlisted read-only api commands.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/pumper/monitoring/internal/esl"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8021", "ESL address")
	out := flag.String("out", "events.jsonl", "output file")
	dur := flag.Duration("duration", time.Hour, "capture duration")
	apis := flag.String("api", "", "semicolon-separated allowlisted api commands to run once and print")
	flag.Parse()
	pw := os.Getenv("ESL_PASSWORD")
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	ctx, cancel2 := context.WithTimeout(ctx, *dur)
	defer cancel2()

	c, err := esl.Dial(ctx, esl.Config{Addr: *addr, Password: pw,
		Events: []string{"CHANNEL_CREATE", "CHANNEL_OUTGOING", "CHANNEL_PROGRESS", "CHANNEL_PROGRESS_MEDIA",
			"CHANNEL_ANSWER", "CHANNEL_BRIDGE", "CHANNEL_UNBRIDGE", "CHANNEL_HANGUP", "CHANNEL_HANGUP_COMPLETE", "HEARTBEAT"},
		Subclasses:  []string{"sofia::gateway_state", "sofia::gateway_add", "sofia::gateway_delete"},
		ReadTimeout: 5 * time.Minute})
	if err != nil {
		fmt.Fprintln(os.Stderr, "dial:", err)
		os.Exit(1)
	}
	f, err := os.Create(*out)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer f.Close()
	ch := make(chan *esl.Event, 10000)
	go func() {
		enc := json.NewEncoder(f)
		for ev := range ch {
			_ = enc.Encode(ev.Headers)
		}
	}()
	if *apis != "" {
		go func() {
			time.Sleep(200 * time.Millisecond)
			for _, a := range strings.Split(*apis, ";") {
				r, err := c.Api(ctx, a)
				fmt.Printf("=== api %s (err=%v)\n%s\n", a, err, r)
			}
		}()
	}
	err = c.Run(ctx, func(ev *esl.Event) {
		select {
		case ch <- ev:
		default:
		}
	})
	close(ch)
	time.Sleep(200 * time.Millisecond)
	fmt.Fprintln(os.Stderr, "stopped:", err)
}
