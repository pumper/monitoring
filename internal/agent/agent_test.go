package agent

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/pumper/monitoring/internal/agent/config"
	"github.com/pumper/monitoring/internal/event"
	"github.com/pumper/monitoring/internal/testutil/mockesl"
	"github.com/pumper/monitoring/internal/testutil/synth"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m, goleak.IgnoreTopFunction("net/http.(*persistConn).writeLoop"), goleak.IgnoreTopFunction("internal/poll.runtime_pollWait"))
}

type collector struct {
	mu     sync.Mutex
	events []event.Event
	down   atomic.Bool
	slow   time.Duration
}

func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if c.down.Load() {
		w.WriteHeader(503)
		return
	}
	if c.slow > 0 {
		time.Sleep(c.slow)
	}
	zr, err := gzip.NewReader(r.Body)
	if err != nil {
		w.WriteHeader(400)
		return
	}
	b, _ := io.ReadAll(zr)
	var bt event.Batch
	if json.Unmarshal(b, &bt) != nil {
		w.WriteHeader(400)
		return
	}
	c.mu.Lock()
	c.events = append(c.events, bt.Events...)
	c.mu.Unlock()
	_ = json.NewEncoder(w).Encode(event.IngestResponse{Status: "ok", Accepted: len(bt.Events)})
}

func (c *collector) byType() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := map[string]int{}
	for _, e := range c.events {
		m[e.EventType]++
	}
	return m
}

func (c *collector) find(t string) []event.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []event.Event
	for _, e := range c.events {
		if e.EventType == t {
			out = append(out, e)
		}
	}
	return out
}

