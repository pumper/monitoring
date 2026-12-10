package acceptance

import (
	"os"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/testutil/mockesl"
	"github.com/pumper/monitoring/internal/testutil/pipeline"
	"github.com/pumper/monitoring/internal/testutil/synth"
)

// rateFeeder emits synthetic events at a fixed rate through the mock ESL in
// 50 ms ticks. Returns counts of emitted events and HANGUP_COMPLETE events.
func rateFeeder(t *testing.T, e *pipeline.Env, g *synth.Gen, rate int, dur time.Duration, base time.Time) (total, hc int) {
	t.Helper()
	tick := 50 * time.Millisecond
	perTick := rate * int(tick) / int(time.Second)
	var buf []synth.Event
	call := 0
	next := time.Now()
	end := next.Add(dur)
	for time.Now().Before(end) {
		var frames []byte
		for i := 0; i < perTick; i++ {
			if len(buf) == 0 {
				buf = g.Events(&synth.Call{Start: base.Add(time.Duration(call) * 10 * time.Millisecond), DCreate: 20 * time.Millisecond,
					SRD: 700 * time.Millisecond, PDDMedia: 900 * time.Millisecond, RingTime: 3 * time.Second, Hold: 30 * time.Second,
					Outcome: synth.Answered, InGateway: "gwIn", OutGateway: "gwOut", Destination: "0912000", RTPInPackets: 1500, RTPOutPackets: 1500})
				call++
			}
			ev := buf[0]
			buf = buf[1:]
			frames = append(frames, mockesl.EncodeEvent(ev.Headers)...)
			total++
			if ev.Headers["Event-Name"] == "CHANNEL_HANGUP_COMPLETE" {
				hc++
			}
		}
		e.ESL.BroadcastRaw(frames)
		next = next.Add(tick)
		if d := time.Until(next); d > 0 {
			time.Sleep(d)
		}
	}
	return total, hc
}

func durEnv(k string, d time.Duration) time.Duration {
	if v, err := time.ParseDuration(os.Getenv(k)); err == nil {
		return v
	}
	return d
}

// TestA4Throughput: 4,000 events/s sustained with zero drops end to end.
func TestA4Throughput(t *testing.T) {
	e := pipeline.Start(t, pipeline.Options{})
	dur := durEnv("A4_DURATION", 60*time.Second)
	g := synth.NewGen(44)
	base := time.Now().UTC().Add(-2 * time.Hour)
	t0 := time.Now()
	total, hc := rateFeeder(t, e, g, 4000, dur, base)
	feed := time.Since(t0)
	e.WaitFor(5*time.Minute, "all events persisted", func() bool {
		return e.Count(`SELECT count(*) FROM raw_events WHERE event_type LIKE 'CHANNEL_%'`) == int64(total)
	})
	drain := time.Since(t0)
	st := e.Agent.StatusSnapshot()
	var drops int64
	for _, v := range st.Dropped {
		drops += v
	}
	t.Logf("A4 sustained: %d events (%d HANGUP_COMPLETE) in %v = %.0f events/s offered; persisted all after %v; agent drops %d, reader drops %d, retries %d",
		total, hc, feed.Round(time.Millisecond), float64(total)/feed.Seconds(), drain.Round(time.Millisecond), drops, st.ReaderDrops, st.Retries)
	if drops != 0 || st.ReaderDrops != 0 {
		t.Fatalf("drops: queue %v reader %d", st.Dropped, st.ReaderDrops)
	}
	if float64(total)/feed.Seconds() < 3900 {
		t.Fatalf("offered rate too low: %.0f/s", float64(total)/feed.Seconds())
	}
}

// TestA4Outage: 60 s server outage at 2,000 events/s, no HANGUP_COMPLETE lost.
func TestA4Outage(t *testing.T) {
	e := pipeline.Start(t, pipeline.Options{})
	outage := durEnv("A4_OUTAGE", 60*time.Second)
	g := synth.NewGen(45)
	base := time.Now().UTC().Add(-3 * time.Hour)
	e.SetIngestDown(true)
	total, hc := rateFeeder(t, e, g, 2000, outage, base)
	peak := e.Agent.StatusSnapshot()
	e.SetIngestDown(false)
	t0 := time.Now()
	e.WaitFor(5*time.Minute, "HANGUP_COMPLETE persisted", func() bool {
		return e.Count(`SELECT count(*) FROM raw_events WHERE event_type='CHANNEL_HANGUP_COMPLETE'`) == int64(hc)
	})
	st := e.Agent.StatusSnapshot()
	t.Logf("A4 outage: %v at 2000/s: %d events (%d HANGUP_COMPLETE) queued; queue peak depth %d (%d MiB); recovered in %v; drops %v; transport errors %d",
		outage, total, hc, peak.QueueDepth, peak.QueueBytes>>20, time.Since(t0).Round(time.Millisecond), st.Dropped, st.TransportErrors)
	if st.Dropped["CHANNEL_HANGUP_COMPLETE"] != 0 {
		t.Fatal("HANGUP_COMPLETE dropped")
	}
	e.WaitFor(5*time.Minute, "all events persisted", func() bool {
		return e.Count(`SELECT count(*) FROM raw_events WHERE event_type LIKE 'CHANNEL_%'`) == int64(total)
	})
}
