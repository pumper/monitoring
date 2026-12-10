// Package accuracy replays synthetic ESL streams with KNOWN parameters through
// the real agent -> ingestion -> JetStream -> processor -> PostgreSQL path and
// checks the KPIs in kpi_slots against values computed independently from the
// scenario definition (not from the implementation).
package accuracy

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/kpi"
	"github.com/pumper/monitoring/internal/testutil/pipeline"
	"github.com/pumper/monitoring/internal/testutil/synth"
)

// Scenario: one hour starting 10:00 UTC, 2 CPS inbound on gwIn -> gwOut,
// AHT known, outcome mix known, every call holds 200 s so most calls cross a
// 5-minute boundary.
type scenario struct {
	start    time.Time
	cps      int
	seconds  int
	hold     time.Duration
	ring     time.Duration
	dcreate  time.Duration
	srd      time.Duration
	mix      []synth.Outcome // round-robin
	testRuns []kpi.TestRun
}

type expect struct {
	bids, seizures, answered, invites, inv200, seer, isa, ner float64
	busy, noAns, rej, unav, tmo, cancel, noroute              float64
	occIn, occOut, occBridged                                 map[time.Time]float64 // per 5-min slot
	codes                                                     map[string]int64
}

func (s scenario) calls() []*synth.Call {
	var out []*synth.Call
	n := 0
	for sec := 0; sec < s.seconds; sec++ {
		for k := 0; k < s.cps; k++ {
			o := s.mix[n%len(s.mix)]
			c := &synth.Call{Start: s.start.Add(time.Duration(sec)*time.Second + time.Duration(k)*time.Second/time.Duration(s.cps)),
				DCreate: s.dcreate, SRD: s.srd, RingTime: s.ring, Hold: s.hold, Outcome: o, InGateway: "gwIn", OutGateway: "gwOut",
				Destination: "0912000" + string(rune('0'+n%10)), RTPInPackets: 10000, RTPOutPackets: 10000, RTPLossRate: 0.01}
			if o == synth.NoRoute {
				c.DCreate = 5 * time.Millisecond
			}
			out = append(out, c)
			n++
		}
	}
	return out
}

// expected computes the KPI ground truth from the scenario definition.
func (s scenario) expected(calls []*synth.Call) expect {
	e := expect{occIn: map[time.Time]float64{}, occOut: map[time.Time]float64{}, occBridged: map[time.Time]float64{}, codes: map[string]int64{}}
	addOcc := func(m map[time.Time]float64, from, to time.Time) {
		for t := from.Truncate(5 * time.Minute); t.Before(to); t = t.Add(5 * time.Minute) {
			a, b := maxT(from, t), minT(to, t.Add(5*time.Minute))
			if b.After(a) {
				m[t] += b.Sub(a).Seconds()
			}
		}
	}
	for _, c := range calls {
		e.bids++
		aCreate := c.Start
		if c.Outcome == synth.NoRoute {
			e.noroute++
			e.codes["404"]++
			// A-leg created at Start, hung up at Start+DCreate (synth), no B-leg.
			addOcc(e.occIn, aCreate, aCreate.Add(c.DCreate))
			continue
		}
		e.seizures++
		e.invites++
		bCreate := c.Start.Add(c.DCreate)
		final := bCreate.Add(c.RingTime)
		var aEnd, bEnd time.Time
		switch c.Outcome {
		case synth.Answered:
			e.answered++
			e.inv200++
			e.seer++
			e.ner++
			e.codes["200"]++
			aAns := final.Add(300 * time.Microsecond)
			bEnd = aAns.Add(c.Hold)
			aEnd = bEnd.Add(time.Millisecond)
			addOcc(e.occBridged, final, bEnd)
		default:
			bEnd = final
			aEnd = final.Add(time.Millisecond)
			switch c.Outcome {
			case synth.Busy:
				e.busy++
				e.seer++
				e.ner++
				e.codes["486"]++
			case synth.NoAnswer:
				e.noAns++
				e.seer++
				e.ner++
				e.codes["480"]++
			case synth.Rejected:
				e.rej++
				e.seer++
				e.ner++
				e.codes["603"]++
			case synth.Unavailable:
				e.unav++
				e.isa++
				e.codes["503"]++
			case synth.Timeout:
				e.tmo++
				e.isa++
				e.ner++ // 408 is ring_no_answer in the default NER mapping
				e.codes["408"]++
			case synth.CallerCancel:
				e.cancel++
				e.codes["487"]++
			}
		}
		addOcc(e.occIn, aCreate, aEnd)
		addOcc(e.occOut, bCreate, bEnd)
	}
	return e
}

