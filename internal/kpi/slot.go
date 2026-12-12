package kpi

import (
	"math"
	"sort"
	"time"
)

// Key identifies a slot row. "*" means all values of a dimension.
type Key struct {
	Start        time.Time
	Len          int // seconds
	Node         string
	InGateway    string
	OutGateway   string
	CallType     string
	DestGroup    string
	TrafficClass string // production | test_run | test_excluded
}

// Slot holds mergeable aggregates for one key.
type Slot struct {
	Key Key
	C   map[string]float64          // counters
	H   map[string]*Hist            // histograms
	M   map[string]map[string]int64 // categorical maps
	// Per-second counts of call starts (for peak CPS): index = second in slot.
	CPSIn, CPSOut []int32
	// MOSThreshold for the mos_below_threshold counter (config media.mos_threshold; 3.5 when zero).
	MOSThreshold float64
}

// Histogram names and their bounds.
var HistBounds = map[string][]float64{
	"d_create_ms": DelayBucketsMs, "srd_ms": DelayBucketsMs, "pdd_ms": DelayBucketsMs,
	"answer_delay_ms": DelayBucketsMs, "aht_s": DurationBucketsS, "act_s": DurationBucketsS,
	"mos": MOSBuckets, "loss_pct": {0.1, 0.25, 0.5, 1, 2, 3, 5, 10, 20},
	"jitter_ms": JitterBucketsMs,
}

// NewSlot returns an empty slot.
func NewSlot(k Key) *Slot {
	return &Slot{Key: k, C: map[string]float64{}, H: map[string]*Hist{}, M: map[string]map[string]int64{},
		CPSIn: make([]int32, k.Len), CPSOut: make([]int32, k.Len)}
}

func (s *Slot) obs(name string, v *float64, scale float64) {
	if v == nil {
		return
	}
	h := s.H[name]
	if h == nil {
		h = NewHist(HistBounds[name])
		s.H[name] = h
	}
	h.Observe(HistBounds[name], *v*scale)
}

func (s *Slot) inc(m, k string) {
	mm := s.M[m]
	if mm == nil {
		mm = map[string]int64{}
		s.M[m] = mm
	}
	mm[k]++
}

// SlotStart aligns t to the UTC slot of length l seconds.
func SlotStart(t time.Time, l int) time.Time {
	return t.UTC().Truncate(time.Duration(l) * time.Second)
}

