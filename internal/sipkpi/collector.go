package sipkpi

import (
	"net/netip"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Peer is a configured trunk peer (gateway) address range.
type Peer struct {
	Name   string
	Prefix netip.Prefix
}

// Config of the collector.
type Config struct {
	PBXAddrs        []netip.Addr // FreeSWITCH addresses (all profiles)
	Peers           []Peer       // trunk peers (carriers, BYO PBX trunks)
	MaxTransactions int          // default 200000
	TxTTL           time.Duration
	MaxSources      int           // per-source table bound, default 100000
	SourceTTL       time.Duration // default 15m
	KnownTTL        time.Duration // registered-client memory, default 2h
	TopN            int           // default 20
	Window          time.Duration // Top-N window, default 1m
	DiscardMethods  []string      // methods HOMER does not store (counted here per source)
}

func (c *Config) defaults() {
	if c.MaxTransactions == 0 {
		c.MaxTransactions = 200000
	}
	if c.TxTTL == 0 {
		c.TxTTL = 64 * time.Second // 64*T1 = Timer B/F
	}
	if c.MaxSources == 0 {
		c.MaxSources = 100000
	}
	if c.SourceTTL == 0 {
		c.SourceTTL = 15 * time.Minute
	}
	if c.KnownTTL == 0 {
		c.KnownTTL = 2 * time.Hour
	}
	if c.TopN == 0 {
		c.TopN = 20
	}
	if c.Window == 0 {
		c.Window = time.Minute
	}
	if c.DiscardMethods == nil {
		c.DiscardMethods = []string{"OPTIONS", "REGISTER", "SUBSCRIBE", "NOTIFY"}
	}
}

type txKey struct {
	callID, branch string
	cseq           uint32
	method         string
}

type tx struct {
	start       time.Time // first request seen
	reqFrom     netip.AddrPort
	gateway     string
	direction   string // in | out | unknown (relative to PBX)
	trying      bool
	provisional bool
	final       int
	finalAt     time.Time
	responses   map[int]int // code -> count (duplicates)
	reqCount    int
}

// Collector state. Ingest is safe for concurrent use.
type Collector struct {
	cfg   Config
	mu    sync.Mutex
	txs   map[txKey]*tx
	order []txOrder // insertion order for TTL/size eviction
	// dialog-level: INVITE 2xx time per Call-ID for ACK delay; BYE start per Call-ID.
	invite2xx map[string]time.Time
	srcs      map[netip.Addr]*srcStat
	known     map[netip.Addr]time.Time // IPs with a successful REGISTER
	disc      map[string]bool
	m         *metrics
	now       func() time.Time
	window    *windowAgg
	kpi       KPIWindow           // totals for sip_kpi_windows (see kpiwindow.go)
	sr        map[srKey]time.Time // FreeSWITCH sender reports awaiting their echo (rtt.go)
	rtt       map[string]*RTTAgg  // per SIP Call-ID, current window
}

type txOrder struct {
	k  txKey
	at time.Time
}

type srcStat struct {
	last   time.Time
	counts map[string]int64 // category -> count in current window
}

// New builds a collector and registers metrics.
func New(cfg Config, reg prometheus.Registerer) *Collector {
	cfg.defaults()
	c := &Collector{cfg: cfg, txs: map[txKey]*tx{}, invite2xx: map[string]time.Time{}, srcs: map[netip.Addr]*srcStat{},
		sr: map[srKey]time.Time{}, rtt: map[string]*RTTAgg{},
		known: map[netip.Addr]time.Time{}, disc: map[string]bool{}, m: newMetrics(reg), now: time.Now, window: newWindow()}
	for _, d := range cfg.DiscardMethods {
		c.disc[d] = true
	}
	return c
}

func (c *Collector) isPBX(a netip.Addr) bool {
	for _, p := range c.cfg.PBXAddrs {
		if p == a {
			return true
		}
	}
	return false
}

func (c *Collector) peer(a netip.Addr) string {
	for _, p := range c.cfg.Peers {
		if p.Prefix.Contains(a) {
			return p.Name
		}
	}
	return ""
}

// classify returns gateway name, direction relative to the PBX, and whether
// the far end is a known trunk.
func (c *Collector) classify(src, dst netip.Addr) (gw, dir string) {
	switch {
	case c.isPBX(dst):
		gw = c.peer(src)
		dir = "in"
	case c.isPBX(src):
		gw = c.peer(dst)
		dir = "out"
	default:
		dir = "unknown"
	}
	if gw == "" {
		gw = "none" // extension / unknown peer
	}
	return
}

// producer of a response: pbx when sent from a PBX address, trunk when sent
// from a configured trunk peer, else unknown.
func (c *Collector) producer(src netip.Addr) string {
	if c.isPBX(src) {
		return "pbx"
	}
	if c.peer(src) != "" {
		return "trunk"
	}
	return "unknown"
}

// Ingest processes one HEP packet.
func (c *Collector) Ingest(p *Packet) {
	if p.ProtoType == 5 {
		c.ingestRTCP(p)
		return
	}
	if p.ProtoType != 1 {
		c.m.ignored.WithLabelValues("not_sip").Inc()
		return
	}
	if keepalive(p.Payload) {
		c.m.ignored.WithLabelValues("keepalive").Inc()
		return
	}
	m, ok := ParseSIP(p.Payload)
	if !ok {
		c.m.ignored.WithLabelValues("malformed").Inc()
		return
	}
	now := p.Ts
	if now.IsZero() || now.After(c.now().Add(time.Minute)) {
		now = c.now()
	}
	gw, dir := c.classify(p.Src.Addr(), p.Dst.Addr())
	proto := "udp"
	if p.Transport == 6 {
		proto = "tcp"
	}
	meth := MethodLabel(m.Method)
	c.m.messages.WithLabelValues(meth, kind(m), dir, gw, proto).Inc()

	c.mu.Lock()
	defer c.mu.Unlock()
	if callMethod(meth) {
		c.kpi.Messages++
	}
	c.evict(now)
	src := p.Src.Addr()
	if m.IsRequest {
		c.request(m, p, now, gw, dir, meth, src)
	} else {
		c.response(m, p, now, gw, dir, meth, src)
	}
}

func kind(m *Msg) string {
	if m.IsRequest {
		return "request"
	}
	return "response"
}

func (c *Collector) request(m *Msg, p *Packet, now time.Time, gw, dir, meth string, src netip.Addr) {
	if c.disc[m.Method] && !c.isPBX(src) {
		c.srcCount(src, now, "discarded_method:"+m.Method)
	}
	if m.Method == "ACK" {
		if t, ok := c.invite2xx[m.CallID]; ok {
			c.m.delay.WithLabelValues("ack", gw, dir).Observe(now.Sub(t).Seconds() * 1000)
			delete(c.invite2xx, m.CallID)
		}
		return // ACK is not a transaction of its own
	}
	k := txKey{m.CallID, m.Branch, m.CSeqNum, m.Method}
	t := c.txs[k]
	if t != nil {
		t.reqCount++
		c.m.retrans.WithLabelValues("request", meth, gw, dir).Inc()
		if callMethod(meth) {
			c.kpi.Retransmissions++
		}
		return
	}
	if len(c.txs) >= c.cfg.MaxTransactions {
		c.m.dropped.WithLabelValues("transaction_table_full").Inc()
		return
	}
	t = &tx{start: now, reqFrom: p.Src, gateway: gw, direction: dir, responses: map[int]int{}, reqCount: 1}
	c.txs[k] = t
	c.order = append(c.order, txOrder{k, now})
	if m.Method == "INVITE" && !m.ToTag {
		c.m.initialInvites.WithLabelValues(gw, dir).Inc()
		if !c.isPBX(src) && c.peer(src) == "" && !c.isKnown(src, now) {
			c.srcCount(src, now, "unknown_invite")
			c.m.unknownInvites.Inc()
		}
	}
}

func (c *Collector) response(m *Msg, p *Packet, now time.Time, gw, dir, meth string, src netip.Addr) {
	prod := c.producer(src)
	// Label the response with the direction of its REQUEST: a response sent
	// by the PBX to an inbound INVITE is direction "in".
	switch dir {
	case "in":
		dir = "out"
	case "out":
		dir = "in"
	}
	c.m.responses.WithLabelValues(meth, strconv.Itoa(m.Code), codeClass(m.Code), prod, gw, dir).Inc()
	if (m.Code == 401 || m.Code == 403 || m.Code == 407) && c.isPBX(src) {
		// challenge/forbid sent BY the PBX to a client: count per client IP
		c.srcCount(p.Dst.Addr(), now, "resp_"+strconv.Itoa(m.Code))
	}
	if m.Method == "REGISTER" && m.Code >= 200 && m.Code < 300 && c.isPBX(src) {
		c.known[p.Dst.Addr()] = now
	}
	if m.Method == "INVITE" && m.Code >= 200 && m.Code < 300 {
		if _, ok := c.invite2xx[m.CallID]; !ok && len(c.invite2xx) < c.cfg.MaxTransactions {
			c.invite2xx[m.CallID] = now
		}
	}
	k := txKey{m.CallID, m.Branch, m.CSeqNum, m.Method}
	t := c.txs[k]
	if t == nil {
		c.m.orphanResponses.WithLabelValues(meth).Inc()
		return
	}
	gw, dir = t.gateway, t.direction // label by the request direction
	t.responses[m.Code]++
	if t.responses[m.Code] > 1 {
		c.m.retrans.WithLabelValues("response", meth, gw, dir).Inc()
		if callMethod(meth) {
			c.kpi.Retransmissions++
		}
		if m.Code >= 200 {
			if callMethod(meth) {
				c.kpi.DupFinal++
			}
			c.m.dupFinal.WithLabelValues(meth, gw, dir).Inc()
		}
		return
	}
	el := now.Sub(t.start).Seconds() * 1000
	switch {
	case m.Code == 100:
		if !t.trying && m.Method == "INVITE" {
			t.trying = true
			c.m.delay.WithLabelValues("trying", gw, dir).Observe(el)
		}
	case m.Code < 200:
		if !t.provisional && m.Method == "INVITE" {
			t.provisional = true
			c.m.delay.WithLabelValues("srd", gw, dir).Observe(el)
		}
	default:
		if t.final == 0 {
			t.final, t.finalAt = m.Code, now
			switch m.Method {
			case "BYE":
				c.m.delay.WithLabelValues("bye", gw, dir).Observe(el)
			case "OPTIONS":
				if gw != "none" {
					c.m.optionsRTT.WithLabelValues(gw).Observe(el)
				}
			case "INVITE":
				c.m.delay.WithLabelValues("invite_final", gw, dir).Observe(el)
			}
		}
	}
}

func (c *Collector) isKnown(a netip.Addr, now time.Time) bool {
	t, ok := c.known[a]
	return ok && now.Sub(t) < c.cfg.KnownTTL
}

func (c *Collector) srcCount(a netip.Addr, now time.Time, cat string) {
	s := c.srcs[a]
	if s == nil {
		if len(c.srcs) >= c.cfg.MaxSources {
			c.m.dropped.WithLabelValues("source_table_full").Inc()
			return
		}
		s = &srcStat{counts: map[string]int64{}}
		c.srcs[a] = s
	}
	s.last = now
	s.counts[cat]++
	c.m.sourceEvents.WithLabelValues(catLabel(cat)).Inc()
}

func catLabel(cat string) string {
	if len(cat) > 17 && cat[:17] == "discarded_method:" {
		return "discarded_method"
	}
	return cat
}

func codeClass(c int) string { return strconv.Itoa(c/100) + "xx" }

// evict expires transactions (counting INVITE/non-INVITE timeouts) and old
// sources. Called with the lock held.
func (c *Collector) evict(now time.Time) {
	i := 0
	for ; i < len(c.order); i++ {
		o := c.order[i]
		if now.Sub(o.at) < c.cfg.TxTTL {
			break
		}
		t := c.txs[o.k]
		if t != nil {
			if t.final == 0 {
				c.m.timeouts.WithLabelValues(MethodLabel(o.k.method), t.gateway, t.direction).Inc()
				if callMethod(MethodLabel(o.k.method)) {
					c.kpi.Timeouts++
				}
			}
			delete(c.txs, o.k)
		}
	}
	if i > 0 {
		c.order = append(c.order[:0:0], c.order[i:]...)
	}
	for k, t := range c.invite2xx {
		if now.Sub(t) > c.cfg.TxTTL {
			delete(c.invite2xx, k)
		}
	}
	c.m.txGauge.Set(float64(len(c.txs)))
	c.m.srcGauge.Set(float64(len(c.srcs)))
}

// TopEntry is one Top-N row.
type TopEntry struct {
	Category string
	Source   netip.Addr
	Count    int64
}

// Flush returns the Top-N per category for the elapsed window and resets the
// window counters. Sources inactive for SourceTTL are dropped.
func (c *Collector) Flush(now time.Time) []TopEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	by := map[string][]TopEntry{}
	for a, s := range c.srcs {
		for cat, n := range s.counts {
			by[cat] = append(by[cat], TopEntry{cat, a, n})
		}
		s.counts = map[string]int64{}
		if now.Sub(s.last) > c.cfg.SourceTTL {
			delete(c.srcs, a)
		}
	}
	for a, t := range c.known {
		if now.Sub(t) > c.cfg.KnownTTL {
			delete(c.known, a)
		}
	}
	var out []TopEntry
	for _, es := range by {
		sort.Slice(es, func(i, j int) bool { return es[i].Count > es[j].Count })
		if len(es) > c.cfg.TopN {
			es = es[:c.cfg.TopN]
		}
		out = append(out, es...)
	}
	return out
}

// Sizes returns table sizes (tests).
func (c *Collector) Sizes() (tx, src int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.txs), len(c.srcs)
}

type windowAgg struct{}

func newWindow() *windowAgg { return &windowAgg{} }
