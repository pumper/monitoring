package acceptance

import (
	"runtime"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/testutil/pipeline"
	"github.com/pumper/monitoring/internal/testutil/synth"
)

// TestA1ServerUnavailable: the monitoring server is unavailable in three ways
// (HTTP 503, blackholed - TCP accepted but never answered, and a long outage
// that overflows a small queue). The agent stays up and connected to ESL, the
// ESL reader never blocks, memory stays bounded, drop and gap counters follow
// the priority policy, and everything still queued is delivered after recovery.
func TestA1ServerUnavailable(t *testing.T) {
	// Small queue so phase 3 overflows quickly: 20,000 events / 16 MiB.
	e := pipeline.Start(t, pipeline.Options{QueueMaxEvents: 20000, QueueMaxBytes: 16 << 20})
	g := synth.NewGen(101)
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)

	// Phase 1: 503 for 10 s at 500 events/s. Nothing is lost.
	e.SetIngestDown(true)
	tot1, hc1 := rateFeeder(t, e, g, 500, 10*time.Second, base)
	st := e.Agent.StatusSnapshot()
	if !st.Connected {
		t.Fatal("agent lost ESL while the server returned 503")
	}
	if st.QueueDepth == 0 || st.TransportErrors+st.Retries == 0 {
		t.Fatalf("phase 1: expected queued events and failed sends, got depth %d errors %d retries %d", st.QueueDepth, st.TransportErrors, st.Retries)
	}
	if len(st.Dropped) != 0 || st.ReaderDrops != 0 {
		t.Fatalf("phase 1 drops %v reader %d", st.Dropped, st.ReaderDrops)
	}
	t.Logf("A1 phase 1 (503 for 10s, %d events, %d HANGUP_COMPLETE): queue %d, errors %d, retries %d, drops none",
		tot1, hc1, st.QueueDepth, st.TransportErrors, st.Retries)

	// Phase 2: blackholed server for 12 s (each request waits for the 5 s client timeout).
	e.SetIngestDown(false)
	e.SetIngestHang(true)
	tot2, hc2 := rateFeeder(t, e, g, 500, 12*time.Second, base.Add(time.Minute))
	st = e.Agent.StatusSnapshot()
	if !st.Connected || st.ReaderDrops != 0 || len(st.Dropped) != 0 {
		t.Fatalf("phase 2: connected %v reader drops %d drops %v", st.Connected, st.ReaderDrops, st.Dropped)
	}
	t.Logf("A1 phase 2 (blackhole for 12s, %d events, %d HANGUP_COMPLETE): queue %d, transport errors %d",
		tot2, hc2, st.QueueDepth, st.TransportErrors)

	// Recover: everything from phases 1 and 2 must arrive.
	e.SetIngestHang(false)
	want := int64(tot1 + tot2)
	e.WaitFor(3*time.Minute, "phase 1+2 events persisted", func() bool {
		return e.Count(`SELECT count(*) FROM raw_events WHERE event_type LIKE 'CHANNEL_%'`) == want
	})
	if n := e.Count(`SELECT count(*) FROM raw_events WHERE event_type='CHANNEL_HANGUP_COMPLETE'`); n != int64(hc1+hc2) {
		t.Fatalf("HANGUP_COMPLETE persisted %d want %d", n, hc1+hc2)
	}
	t.Logf("A1 recovery: all %d lifecycle events of phases 1+2 persisted, none lost", want)

	// Phase 3: 40 s outage at 1,000 events/s = 40,000 events into a 20,000-event queue.
	e.SetIngestDown(true)
	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	feedStart := time.Now()
	tot3, hc3 := rateFeeder(t, e, g, 1000, 40*time.Second, base.Add(2*time.Minute))
	feedDur := time.Since(feedStart)
	runtime.GC()
	runtime.ReadMemStats(&m1)
	st = e.Agent.StatusSnapshot()
	var dropped int64
	for _, n := range st.Dropped {
		dropped += n
	}
	if !st.Connected {
		t.Fatal("agent disconnected from ESL during overflow")
	}
	if st.ReaderDrops != 0 {
		t.Fatalf("ESL reader dropped %d (reader must never block)", st.ReaderDrops)
	}
	if feedDur > 42*time.Second {
		t.Fatalf("feeder slowed down to %s: the ESL socket was back-pressured", feedDur)
	}
	if st.QueueDepth > st.QueueMaxEvents || st.QueueBytes > st.QueueMaxBytes {
		t.Fatalf("queue over limit: %d/%d events %d/%d bytes", st.QueueDepth, st.QueueMaxEvents, st.QueueBytes, st.QueueMaxBytes)
	}
	if dropped == 0 {
		t.Fatal("expected drops with 40,000 events into a 20,000 queue")
	}
	// Priority: low-value events go first; HANGUP_COMPLETE last.
	if st.Dropped["CHANNEL_HANGUP_COMPLETE"] > 0 && (st.Dropped["CHANNEL_PROGRESS"]+st.Dropped["CHANNEL_BRIDGE"]+st.Dropped["CHANNEL_UNBRIDGE"]) == 0 {
		t.Fatalf("HANGUP_COMPLETE dropped before PROGRESS/BRIDGE: %v", st.Dropped)
	}
	heapGrowth := int64(m1.HeapAlloc) - int64(m0.HeapAlloc)
	t.Logf("A1 phase 3 (503 for %s, %d events, %d HANGUP_COMPLETE into 20,000/16 MiB queue): depth %d, bytes %d, dropped %d %v, reader drops 0, heap growth %.1f MiB",
		feedDur.Round(time.Millisecond), tot3, hc3, st.QueueDepth, st.QueueBytes, dropped, st.Dropped, float64(heapGrowth)/(1<<20))
	// The whole process (test harness + processor + agent) must stay far below
	// an unbounded 40,000-event backlog plus slack.
	if heapGrowth > 64<<20 {
		t.Fatalf("heap grew %d bytes during overflow", heapGrowth)
	}

	// Recovery: queued events arrive and the server learns about the gap.
	e.SetIngestDown(false)
	e.WaitFor(3*time.Minute, "queue drained", func() bool { return e.Agent.StatusSnapshot().QueueDepth == 0 })
	e.WaitFor(time.Minute, "gap persisted", func() bool {
		return e.Count(`SELECT count(*) FROM node_samples WHERE kind='gap'`) > 0
	})
	var gapTotal int64
	e.WaitFor(time.Minute, "gap totals match drops", func() bool {
		gapTotal = e.Count(`SELECT COALESCE(sum((data->>'count')::bigint),0) FROM node_samples WHERE kind='gap'`)
		return gapTotal == dropped
	})
	// Queue depth 0 means sent; the processor persists from JetStream
	// asynchronously, so wait for the accounting to close.
	var persisted3 int64
	e.WaitFor(2*time.Minute, "phase 3 persisted + dropped = emitted", func() bool {
		persisted3 = e.Count(`SELECT count(*) FROM raw_events WHERE event_type LIKE 'CHANNEL_%'`) - want
		return persisted3+dropped == int64(tot3)
	})
	t.Logf("A1 phase 3 recovery: persisted %d + dropped %d = emitted %d; gap records total %d (= drops); agent never restarted (uptime %.0fs)",
		persisted3, dropped, tot3, gapTotal, e.Agent.StatusSnapshot().UptimeSeconds)
}