// AddCall adds the event counters of a call to the slot that contains its
// start (call start = A-leg create, or B-leg create for API originates).
// Occupancy (Erlang) is added separately with AddOccupancy for every slot the
// call spans.
func (s *Slot) AddCall(c *Call) {
	s.C["calls"]++
	sec := int(c.Start.Sub(s.Key.Start) / time.Second)
	if c.IsBid {
		s.C["bids"]++
		if sec >= 0 && sec < len(s.CPSIn) {
			s.CPSIn[sec]++
		}
	}
	if c.IsSeizure {
		s.C["seizures"]++
		bStart := c.BLeg.Created
		bs := int(bStart.Sub(s.Key.Start) / time.Second)
		if bs >= 0 && bs < len(s.CPSOut) {
			s.CPSOut[bs]++
		} else if sec >= 0 && sec < len(s.CPSOut) {
			s.CPSOut[sec]++
		}
	}
	if c.Answered {
		s.C["answered"]++
		if c.IsBid {
			s.C["bids_answered"]++
		}
		if c.IsSeizure {
			s.C["seizures_answered"]++
		}
	}
	if c.ALeg == nil {
		s.C["no_a_leg"]++
	}
	if c.ALeg != nil && len(c.BLegs) == 0 {
		s.C["a_leg_only"]++
	}
	if c.Eligible {
		s.C["eligible"]++
		if len(c.BLegs) > 0 {
			s.C["forwarded"]++
		}
	}
	if c.Blocked {
		s.C["blocked"]++
		s.inc("block_reason", c.BlockReason)
	}
	// RFC 6076 counters over INVITEs sent on the outbound trunk (seizures).
	if c.IsSeizure {
		code := c.FinalSIP
		s.C["invites"]++
		if code >= 300 && code < 400 {
			s.C["invites_3xx"]++
		}
		if code == 200 {
			s.C["invites_200"]++
		}
		switch code {
		case 200, 480, 486, 600, 603:
			s.C["invites_seer"]++
		}
		switch code {
		case 408, 500, 503, 504:
			s.C["invites_isa"]++
		}
		if cat := c.NERCat; cat != "" {
			s.C["ner_"+cat]++
			s.C["ner_effective"]++
		}
	}
	s.inc("sip_code", itoa(c.FinalSIP))
	s.inc("resp_class", c.RespClass)
	s.inc("producer", c.Producer)
	s.inc("release_party", c.ReleaseParty)
	if c.HangupCause != "" {
		s.inc("hangup_cause", c.HangupCause)
	}
	s.inc("producer_class", c.Producer+"|"+c.RespClass)
	s.obs("d_create_ms", c.DCreate, 1)
	s.obs("srd_ms", c.SRD, 1)
	s.obs("pdd_ms", c.PDD, 1)
	s.obs("answer_delay_ms", c.AnswerDelay, 1)
	if c.AHT != nil {
		s.C["aht_count"]++
		s.C["aht_sum_ms"] += *c.AHT
		s.obs("aht_s", c.AHT, 0.001)
	}
	if c.ACT != nil {
		s.C["act_count"]++
		s.C["act_sum_ms"] += *c.ACT
		s.obs("act_s", c.ACT, 0.001)
	}
	if c.MissingTimestamps {
		s.C["missing_timestamps"]++
	}
	// Media.
	switch {
	case c.MediaBypassed != nil && *c.MediaBypassed:
		s.C["media_bypassed"]++
	case c.Media != nil:
		s.C["media_calls"]++
		for dir, m := range map[string]*LegMedia{"a": c.Media.A, "b": c.Media.B} {
			if m == nil {
				continue
			}
			s.C["rtp_"+dir+"_expected"] += m.InExpected
			s.C["rtp_"+dir+"_lost"] += m.InLost
			s.C["rtp_"+dir+"_skipped"] += m.Skipped
			v := m.LossPct
			s.obs("loss_pct", &v, 1)
		}
		if c.Media.SysLossAtoBPct != nil {
			s.C["sysloss_ab_sum"] += *c.Media.SysLossAtoBPct
			s.C["sysloss_ab_n"]++
		}
		if c.Media.SysLossBtoAPct != nil {
			s.C["sysloss_ba_sum"] += *c.Media.SysLossBtoAPct
			s.C["sysloss_ba_n"]++
		}
		// Worst-direction jitter: the higher of the two legs' RMS jitter in ms.
		// FreeSWITCH reports interarrival variance (ms^2), not RFC 3550 jitter;
		// the root is what is comparable to a jitter figure in ms.
		if j := WorstJitter(c.Media); j != nil {
			s.obs("jitter_ms", j, 1)
			s.C["jitter_sum_ms"] += *j
			s.C["jitter_n"]++
		}
		if c.Media.WorstMOS != nil {
			s.obs("mos", c.Media.WorstMOS, 1)
			th := s.MOSThreshold
			if th == 0 {
				th = 3.5
			}
			if *c.Media.WorstMOS < th {
				s.C["mos_below_threshold"]++
			}
			s.C["mos_calls"]++
		}
	default:
		if c.Answered {
			s.C["media_no_stats"]++
		}
	}
}

// AddOccupancy adds the part of [from,to) that falls into the slot to the
// named occupancy counter (seconds). A call spanning several slots therefore
// contributes to each of them.
func (s *Slot) AddOccupancy(name string, from, to time.Time) {
	if from.IsZero() || to.IsZero() || !to.After(from) {
		return
	}
	st := s.Key.Start
	en := st.Add(time.Duration(s.Key.Len) * time.Second)
	if from.Before(st) {
		from = st
	}
	if to.After(en) {
		to = en
	}
	if to.After(from) {
		s.C["occ_"+name+"_s"] += to.Sub(from).Seconds()
	}
}

// SlotsSpanned returns the slot starts covered by [from,to].
func SlotsSpanned(from, to time.Time, l int) []time.Time {
	if to.Before(from) {
		to = from
	}
	var out []time.Time
	for t := SlotStart(from, l); !t.After(to); t = t.Add(time.Duration(l) * time.Second) {
		out = append(out, t)
		if len(out) > 100000 {
			break
		}
	}
	return out
}

// Merge adds o into s (roll-ups and dimension totals). Per-second CPS arrays
// are concatenated by offset so peak CPS stays exact in roll-ups.
func (s *Slot) Merge(o *Slot) {
	for k, v := range o.C {
		s.C[k] += v
	}
	for k, h := range o.H {
		if s.H[k] == nil {
			s.H[k] = NewHist(HistBounds[k])
		}
		s.H[k].Merge(h)
	}
	for m, mm := range o.M {
		for k, v := range mm {
			if s.M[m] == nil {
				s.M[m] = map[string]int64{}
			}
			s.M[m][k] += v
		}
	}
	off := int(o.Key.Start.Sub(s.Key.Start) / time.Second)
	for i, v := range o.CPSIn {
		if j := off + i; j >= 0 && j < len(s.CPSIn) {
			s.CPSIn[j] += v
		}
	}
	for i, v := range o.CPSOut {
		if j := off + i; j >= 0 && j < len(s.CPSOut) {
			s.CPSOut[j] += v
		}
	}
}

