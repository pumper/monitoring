package kpi

import (
	"math"
	"os"
	"testing"
	"time"
)

func near(t *testing.T, name string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Errorf("%s = %.4f, want %.4f ±%.4f", name, got, want, tol)
	}
}

// E-model arithmetic with hand-computed values.
func TestEModel(t *testing.T) {
	g711 := Codec{Ie: 0, Bpl: 25.1}
	// No loss, no delay: R = 93.2, MOS = 1 + 0.035*93.2 + 93.2*33.2*6.8*7e-6
	near(t, "R0", RFactor(g711, 0, 1, 0), 93.2, 1e-9)
	want := 1 + 0.035*93.2 + 93.2*(93.2-60)*(100-93.2)*7e-6
	near(t, "MOS0", MOS(93.2), want, 1e-9)
	near(t, "MOS0 value", MOS(93.2), 4.4092, 1e-3)
	// 2% random loss: Ie,eff = 95*2/(2+25.1) = 7.0111
	near(t, "IeEff 2%", IeEff(g711, 2, 1), 95*2/27.1, 1e-9)
	near(t, "R 2%", RFactor(g711, 2, 1, 0), 93.2-95*2/27.1, 1e-9)
	// Bursty loss: BurstR=2 -> 95*2/(1+25.1)
	near(t, "IeEff burst", IeEff(g711, 2, 2), 95*2/26.1, 1e-9)
	// Delay 200 ms: Id = 0.024*200 + 0.11*(200-177.3) = 4.8 + 2.497
	near(t, "Id 200", Id(200), 4.8+0.11*22.7, 1e-9)
	near(t, "Id 100", Id(100), 2.4, 1e-9)
	// Bounds
	if MOS(-5) != 1 || MOS(120) != 4.5 {
		t.Fatal("MOS bounds")
	}
	// Monotonic in loss
	prev := 5.0
	for loss := 0.0; loss <= 20; loss += 0.5 {
		m := MOS(RFactor(g711, loss, 1, 0))
		if m > prev {
			t.Fatalf("MOS not monotonic at %v", loss)
		}
		prev = m
	}
}

func TestHistQuantileAndMerge(t *testing.T) {
	b := DelayBucketsMs
	h := NewHist(b)
	for i := 1; i <= 100; i++ {
		h.Observe(b, float64(i)) // 1..100 ms
	}
	if *h.Min != 1 || *h.Max != 100 || h.N != 100 {
		t.Fatal("min/max/n")
	}
	p50 := *h.Quantile(b, 0.5)
	if p50 < 20 || p50 > 50 {
		t.Fatalf("p50 %v", p50) // bucket (20,50]
	}
	p99 := *h.Quantile(b, 0.99)
	if p99 < 50 || p99 > 100 {
		t.Fatalf("p99 %v", p99)
	}
	h2 := NewHist(b)
	h2.Observe(b, 5000)
	h.Merge(h2)
	if h.N != 101 || *h.Max != 5000 {
		t.Fatal("merge")
	}
	if NewHist(b).Quantile(b, .5) != nil {
		t.Fatal("empty quantile must be nil")
	}
}

func TestSlotSplitting(t *testing.T) {
	cfg := DefaultConfig()
	ag := NewAggregator(cfg, 300)
	t0 := time.Date(2026, 1, 1, 10, 3, 0, 0, time.UTC) // 10:03
	a := &Leg{LegID: "a", CallID: "a", Role: "a_leg", Direction: "inbound", InboundGateway: "gwIn", Profile: "external",
		Created: t0, Answered: t0.Add(2 * time.Second), Hangup: t0.Add(10 * time.Minute), HangupComplete: t0.Add(10 * time.Minute)}
	b := &Leg{LegID: "b", CallID: "a", Role: "b_leg", ParentLegID: "a", Direction: "outbound", Gateway: "gwOut",
		Created: t0.Add(100 * time.Millisecond), Answered: t0.Add(2 * time.Second), Hangup: t0.Add(10 * time.Minute), HangupComplete: t0.Add(10 * time.Minute)}
	c := BuildCall(cfg, []*Leg{a, b})
	ag.Add(c, "production")
	// in-occupancy 10:03:00-10:13:00 -> slots 10:00 (120 s), 10:05 (300), 10:10 (180)
	want := map[int]float64{0: 120, 5: 300, 10: 180}
	var total float64
	for k, s := range ag.Slots {
		if k.InGateway != "*" || k.OutGateway != "*" || k.CallType != "*" || k.DestGroup != "*" {
			continue
		}
		v := s.C["occ_in_s"]
		total += v
		near(t, k.Start.Format("15:04"), v, want[k.Start.Minute()], 1e-6)
	}
	near(t, "total occupancy", total, 600, 1e-6)
	// counters only in the start slot
	for k, s := range ag.Slots {
		if k.InGateway == "*" && k.OutGateway == "*" && k.CallType == "*" && k.DestGroup == "*" {
			if k.Start.Minute() == 0 && s.C["bids"] != 1 || k.Start.Minute() != 0 && s.C["bids"] != 0 {
				t.Fatalf("bids in %v: %v", k.Start, s.C["bids"])
			}
		}
	}
	// Roll-up to 1 h keeps total occupancy and the peak CPS.
	r := Rollup(ag.Slots, 3600)
	for k, s := range r {
		if k.InGateway == "*" && k.OutGateway == "*" && k.CallType == "*" && k.DestGroup == "*" {
			near(t, "hourly occupancy", s.C["occ_in_s"], 600, 1e-6)
			d := s.Derive()
			near(t, "hourly Erlang in", *d.ErlangIn, 600.0/3600, 1e-9)
			near(t, "hourly peak CPS", *d.CPSInPeak, 1, 0)
		}
	}
}

