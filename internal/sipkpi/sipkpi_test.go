package sipkpi

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func newTestCollector() (*Collector, *prometheus.Registry) {
	reg := prometheus.NewRegistry()
	c := New(Config{PBXAddrs: []netip.Addr{pbxAddr.Addr()},
		Peers: []Peer{{Name: "carrier1", Prefix: netip.MustParsePrefix("203.0.113.0/24")}}}, reg)
	return c, reg
}

func TestHEP3RoundTrip(t *testing.T) {
	p := &Packet{Src: carrierAddr, Dst: pbxAddr, Transport: 17, Ts: time.Unix(1700000000, 123000).UTC(), ProtoType: 1,
		NodeName: "pbx-01", CaptureID: 2001, Payload: []byte("INVITE sip:x SIP/2.0\r\n\r\n")}
	b := EncodeHEP3(p)
	q, n, err := DecodeHEP3(b)
	if err != nil || n != len(b) {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p, q) {
		t.Fatalf("%+v != %+v", p, q)
	}
	for _, bad := range [][]byte{nil, []byte("HEP3"), []byte("HEP2\x00\x10"), append([]byte("HEP3\xff\xff"), make([]byte, 10)...)} {
		if _, _, err := DecodeHEP3(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestParseSIPNeverPanicsAndRejectsGarbage(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	base := req("INVITE", "c1@x", "z9hG4bK1", 1, false)
	for i := 0; i < 20000; i++ {
		b := append([]byte(nil), base...)
		for j := 0; j < 1+r.IntN(20); j++ {
			b[r.IntN(len(b))] = byte(r.IntN(256))
		}
		if r.IntN(3) == 0 {
			b = b[:r.IntN(len(b))]
		}
		_, _ = ParseSIP(b)
	}
	for i := 0; i < 5000; i++ {
		b := make([]byte, r.IntN(3000))
		for j := range b {
			b[j] = byte(r.IntN(256))
		}
		_, _ = ParseSIP(b)
		_, _, _ = DecodeHEP3(append([]byte("HEP3"), b...))
	}
	if _, ok := ParseSIP([]byte("\r\n\r\n")); ok {
		t.Fatal("keepalive parsed as SIP")
	}
	if _, ok := ParseSIP([]byte("HELLO WORLD this is not sip\r\n\r\n")); ok {
		t.Fatal("garbage parsed")
	}
	m, ok := ParseSIP(req("INVITE", "c1@x", "z9hG4bK1", 7, false))
	if !ok || m.Method != "INVITE" || m.CSeqNum != 7 || m.Branch != "z9hG4bK1" || m.ToTag || m.CallID != "c1@x" {
		t.Fatalf("%+v", m)
	}
}

// sip-kpi never keeps credential headers: the parsed message has no field
// that could hold them, and the collector's state after processing REGISTER
// with Authorization contains no trace of the secret.
func TestNeverRetainsCredentials(t *testing.T) {
	secret := "Digest username=\"1001\", realm=\"pbx\", nonce=\"abc\", response=\"SECRETRESPONSE0123\""
	c, reg := newTestCollector()
	now := time.Now()
	c.Ingest(pkt(phoneAddr, pbxAddr, now, req("REGISTER", "r1@x", "z9hG4bKr1", 2, false, "Authorization: "+secret)))
	c.Ingest(pkt(phoneAddr, pbxAddr, now, req("INVITE", "i1@x", "z9hG4bKi1", 1, false, "Proxy-Authorization: "+secret)))
	m, _ := ParseSIP(req("REGISTER", "r1@x", "z9hG4bKr1", 2, false, "Authorization: "+secret))
	v := reflect.ValueOf(*m)
	for i := 0; i < v.NumField(); i++ {
		if s, ok := v.Field(i).Interface().(string); ok && strings.Contains(s, "SECRET") {
			t.Fatalf("field %s holds credential", v.Type().Field(i).Name)
		}
	}
	// Inspect collector state (transaction keys, sources) and metrics output.
	c.mu.Lock()
	for k := range c.txs {
		if strings.Contains(k.callID+k.branch+k.method, "SECRET") {
			t.Fatal("credential in transaction table")
		}
	}
	c.mu.Unlock()
	mfs, _ := reg.Gather()
	var buf bytes.Buffer
	for _, mf := range mfs {
		buf.WriteString(mf.String())
	}
	if strings.Contains(buf.String(), "SECRET") || strings.Contains(buf.String(), "Digest") {
		t.Fatal("credential in metrics")
	}
	for _, e := range c.Flush(now) {
		if strings.Contains(e.Category, "SECRET") {
			t.Fatal("credential in Top-N")
		}
	}
}

func TestTransactionKPIs(t *testing.T) {
	c, _ := newTestCollector()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return t0.Add(time.Hour) }
	in := func(d time.Duration, b []byte) { c.Ingest(pkt(carrierAddr, pbxAddr, t0.Add(d), b)) }
	out := func(d time.Duration, b []byte) { c.Ingest(pkt(pbxAddr, carrierAddr, t0.Add(d), b)) }
	// Inbound call: INVITE, retransmitted INVITE, 100 after 20ms, 180 after 300ms, 200, dup 200, ACK, BYE, 200.
	in(0, req("INVITE", "call1", "b1", 1, false))
	in(500*time.Millisecond, req("INVITE", "call1", "b1", 1, false))
	out(20*time.Millisecond, resp(100, "INVITE", "call1", "b1", 1, false))
	out(300*time.Millisecond, resp(180, "INVITE", "call1", "b1", 1, true))
	out(2*time.Second, resp(200, "INVITE", "call1", "b1", 1, true))
	out(2500*time.Millisecond, resp(200, "INVITE", "call1", "b1", 1, true))
	in(2040*time.Millisecond, req("ACK", "call1", "b2", 1, true))
	out(10*time.Second, req("BYE", "call1", "b3", 2, true))
	in(10*time.Second+80*time.Millisecond, resp(200, "BYE", "call1", "b3", 2, true))
	// OPTIONS ping to carrier, 35 ms RTT.
	out(time.Second, req("OPTIONS", "opt1", "bo", 1, false))
	in(time.Second+35*time.Millisecond, resp(200, "OPTIONS", "opt1", "bo", 1, true))
	// Outbound INVITE that never gets a final response -> timeout after 64 s.
	out(3*time.Second, req("INVITE", "call2", "bx", 1, false))
	// 503 produced by PBX to an inbound INVITE (e.g. max sessions; no channel exists).
	in(4*time.Second, req("INVITE", "call3", "by", 1, false))
	out(4*time.Second+time.Millisecond, resp(503, "INVITE", "call3", "by", 1, true))
	// keepalive and garbage
	c.Ingest(pkt(phoneAddr, pbxAddr, t0, []byte("\r\n\r\n")))
	c.Ingest(pkt(phoneAddr, pbxAddr, t0, []byte("junk junk junk junk")))
	// Advance time past the TTL with any packet.
	in(2*time.Minute, req("OPTIONS", "opt9", "b9", 1, false))

	m := c.m
	eq := func(name string, got, want float64) {
		t.Helper()
		if got != want {
			t.Errorf("%s = %v want %v", name, got, want)
		}
	}
	eq("initial invites in", testutil.ToFloat64(m.initialInvites.WithLabelValues("carrier1", "in")), 2)
	eq("initial invites out", testutil.ToFloat64(m.initialInvites.WithLabelValues("carrier1", "out")), 1)
	eq("retrans request", testutil.ToFloat64(m.retrans.WithLabelValues("request", "INVITE", "carrier1", "in")), 1)
	eq("retrans response", testutil.ToFloat64(m.retrans.WithLabelValues("response", "INVITE", "carrier1", "in")), 1)
	eq("dup final", testutil.ToFloat64(m.dupFinal.WithLabelValues("INVITE", "carrier1", "in")), 1)
	eq("timeouts", testutil.ToFloat64(m.timeouts.WithLabelValues("INVITE", "carrier1", "out")), 1)
	eq("503 by pbx", testutil.ToFloat64(m.responses.WithLabelValues("INVITE", "503", "5xx", "pbx", "carrier1", "in")), 1)
	w := c.FlushKPI()
	eq("window retransmissions", float64(w.Retransmissions), 2)
	eq("window dup final", float64(w.DupFinal), 1)
	eq("window timeouts", float64(w.Timeouts), 1)
	if w.Messages < 10 || c.FlushKPI().Messages != 0 {
		t.Errorf("window messages %d (flush must reset)", w.Messages)
	}
	eq("keepalive ignored", testutil.ToFloat64(m.ignored.WithLabelValues("keepalive")), 1)
	eq("malformed ignored", testutil.ToFloat64(m.ignored.WithLabelValues("malformed")), 1)
	if n := testutil.CollectAndCount(m.optionsRTT); n != 1 {
		t.Fatalf("options rtt series %d", n)
	}
	h := m.delay.WithLabelValues("trying", "carrier1", "in").(prometheus.Histogram)
	if testutil.CollectAndCount(h) != 1 {
		t.Fatal("trying histogram")
	}
	// Exact values via a helper histogram read.
	checkHist(t, m.delay, map[string]float64{"trying": 20, "srd": 300, "ack": 40, "bye": 80})
	checkRTT(t, m.optionsRTT, 35)
}

func checkHist(t *testing.T, h *prometheus.HistogramVec, want map[string]float64) {
	t.Helper()
	for kind, v := range want {
		dir := "in"
		if kind == "bye" {
			dir = "out"
		}
		obs := h.WithLabelValues(kind, "carrier1", dir).(prometheus.Metric)
		var d dtoMetric
		_ = obs.Write(&d.Metric)
		if d.GetHistogram().GetSampleCount() != 1 || abs(d.GetHistogram().GetSampleSum()-v) > 0.001 {
			t.Errorf("%s: count %d sum %v want %v", kind, d.GetHistogram().GetSampleCount(), d.GetHistogram().GetSampleSum(), v)
		}
	}
}

func checkRTT(t *testing.T, h *prometheus.HistogramVec, want float64) {
	var d dtoMetric
	_ = h.WithLabelValues("carrier1").(prometheus.Metric).Write(&d.Metric)
	if abs(d.GetHistogram().GetSampleSum()-want) > 0.001 {
		t.Errorf("options rtt %v", d.GetHistogram().GetSampleSum())
	}
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

func TestTopNSources(t *testing.T) {
	c, _ := newTestCollector()
	now := time.Now()
	// Scanner: 50 REGISTER attempts answered 401 by PBX, 10 OPTIONS, 5 INVITEs from unknown source.
	for i := 0; i < 50; i++ {
		c.Ingest(pkt(scanner, pbxAddr, now, req("REGISTER", "s"+itoa(i), "bs"+itoa(i), 1, false)))
		c.Ingest(pkt(pbxAddr, scanner, now, resp(401, "REGISTER", "s"+itoa(i), "bs"+itoa(i), 1, true)))
	}
	for i := 0; i < 10; i++ {
		c.Ingest(pkt(scanner, pbxAddr, now, req("OPTIONS", "o"+itoa(i), "bo"+itoa(i), 1, false)))
	}
	for i := 0; i < 5; i++ {
		c.Ingest(pkt(scanner, pbxAddr, now, req("INVITE", "x"+itoa(i), "bx"+itoa(i), 1, false)))
	}
	// Registered phone: REGISTER 200 -> its INVITEs are not "unknown source".
	c.Ingest(pkt(phoneAddr, pbxAddr, now, req("REGISTER", "pr", "bpr", 1, false)))
	c.Ingest(pkt(pbxAddr, phoneAddr, now, resp(200, "REGISTER", "pr", "bpr", 1, true)))
	c.Ingest(pkt(phoneAddr, pbxAddr, now, req("INVITE", "pi", "bpi", 1, false)))
	got := map[string]int64{}
	for _, e := range c.Flush(now) {
		got[e.Category+"|"+e.Source.String()] = e.Count
	}
	want := map[string]int64{
		"resp_401|100.64.0.66": 50, "discarded_method:REGISTER|100.64.0.66": 50, "discarded_method:OPTIONS|100.64.0.66": 10,
		"unknown_invite|100.64.0.66": 5, "discarded_method:REGISTER|198.51.100.50": 1,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	if len(c.Flush(now)) != 0 {
		t.Fatal("window not reset")
	}
}

func TestBoundedMemory(t *testing.T) {
	reg := prometheus.NewRegistry()
	c := New(Config{PBXAddrs: []netip.Addr{pbxAddr.Addr()}, MaxTransactions: 1000, MaxSources: 100}, reg)
	now := time.Now()
	for i := 0; i < 20000; i++ {
		src := netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}), 5060)
		c.Ingest(pkt(src, pbxAddr, now, req("INVITE", "flood"+itoa(i), "b"+itoa(i), 1, false)))
	}
	tx, src := c.Sizes()
	if tx > 1000 || src > 100 {
		t.Fatalf("tables %d %d", tx, src)
	}
	if testutil.ToFloat64(c.m.dropped.WithLabelValues("transaction_table_full")) == 0 {
		t.Fatal("drops not counted")
	}
}

func TestDiscardListDefault(t *testing.T) {
	c := New(Config{}, nil)
	if !reflect.DeepEqual(c.cfg.DiscardMethods, []string{"OPTIONS", "REGISTER", "SUBSCRIBE", "NOTIFY"}) {
		t.Fatal(c.cfg.DiscardMethods)
	}
}

func itoa(i int) string { return strings.TrimSpace(strings.Repeat(" ", 0) + fmtInt(i)) }

func fmtInt(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

func TestRTCPReportsCountedPerWindow(t *testing.T) {
	c, _ := newTestCollector()
	body := func(typ int, frac, jit int) []byte {
		return []byte(fmt.Sprintf(`{"type":%d,"report_blocks":[{"fraction_lost":%d,"ia_jitter":%d}]}`, typ, frac, jit))
	}
	rt := func(b []byte) *Packet {
		p := pkt(carrierAddr, pbxAddr, time.Now(), b)
		p.ProtoType = 5
		return p
	}
	c.Ingest(rt(body(201, 0, 4)))
	c.Ingest(rt(body(200, 64, 40))) // 64/256 = 25 %
	c.Ingest(rt(body(202, 0, 0)))   // SDES: not a report
	c.Ingest(rt([]byte("not json")))
	w := c.FlushKPI()
	if w.RTCPReports != 2 || w.RTCPLossSum != 0.25 || w.RTCPLossMax != 0.25 || w.RTCPJitterSum != 44 || w.RTCPJitterMax != 40 {
		t.Fatalf("window %+v", w)
	}
	if got := testutil.ToFloat64(c.m.ignored.WithLabelValues("rtcp_unparsed")); got != 2 {
		t.Fatalf("rtcp_unparsed %v", got)
	}
	if got := testutil.ToFloat64(c.m.ignored.WithLabelValues("not_sip")); got != 0 {
		t.Fatalf("RTCP counted as not_sip: %v", got)
	}
}

func TestKeepaliveRetransmissionsStayOutOfWindowTotals(t *testing.T) {
	c, _ := newTestCollector()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return t0 }
	for i := 0; i < 5; i++ { // unanswered OPTIONS ping, retransmitted
		c.Ingest(pkt(pbxAddr, carrierAddr, t0.Add(time.Duration(i)*time.Second), req("OPTIONS", "ping", "bp", 1, false)))
	}
	if w := c.FlushKPI(); w.Messages != 0 || w.Retransmissions != 0 {
		t.Fatalf("OPTIONS leaked into window totals: %+v", w)
	}
	if got := testutil.ToFloat64(c.m.retrans.WithLabelValues("request", "OPTIONS", "carrier1", "out")); got != 4 {
		t.Fatalf("Prometheus must still count OPTIONS retransmissions: %v", got)
	}
}

func TestRTTFromRTCPEcho(t *testing.T) {
	c, _ := newTestCollector()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rt := func(src, dst netip.AddrPort, at time.Duration, body string) {
		p := pkt(src, dst, t0.Add(at), []byte(body))
		p.ProtoType, p.CorrID = 5, "call-1"
		dec, _, err := DecodeHEP3(EncodeHEP3(p))
		if err != nil || dec.CorrID != "call-1" {
			t.Fatalf("correlation id round trip: %v %+v", err, dec)
		}
		c.Ingest(dec)
	}
	// FreeSWITCH SR, NTP 0x0001_0002 . 0x0003_0000 -> LSR 0x00020003.
	rt(pbxAddr, carrierAddr, 0, `{"type":200,"ssrc":7,"sender_information":{"ntp_timestamp_sec":65538,"ntp_timestamp_usec":196608}}`)
	// Far end echoes it 2.040 s later after holding it 2 s (131072/65536): RTT 40 ms.
	rt(carrierAddr, pbxAddr, 2040*time.Millisecond, `{"type":201,"ssrc":9,"report_blocks":[{"source_ssrc":7,"lsr":131075,"dlsr":131072}]}`)
	// Unknown LSR and impossible (negative) RTT give no sample.
	rt(carrierAddr, pbxAddr, 3*time.Second, `{"type":201,"ssrc":9,"report_blocks":[{"source_ssrc":7,"lsr":5,"dlsr":1}]}`)
	rt(carrierAddr, pbxAddr, time.Second, `{"type":201,"ssrc":9,"report_blocks":[{"source_ssrc":7,"lsr":131075,"dlsr":131072}]}`)
	a := c.FlushRTT(t0.Add(4 * time.Second))["call-1"]
	if a == nil || a.N != 1 || a.SumMs < 39.9 || a.SumMs > 40.1 {
		t.Fatalf("rtt %+v", a)
	}
	if len(c.FlushRTT(t0.Add(5*time.Minute))) != 0 || len(c.sr) != 0 {
		t.Fatal("flush must reset samples and expire sender reports")
	}
}