// Derived KPIs. nil = not computable (denominator zero) - never 0 by default.
type Derived struct {
	CPSInAvg, CPSInPeak, CPSOutAvg, CPSOutPeak *float64
	ABR, ASR, SER, SEER, ISA, NER              *float64
	ForwardingRatio, BlockingPct               *float64
	AHTms, ACTms                               *float64
	ErlangIn, ErlangOut, ErlangBridged         *float64
	P50, P95, P99                              map[string]*float64
	RTPLossAPct, RTPLossBPct                   *float64
	SysLossABPct, SysLossBAPct                 *float64
	MOSP05, MOSBelowPct, BypassedPct           *float64
	JitterMeanMs                               *float64
}

// WorstJitter returns the higher of the two legs' RMS jitter in ms (nil = no
// leg reported jitter: bypassed calls, media without statistics).
func WorstJitter(m *CallMedia) *float64 {
	var w *float64
	for _, lm := range []*LegMedia{m.A, m.B} {
		if lm != nil && lm.JitterRMSMs != nil && (w == nil || *lm.JitterRMSMs > *w) {
			w = lm.JitterRMSMs
		}
	}
	return w
}

func ratio(n, d float64) *float64 {
	if d <= 0 {
		return nil
	}
	v := 100 * n / d
	return &v
}

// Derive computes KPIs from the aggregates.
func (s *Slot) Derive() Derived {
	var d Derived
	L := float64(s.Key.Len)
	c := s.C
	avg := func(n float64) *float64 { v := n / L; return &v }
	peak := func(a []int32) *float64 {
		m := int32(0)
		for _, x := range a {
			m = max(m, x)
		}
		v := float64(m)
		return &v
	}
	d.CPSInAvg, d.CPSInPeak = avg(c["bids"]), peak(s.CPSIn)
	d.CPSOutAvg, d.CPSOutPeak = avg(c["seizures"]), peak(s.CPSOut)
	d.ABR = ratio(c["bids_answered"], c["bids"])
	d.ASR = ratio(c["seizures_answered"], c["seizures"])
	d.SER = ratio(c["invites_200"], c["invites"]-c["invites_3xx"])
	d.SEER = ratio(c["invites_seer"], c["invites"]-c["invites_3xx"])
	d.ISA = ratio(c["invites_isa"], c["invites"])
	d.NER = ratio(c["ner_effective"], c["seizures"])
	if c["eligible"] > 0 {
		v := c["forwarded"] / c["eligible"]
		d.ForwardingRatio = &v
	}
	d.BlockingPct = ratio(c["blocked"], c["eligible"])
	if c["aht_count"] > 0 {
		d.AHTms = ptr(c["aht_sum_ms"] / c["aht_count"])
	}
	if c["act_count"] > 0 {
		d.ACTms = ptr(c["act_sum_ms"] / c["act_count"])
	}
	erl := func(k string) *float64 {
		if v, ok := c["occ_"+k+"_s"]; ok {
			return ptr(v / L)
		}
		return ptr(0)
	}
	d.ErlangIn, d.ErlangOut, d.ErlangBridged = erl("in"), erl("out"), erl("bridged")
	d.P50, d.P95, d.P99 = map[string]*float64{}, map[string]*float64{}, map[string]*float64{}
	for k, h := range s.H {
		d.P50[k] = h.Quantile(HistBounds[k], 0.50)
		d.P95[k] = h.Quantile(HistBounds[k], 0.95)
		d.P99[k] = h.Quantile(HistBounds[k], 0.99)
	}
	d.RTPLossAPct = ratio(c["rtp_a_lost"], c["rtp_a_expected"])
	d.RTPLossBPct = ratio(c["rtp_b_lost"], c["rtp_b_expected"])
	if c["sysloss_ab_n"] > 0 {
		d.SysLossABPct = ptr(c["sysloss_ab_sum"] / c["sysloss_ab_n"])
	}
	if c["sysloss_ba_n"] > 0 {
		d.SysLossBAPct = ptr(c["sysloss_ba_sum"] / c["sysloss_ba_n"])
	}
	if h := s.H["mos"]; h != nil {
		d.MOSP05 = h.Quantile(MOSBuckets, 0.05)
	}
	if c["jitter_n"] > 0 {
		d.JitterMeanMs = ptr(c["jitter_sum_ms"] / c["jitter_n"])
	}
	d.MOSBelowPct = ratio(c["mos_below_threshold"], c["mos_calls"])
	d.BypassedPct = ratio(c["media_bypassed"], c["media_bypassed"]+c["media_calls"]+c["media_no_stats"])
	return d
}

func itoa(n int) string {
	if n == 0 {
		return "none"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

// SortedKeys is a helper for deterministic output.
func SortedKeys[M ~map[string]V, V any](m M) []string {
	k := make([]string, 0, len(m))
	for x := range m {
		k = append(k, x)
	}
	sort.Strings(k)
	return k
}

var _ = math.Inf