func maxT(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minT(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

type slotRow struct {
	start    time.Time
	counters map[string]float64
	maps     map[string]map[string]int64
	hist     struct {
		H      map[string]*kpi.Hist `json:"h"`
		CPSIn  []int32              `json:"cps_in"`
		CPSOut []int32              `json:"cps_out"`
	}
}

func loadSlots(t *testing.T, e *pipeline.Env, l int, class string) []slotRow {
	rows, err := e.Pool.Query(context.Background(), `SELECT slot_start, counters, maps, histograms FROM kpi_slots
		WHERE slot_len=$1 AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group='*' AND traffic_class=$2
		ORDER BY slot_start`, l, class)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []slotRow
	for rows.Next() {
		var r slotRow
		var c, m, h []byte
		if err := rows.Scan(&r.start, &c, &m, &h); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(c, &r.counters)
		_ = json.Unmarshal(m, &r.maps)
		_ = json.Unmarshal(h, &r.hist)
		r.start = r.start.UTC()
		out = append(out, r)
	}
	return out
}

func near(t *testing.T, what string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s: got %.6f want %.6f (tolerance %.6f)", what, got, want, tol)
	} else {
		t.Logf("%-28s got %12.4f want %12.4f", what, got, want)
	}
}

func TestAccuracy(t *testing.T) {
	sc := scenario{start: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), cps: 2, seconds: 1800, hold: 200 * time.Second,
		ring: 4 * time.Second, dcreate: 25 * time.Millisecond, srd: 900 * time.Millisecond,
		mix: []synth.Outcome{synth.Answered, synth.Answered, synth.Answered, synth.Answered, synth.Answered, synth.Answered,
			synth.Busy, synth.NoAnswer, synth.Rejected, synth.Unavailable, synth.Timeout, synth.CallerCancel, synth.NoRoute, synth.Answered}}
	// Make "now" irrelevant: the scenario is in the past (older than the late window), so all slots finalize.
	calls := sc.calls()
	exp := sc.expected(calls)

	e := pipeline.Start(t, pipeline.Options{BatchSize: 1000, FlushInterval: 100 * time.Millisecond})
	g := synth.NewGen(2026)
	// Feed calls in start order, but each call's events at once (events of
	// concurrent calls interleave across batches; order inside a call kept).
	var frames int
	for _, c := range calls {
		for _, ev := range g.Events(c) {
			e.ESL.Broadcast(ev.Headers)
			frames++
		}
	}
	e.WaitFor(5*time.Minute, "events", func() bool {
		return e.Count(`SELECT count(*) FROM raw_events WHERE event_type LIKE 'CHANNEL_%'`) == int64(frames)
	})
	e.WaitFor(5*time.Minute, "calls finalized", func() bool { return e.Count(`SELECT count(*) FROM calls`) == int64(len(calls)) })
	e.WaitFor(5*time.Minute, "slots", func() bool {
		return e.Count(`SELECT COALESCE(sum((counters->>'calls')::numeric),0)::bigint FROM kpi_slots WHERE slot_len=300
			AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group='*'`) == int64(len(calls)) &&
			e.Count(`SELECT count(*) FROM kpi_slots WHERE NOT finalized`) == 0
	})
	// Re-finalize everything once more (idempotency): results must not change.
	if _, err := e.Pool.Exec(context.Background(), `UPDATE legs SET updated_at = now()`); err != nil {
		t.Fatal(err)
	}
	e.WaitFor(2*time.Minute, "re-finalized", func() bool { return e.Count(`SELECT count(*) FROM calls WHERE finalize_count < 2`) == 0 })
	time.Sleep(time.Second)

	slots := loadSlots(t, e, 300, "production")
	sum := func(k string) float64 {
		var s float64
		for _, r := range slots {
			s += r.counters[k]
		}
		return s
	}
	// Counts (exact).
	near(t, "bids", sum("bids"), exp.bids, 0)
	near(t, "seizures", sum("seizures"), exp.seizures, 0)
	near(t, "answered", sum("seizures_answered"), exp.answered, 0)
	near(t, "invites_200", sum("invites_200"), exp.inv200, 0)
	near(t, "invites_seer", sum("invites_seer"), exp.seer, 0)
	near(t, "invites_isa", sum("invites_isa"), exp.isa, 0)
	near(t, "ner_effective", sum("ner_effective"), exp.ner, 0)
	near(t, "blocked (no route)", sum("blocked"), exp.noroute, 0)
	// Ratios over the whole run.
	near(t, "ASR %", 100*sum("seizures_answered")/sum("seizures"), 100*exp.answered/exp.seizures, 1e-9)
	near(t, "ABR %", 100*sum("bids_answered")/sum("bids"), 100*exp.answered/exp.bids, 1e-9)
	near(t, "SER %", 100*sum("invites_200")/(sum("invites")-sum("invites_3xx")), 100*exp.inv200/exp.invites, 1e-9)
	near(t, "NER %", 100*sum("ner_effective")/sum("seizures"), 100*exp.ner/exp.seizures, 1e-9)
	// Response codes.
	codes := map[string]int64{}
	for _, r := range slots {
		for k, v := range r.maps["sip_code"] {
			codes[k] += v
		}
	}
	for k, v := range exp.codes {
		near(t, "sip_code "+k, float64(codes[k]), float64(v), 0)
	}
	// CPS: average per slot and peak (exactly cps per second inside the run).
	for _, r := range slots {
		if r.start.Before(sc.start) || !r.start.Add(5*time.Minute).Before(sc.start.Add(time.Duration(sc.seconds)*time.Second)) {
			continue
		}
		near(t, "CPS in avg "+r.start.Format("15:04"), r.counters["bids"]/300, float64(sc.cps), 1e-9)
		var pk int32
		for _, v := range r.hist.CPSIn {
			pk = max(pk, v)
		}
		near(t, "CPS in peak "+r.start.Format("15:04"), float64(pk), float64(sc.cps), 0)
	}
	// Erlang with slot-boundary splitting: tolerance 1 ms of occupancy per call per slot (timestamp rounding to µs).
	tol := float64(len(calls)) * 0.001
	for _, r := range slots {
		near(t, "Erlang in  "+r.start.Format("15:04"), r.counters["occ_in_s"]/300, exp.occIn[r.start]/300, tol/300)
		near(t, "Erlang out "+r.start.Format("15:04"), r.counters["occ_out_s"]/300, exp.occOut[r.start]/300, tol/300)
		near(t, "Erlang br  "+r.start.Format("15:04"), r.counters["occ_bridged_s"]/300, exp.occBridged[r.start]/300, tol/300)
	}
	var totIn, expIn float64
	for _, r := range slots {
		totIn += r.counters["occ_in_s"]
	}
	for _, v := range exp.occIn {
		expIn += v
	}
	near(t, "total in-occupancy s", totIn, expIn, tol)
	// AHT: mean(release - outbound INVITE) over completed outbound calls.
	var ahtSum, ahtN float64
	for _, c := range calls {
		if c.Outcome == synth.NoRoute {
			continue
		}
		ahtN++
		if c.Outcome == synth.Answered {
			ahtSum += (c.RingTime + 300*time.Microsecond + c.Hold).Seconds() * 1000
		} else {
			ahtSum += c.RingTime.Seconds() * 1000
		}
	}
	near(t, "AHT ms", sum("aht_sum_ms")/sum("aht_count"), ahtSum/ahtN, 0.01)
	// B-leg answer -> B-leg release = 300 µs (synth A-answer offset) + hold.
	near(t, "ACT ms", sum("act_sum_ms")/sum("act_count"), sc.hold.Seconds()*1000+0.3, 0.01)
	// D_Create P50/P99: all exactly 25 ms (outgoing 50 µs later than create in synth) -> within the histogram (20,50] bucket clamp to min/max.
	h := kpi.NewHist(kpi.DelayBucketsMs)
	for _, r := range slots {
		h.Merge(r.hist.H["d_create_ms"])
	}
	near(t, "D_Create P99 ms", *h.Quantile(kpi.DelayBucketsMs, 0.99), 25.05, 0.01)
	hs := kpi.NewHist(kpi.DelayBucketsMs)
	for _, r := range slots {
		hs.Merge(r.hist.H["srd_ms"])
	}
	near(t, "SRD P50 ms", *hs.Quantile(kpi.DelayBucketsMs, 0.5), 900, 0.01)
	// MOS: 1% loss on A inbound -> E-model value.
	wantMOS := kpi.MOS(kpi.RFactor(kpi.Codecs["PCMA"], 100*100/10000.0, 1, 0))
	var mos float64
	_ = e.Pool.QueryRow(context.Background(), `SELECT avg(mos_worst) FROM calls WHERE answered`).Scan(&mos)
	near(t, "worst MOS (1% loss)", mos, wantMOS, 1e-6)
	// Roll-up consistency: hourly slots equal the sum of 5-minute slots.
	hourly := loadSlots(t, e, 3600, "production")
	var hb float64
	for _, r := range hourly {
		hb += r.counters["bids"]
	}
	near(t, "hourly roll-up bids", hb, exp.bids, 0)
	// Idempotency: re-finalization did not double count.
	if n := e.Count(`SELECT count(*) FROM calls`); n != int64(len(calls)) {
		t.Fatalf("calls %d", n)
	}
}