func TestFormulas(t *testing.T) {
	s := NewSlot(Key{Len: 300})
	s.C = map[string]float64{"bids": 100, "bids_answered": 60, "seizures": 80, "seizures_answered": 50,
		"invites": 80, "invites_3xx": 0, "invites_200": 50, "invites_seer": 70, "invites_isa": 4, "ner_effective": 72,
		"eligible": 100, "forwarded": 95, "blocked": 5, "aht_count": 50, "aht_sum_ms": 50 * 30000}
	d := s.Derive()
	near(t, "ABR", *d.ABR, 60, 1e-9)
	near(t, "ASR", *d.ASR, 62.5, 1e-9)
	near(t, "SER", *d.SER, 62.5, 1e-9)
	near(t, "SEER", *d.SEER, 87.5, 1e-9)
	near(t, "ISA", *d.ISA, 5, 1e-9)
	near(t, "NER", *d.NER, 90, 1e-9)
	near(t, "Blocking", *d.BlockingPct, 5, 1e-9)
	near(t, "FR", *d.ForwardingRatio, .95, 1e-9)
	near(t, "AHT", *d.AHTms, 30000, 1e-9)
	near(t, "CPS in avg", *d.CPSInAvg, 100.0/300, 1e-9)
	empty := NewSlot(Key{Len: 300}).Derive()
	if empty.ASR != nil || empty.ABR != nil || empty.SER != nil {
		t.Fatal("ratio with zero denominator must be nil")
	}
}

func TestCallClassification(t *testing.T) {
	cfg := DefaultConfig()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// Busy on outbound trunk.
	a := &Leg{LegID: "a", CallID: "a", Role: "a_leg", Direction: "inbound", Profile: "internal", Created: t0,
		Hangup: t0.Add(3 * time.Second), HangupComplete: t0.Add(3 * time.Second), HangupCause: "USER_BUSY", SIPHangupDisposition: "send_refuse"}
	b := &Leg{LegID: "b", CallID: "a", Role: "b_leg", ParentLegID: "a", Gateway: "gw1", Created: t0.Add(20 * time.Millisecond),
		Progress: t0.Add(520 * time.Millisecond), Hangup: t0.Add(3 * time.Second), HangupComplete: t0.Add(3 * time.Second),
		HangupCause: "USER_BUSY", SIPInviteFailureStatus: 486, SIPHangupDisposition: "recv_refuse"}
	c := BuildCall(cfg, []*Leg{b, a})
	if c.Type != "outbound" || !c.IsSeizure || c.IsBid || c.FinalSIP != 486 || c.Producer != "outbound_trunk" ||
		c.NERCat != "user_busy" || c.ReleaseParty != "callee" || *c.DCreate != 20 || *c.SRD != 500 || c.Answered {
		t.Fatalf("%+v", c)
	}
	// A-leg only, routing failure -> blocked.
	a2 := &Leg{LegID: "x", CallID: "x", Role: "a_leg", Direction: "inbound", InboundGateway: "gwIn", Created: t0,
		Hangup: t0.Add(time.Second), HangupComplete: t0.Add(time.Second), HangupCause: "NO_ROUTE_DESTINATION"}
	c2 := BuildCall(cfg, []*Leg{a2})
	if !c2.Blocked || c2.BlockReason != "routing_failure" || c2.FinalSIP != 404 || c2.Producer != "pbx" || c2.Type != "inbound" {
		t.Fatalf("%+v", c2)
	}
	// Caller cancel before answer: not blocked when no B-leg (not eligible), 487 by pbx on B side.
	a3 := &Leg{LegID: "y", CallID: "y", Role: "a_leg", Direction: "inbound", Created: t0, Hangup: t0.Add(time.Second),
		HangupComplete: t0.Add(time.Second), HangupCause: "ORIGINATOR_CANCEL", SIPHangupDisposition: "recv_cancel"}
	c3 := BuildCall(cfg, []*Leg{a3})
	if c3.Blocked || c3.Eligible || c3.FinalSIP != 487 {
		t.Fatalf("%+v", c3)
	}
}