func testConfig(t *testing.T, eslAddr, url string) *config.Config {
	t.Setenv("ESL_PASSWORD", "pw")
	t.Setenv("MONITORING_AGENT_TOKEN", "tok")
	y := "node_id: test-node\nesl:\n  addr: " + eslAddr + "\n  backoff_min: 20ms\n  backoff_max: 100ms\nserver:\n  url: " + url +
		"\n  allow_insecure_http: true\n  flush_interval: 50ms\n  batch_size: 200\ncommands:\n  interval: 5s\nhost:\n  interval: 5s\nhealth:\n  listen: 127.0.0.1:0\n"
	c, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAgentEndToEndWithMockESL(t *testing.T) {
	esl, _ := mockesl.Start("pw")
	defer esl.Close()
	col := &collector{}
	srv := httptest.NewServer(col)
	defer srv.Close()
	a, err := New(testConfig(t, esl.Addr(), srv.URL), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	waitFor(t, func() bool { return esl.Connected() == 1 })
	g := synth.NewGen(7)
	start := time.Now().Add(-time.Minute)
	n := 0
	want := map[string]int{}
	for i := 0; i < 20; i++ {
		for _, e := range g.Events(&synth.Call{Start: start.Add(time.Duration(i) * time.Second), DCreate: 20 * time.Millisecond,
			SRD: time.Second, RingTime: 2 * time.Second, Hold: 5 * time.Second, Outcome: synth.Answered, Destination: "0912", OutGateway: "gw1",
			RTPInPackets: 250, RTPOutPackets: 250}) {
			esl.Broadcast(e.Headers)
			want[e.Headers["Event-Name"]]++
			n++
		}
	}
	esl.Broadcast(g.Heartbeat(time.Now(), 3))
	waitFor(t, func() bool { return col.byType()["CHANNEL_HANGUP_COMPLETE"] == 40 && col.byType()["HEARTBEAT"] == 1 })
	// reconnect after "FreeSWITCH restart"
	esl.DropAll()
	waitFor(t, func() bool { return esl.Connected() == 1 && a.reconnects.Load() >= 1 })
	cancel()
	<-done
	if got := len(col.find("agent_status")); got == 0 {
		t.Fatal("no agent_status sent")
	}
	cmds := strings.Join(esl.Commands(), "|")
	if strings.Contains(cmds, "ALL") || !strings.Contains(cmds, "event plain CHANNEL_CREATE") || !strings.Contains(cmds, "CUSTOM sofia::gateway_state") {
		t.Fatalf("subscription: %s", cmds)
	}
	total := 0
	for k, v := range col.byType() {
		if strings.HasPrefix(k, "CHANNEL_") {
			total += v
		}
	}
	if total != n {
		t.Fatalf("lifecycle delivered %d of %d: got %v want %v; status %+v", total, n, col.byType(), want, a.StatusSnapshot())
	}
}

// TestA2QueueOverflow: server unreachable, flood of events. Memory stays
// bounded, the ESL reader never blocks, drops follow the priority policy and
// a gap event is delivered once the server is back.
func TestA2QueueOverflow(t *testing.T) {
	esl, _ := mockesl.Start("pw")
	defer esl.Close()
	col := &collector{}
	col.down.Store(true)
	srv := httptest.NewServer(col)
	defer srv.Close()
	cfg := testConfig(t, esl.Addr(), srv.URL)
	cfg.Queue.MaxEvents = 2000
	cfg.Queue.MaxBytes = 4 << 20
	cfg.Server.MaxRetries = 1
	a, _ := New(cfg, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	waitFor(t, func() bool { return esl.Connected() == 1 })

	g := synth.NewGen(9)
	start := time.Now().Add(-time.Hour)
	var frames []byte
	var hcSent int
	for i := 0; i < 1500; i++ {
		for _, e := range g.Events(&synth.Call{Start: start.Add(time.Duration(i) * 10 * time.Millisecond), DCreate: 10 * time.Millisecond,
			SRD: 500 * time.Millisecond, PDDMedia: 600 * time.Millisecond, RingTime: time.Second, Hold: time.Second, Outcome: synth.Answered, Destination: "0912"}) {
			frames = append(frames, mockesl.EncodeEvent(e.Headers)...)
			if e.Headers["Event-Name"] == "CHANNEL_HANGUP_COMPLETE" {
				hcSent++
			}
		}
	}
	runtime.GC()
	var m0 runtime.MemStats
	runtime.ReadMemStats(&m0)
	t0 := time.Now()
	esl.BroadcastRaw(frames) // mock write completes only if the reader keeps reading
	writeDur := time.Since(t0)
	waitFor(t, func() bool {
		return a.StatusSnapshot().Received["CHANNEL_HANGUP_COMPLETE"]+a.readerDrops.Load() >= int64(hcSent)
	})
	st := a.StatusSnapshot()
	if st.QueueDepth > cfg.Queue.MaxEvents || st.QueueBytes > cfg.Queue.MaxBytes {
		t.Fatalf("queue not bounded: %d events %d bytes", st.QueueDepth, st.QueueBytes)
	}
	// Retained memory, not garbage: collect first. frames (the 11 MiB input)
	// is still live, so it does not count as growth.
	runtime.GC()
	var m1 runtime.MemStats
	runtime.ReadMemStats(&m1)
	runtime.KeepAlive(frames)
	if m1.HeapAlloc > m0.HeapAlloc+64<<20 {
		t.Fatalf("heap grew by %d MiB", (m1.HeapAlloc-m0.HeapAlloc)>>20)
	}
	low := st.Dropped["CHANNEL_PROGRESS"] + st.Dropped["CHANNEL_PROGRESS_MEDIA"] + st.Dropped["CHANNEL_BRIDGE"] + st.Dropped["CHANNEL_UNBRIDGE"]
	if low == 0 {
		t.Fatalf("expected low-priority drops: %v", st.Dropped)
	}
	if st.Dropped["CHANNEL_HANGUP_COMPLETE"] > 0 && low < int64(1500*4) {
		t.Fatalf("HANGUP_COMPLETE dropped before all low-priority events were evicted: %v", st.Dropped)
	}
	// Server comes back: gap event delivered and queue drains.
	col.down.Store(false)
	waitFor(t, func() bool { return len(col.find("gap")) > 0 && a.Q.Len() == 0 })
	cancel()
	<-done
	var gd struct {
		Count  int64            `json:"count"`
		ByType map[string]int64 `json:"by_type"`
	}
	var totalGap int64
	for _, gap := range col.find("gap") {
		_ = json.Unmarshal(gap.Data, &gd)
		totalGap += gd.Count
	}
	var totalDrop int64
	for _, v := range a.StatusSnapshot().Dropped {
		totalDrop += v
	}
	if totalGap == 0 || totalGap != totalDrop {
		t.Fatalf("gap events report %d dropped, agent counted %d", totalGap, totalDrop)
	}
	if a.StatusSnapshot().Dropped["gap"] != 0 {
		t.Fatal("gap records must never be dropped")
	}
	gd.Count = totalGap
	t.Logf("A2: wrote %d bytes of ESL frames in %v; queue max %d events; drops %v; reader drops %d; gap count %d",
		len(frames), writeDur, cfg.Queue.MaxEvents, st.Dropped, st.ReaderDrops, gd.Count)
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatal("timeout waiting for condition")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type fakeAPI map[string]string

func (f fakeAPI) Api(_ context.Context, cmd string) (string, error) { return f[cmd], nil }

func TestPollStatusDiscoversGateways(t *testing.T) {
	f := fakeAPI{
		"status":                           "0 session(s) - peak 1, last 5min 0\n10000 session(s) max\n",
		"show channels count":              "\n3 total.\n",
		"sofia xmlstatus":                  "<profiles><profile><name>internal</name><type>profile</type><state>RUNNING (0)</state></profile><gateway><name>gw1</name><type>gateway</type><state>REGED</state></gateway></profiles>",
		"sofia xmlstatus profile internal": "<profile><profile-info><name>internal</name><calls-in>5</calls-in></profile-info></profile>",
		"sofia xmlstatus gateway gw1":      "<gateway><name>gw1</name><state>REGED</state><status>UP</status><calls-in>1</calls-in></gateway>",
	}
	s := PollStatus(context.Background(), f, nil, nil)
	if len(s.Gateways) != 1 || s.Gateways[0].State != "REGED" || len(s.Profiles) != 1 || *s.Channels != 3 {
		t.Fatalf("%+v", s)
	}
}