// Test traffic outside a registered run is excluded from production KPIs;
// inside a run it is classified test_run.
func TestAccuracyTestTraffic(t *testing.T) {
	e := pipeline.Start(t, pipeline.Options{})
	base := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	if _, err := e.Pool.Exec(context.Background(), `INSERT INTO test_runs (label, start_at, end_at, planned_cps, planned_aht_s)
		VALUES ('run1',$1,$2,'5',60)`, base.Add(10*time.Minute), base.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	g := synth.NewGen(3)
	for i := 0; i < 30; i++ {
		c := &synth.Call{Start: base.Add(time.Duration(i) * time.Minute), DCreate: 10 * time.Millisecond, SRD: time.Second, RingTime: 2 * time.Second,
			Hold: 10 * time.Second, Outcome: synth.Answered, OutGateway: "gw", Destination: "1", Test: i%2 == 0}
		for _, ev := range g.Events(c) {
			e.ESL.Broadcast(ev.Headers)
		}
	}
	e.WaitFor(2*time.Minute, "calls", func() bool { return e.Count(`SELECT count(*) FROM calls`) == 30 })
	e.WaitFor(time.Minute, "slots", func() bool {
		return e.Count(`SELECT COALESCE(sum((counters->>'calls')::numeric),0)::bigint FROM kpi_slots WHERE slot_len=300 AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group='*'`) == 30
	})
	cnt := func(class string) int64 {
		return e.Count(`SELECT COALESCE(sum((counters->>'calls')::numeric),0)::bigint FROM kpi_slots WHERE slot_len=300 AND in_gateway='*'
			AND out_gateway='*' AND call_type='*' AND destination_group='*' AND traffic_class=$1`, class)
	}
	// minutes 10..19 even -> 5 in run; other evens 10 excluded; 15 production.
	if cnt("production") != 15 || cnt("test_run") != 5 || cnt("test_excluded") != 10 {
		t.Fatalf("production %d test_run %d excluded %d", cnt("production"), cnt("test_run"), cnt("test_excluded"))
	}
}