func TestMediaAndBypass(t *testing.T) {
	cfg := DefaultConfig()
	t0 := time.Now()
	yes := true
	a := &Leg{LegID: "a", CallID: "a", Role: "a_leg", Direction: "inbound", Created: t0, Answered: t0, Hangup: t0.Add(time.Minute),
		HangupComplete: t0.Add(time.Minute), MediaBypassed: &yes}
	b := &Leg{LegID: "b", CallID: "a", Role: "b_leg", ParentLegID: "a", Gateway: "g", Created: t0, Answered: t0,
		Hangup: t0.Add(time.Minute), HangupComplete: t0.Add(time.Minute)}
	c := BuildCall(cfg, []*Leg{a, b})
	if c.Media != nil || c.MediaBypassed == nil || !*c.MediaBypassed {
		t.Fatal("bypassed call must have no media stats")
	}
	a.MediaBypassed = nil
	a.ReadCodec, b.ReadCodec = "PCMA", "PCMA"
	a.RTP = map[string]float64{"rtp_in_media_packet_count": 2940, "rtp_in_flaw_total": 60, "rtp_out_media_packet_count": 2990}
	b.RTP = map[string]float64{"rtp_in_media_packet_count": 3000, "rtp_in_flaw_total": 0, "rtp_out_media_packet_count": 2900}
	c = BuildCall(cfg, []*Leg{a, b})
	if c.Media == nil {
		t.Fatal("no media")
	}
	near(t, "A loss", c.Media.A.LossPct, 2, 1e-9)
	near(t, "A->B sysloss", *c.Media.SysLossAtoBPct, 100*(2940-2900)/2940.0, 1e-9)
	near(t, "B->A sysloss", *c.Media.SysLossBtoAPct, 100*(3000-2990)/3000.0, 1e-9)
	near(t, "worst MOS", *c.Media.WorstMOS, MOS(93.2-95*2/27.1), 1e-9)
	if c.Media.OneWayDelayMs != nil {
		t.Fatal("delay must be null")
	}
}

func TestJitterRMSAndSlotAggregation(t *testing.T) {
	cfg := DefaultConfig()
	t0 := time.Now().UTC().Truncate(5 * time.Minute)
	a := &Leg{LegID: "a", CallID: "a", Role: "a_leg", Direction: "inbound", Created: t0, Answered: t0,
		Hangup: t0.Add(time.Minute), HangupComplete: t0.Add(time.Minute), ReadCodec: "PCMA"}
	b := &Leg{LegID: "b", CallID: "a", Role: "b_leg", ParentLegID: "a", Gateway: "g", Created: t0, Answered: t0,
		Hangup: t0.Add(time.Minute), HangupComplete: t0.Add(time.Minute), ReadCodec: "PCMA"}
	// switch_rtp.c computes the variance of interarrival spacing in ms, so the
	// FreeSWITCH value is ms^2: 400 -> 20 ms RMS on the a leg, 900 -> 30 ms on b.
	a.RTP = map[string]float64{"rtp_in_media_packet_count": 3000, "rtp_in_jitter_max_variance": 400}
	b.RTP = map[string]float64{"rtp_in_media_packet_count": 3000, "rtp_in_jitter_max_variance": 900}
	c := BuildCall(cfg, []*Leg{a, b})
	if c.Media == nil || c.Media.A.JitterRMSMs == nil || c.Media.B.JitterRMSMs == nil {
		t.Fatal("no jitter on the legs")
	}
	near(t, "A rms", *c.Media.A.JitterRMSMs, 20, 1e-9)
	near(t, "B rms", *c.Media.B.JitterRMSMs, 30, 1e-9)
	near(t, "worst", *WorstJitter(c.Media), 30, 1e-9)

	s := NewSlot(Key{Start: t0, Len: 300, TrafficClass: "production"})
	s.AddCall(c)
	if s.H["jitter_ms"] == nil || s.H["jitter_ms"].N != 1 {
		t.Fatal("jitter must be observed once per call")
	}
	near(t, "mean counter", *s.Derive().JitterMeanMs, 30, 1e-9)
	// One observation lands in the bucket above 30 ms, so P95 is bounded, not exact.
	if p := s.Derive().P95["jitter_ms"]; p == nil || *p < 20 || *p > 50 {
		t.Fatalf("P95 jitter = %v, want the bucket containing 30 ms", p)
	}
	// A leg with zero variance is real data (0 ms), not missing data.
	b.RTP["rtp_in_jitter_max_variance"] = 0
	c = BuildCall(cfg, []*Leg{a, b})
	s2 := NewSlot(Key{Start: t0, Len: 300, TrafficClass: "production"})
	s2.AddCall(c)
	near(t, "zero-variance leg", *s2.Derive().JitterMeanMs, 20, 1e-9)
	// Bypassed calls report nothing: no observation, no mean.
	c.Media, c.MediaBypassed = nil, nil
	s3 := NewSlot(Key{Start: t0, Len: 300, TrafficClass: "production"})
	s3.AddCall(c)
	if s3.H["jitter_ms"] != nil || s3.Derive().JitterMeanMs != nil {
		t.Fatal("a call without media must not produce jitter")
	}
}

func TestConfigFileLoads(t *testing.T) {
	c, err := LoadConfig("../../config/kpi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if c.NERCategory(486) != "user_busy" || c.SIPForCause("USER_BUSY") != 486 || c.DestinationGroup("0912") != "" {
		t.Fatal("config")
	}
	f := t.TempDir() + "/p.csv"
	os.WriteFile(f, []byte("# prefix,group\n09,mobile\n0912,mobile-mci\n021,tehran\n"), 0o644)
	c2, err := ParseConfig([]byte("destination_groups:\n  file: " + f + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c2.DestinationGroup("09121234") != "mobile-mci" || c2.DestinationGroup("0935") != "mobile" || c2.DestinationGroup("044") != "other" {
		t.Fatal("longest prefix")
	}
	if _, err := ParseConfig([]byte("ner:\n  answer: [200]\n  user_busy: [200]\n")); err == nil {
		t.Fatal("duplicate code accepted")
	}
	if _, err := ParseConfig([]byte("slots:\n  rollups: [700]\n")); err == nil {
		t.Fatal("bad rollup accepted")
	}
}

func TestTrafficClass(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	runs := []TestRun{{ID: 7, Start: t0, End: t0.Add(time.Hour)}}
	if c, _ := TrafficClass(&Call{Test: false, Start: t0}, runs); c != "production" {
		t.Fatal(c)
	}
	if c, id := TrafficClass(&Call{Test: true, Start: t0.Add(time.Minute)}, runs); c != "test_run" || id != 7 {
		t.Fatal(c)
	}
	if c, _ := TrafficClass(&Call{Test: true, Start: t0.Add(2 * time.Hour)}, runs); c != "test_excluded" {
		t.Fatal(c)
	}
}

// media.mos_threshold from the config drives the mos_below_threshold counter.
func TestMOSThresholdFromConfig(t *testing.T) {
	mos := 3.8
	c := &Call{Start: time.Unix(0, 0).UTC(), Media: &CallMedia{WorstMOS: &mos}}
	for th, want := range map[float64]float64{0: 0, 3.5: 0, 4.0: 1} {
		s := NewSlot(Key{Start: c.Start, Len: 300})
		s.MOSThreshold = th
		s.AddCall(c)
		if s.C["mos_below_threshold"] != want {
			t.Errorf("threshold %v: below %v want %v", th, s.C["mos_below_threshold"], want)
		}
	}
}

// The shipped config/kpi.yaml and the code defaults agree on cause_to_sip,
// so a deployment without the file classifies exactly like one with it.
func TestCauseToSIPDefaultsMatchShippedConfig(t *testing.T) {
	f, err := LoadConfig("../../config/kpi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	d := DefaultConfig()
	for k, v := range f.CauseToSIP {
		if d.CauseToSIP[k] != v {
			t.Errorf("%s: kpi.yaml %d, default %d", k, v, d.CauseToSIP[k])
		}
	}
	for k, v := range d.CauseToSIP {
		if f.CauseToSIP[k] != v {
			t.Errorf("%s: default %d, kpi.yaml %d", k, v, f.CauseToSIP[k])
		}
	}
}

func TestUnknownCodecIsNotScoredAsG711(t *testing.T) {
	cfg := DefaultConfig()
	leg := func(codec string) *Leg {
		return &Leg{ReadCodec: codec, RTP: map[string]float64{
			"rtp_in_media_packet_count": 1000, "rtp_in_skip_packet_count": 50}}
	}
	if m := legMedia(cfg, leg("G729")); m == nil || m.Rated || m.MOS != 0 {
		t.Fatalf("G729 without parameters must be unrated: %+v", m)
	}
	ie, bpl := 10.0, 20.0
	cfg.Media.Codecs = map[string]CodecParams{"G729": {Ie: &ie, Bpl: &bpl}}
	m := legMedia(cfg, leg("G729"))
	pcma := legMedia(cfg, leg("PCMA"))
	if m == nil || !m.Rated || !pcma.Rated || m.MOS >= pcma.MOS {
		t.Fatalf("configured codec must be rated and worse than G.711 at the same loss: %+v vs %+v", m, pcma)
	}
}
