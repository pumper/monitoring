package kpi

import "time"

// TestRun is a registered window in which test traffic counts.
type TestRun struct {
	ID         int64
	Start, End time.Time
}

// TrafficClass: production for normal calls; test_run when test traffic falls
// inside a registered run; test_excluded otherwise (kept, never mixed into
// production KPIs).
func TrafficClass(c *Call, runs []TestRun) (string, int64) {
	if !c.Test {
		return "production", 0
	}
	for _, r := range runs {
		if !c.Start.Before(r.Start) && c.Start.Before(r.End) {
			return "test_run", r.ID
		}
	}
	return "test_excluded", 0
}

// Aggregator builds slot rows. For every call it updates the slots of every
// combination of {specific, "*"} for gateway in/out, call type and
// destination group (16 combos), so dashboards can read totals without
// summing ratios.
type Aggregator struct {
	Len   int
	Slots map[Key]*Slot
	cfg   *Config
}

// NewAggregator for slot length l seconds.
func NewAggregator(cfg *Config, l int) *Aggregator {
	return &Aggregator{Len: l, Slots: map[Key]*Slot{}, cfg: cfg}
}

func (a *Aggregator) slot(k Key) *Slot {
	s := a.Slots[k]
	if s == nil {
		s = NewSlot(k)
		if a.cfg != nil {
			s.MOSThreshold = a.cfg.Media.MOSThreshold
		}
		a.Slots[k] = s
	}
	return s
}

func dims(v string) []string {
	if v == "*" {
		return []string{"*"}
	}
	return []string{v, "*"}
}

func (a *Aggregator) keys(start time.Time, node string, c *Call, class string) []Key {
	var ks []Key
	for _, ig := range dims(c.InGateway) {
		for _, og := range dims(c.OutGateway) {
			for _, ct := range dims(c.Type) {
				for _, dg := range dims(c.DestGroup) {
					ks = append(ks, Key{Start: start, Len: a.Len, Node: node, InGateway: ig, OutGateway: og,
						CallType: ct, DestGroup: dg, TrafficClass: class})
				}
			}
		}
	}
	return ks
}

// Add adds a call: counters into the start slot, occupancy into every slot it
// spans (UTC aligned).
func (a *Aggregator) Add(c *Call, class string) {
	startSlot := SlotStart(c.Start, a.Len)
	for _, k := range a.keys(startSlot, c.NodeID, c, class) {
		a.slot(k).AddCall(c)
	}
	// Occupancy intervals.
	type occ struct {
		name     string
		from, to time.Time
	}
	var occs []occ
	if c.ALeg != nil && c.IsBid {
		occs = append(occs, occ{"in", c.ALeg.Created, endOf(c.ALeg)})
	}
	if c.BLeg != nil && c.IsSeizure {
		occs = append(occs, occ{"out", c.BLeg.Created, endOf(c.BLeg)})
	}
	if c.BLeg != nil && c.ALeg != nil && !c.BLeg.Answered.IsZero() {
		occs = append(occs, occ{"bridged", c.BLeg.Answered, endOf(c.BLeg)})
	}
	for _, o := range occs {
		if o.to.IsZero() {
			continue
		}
		for _, st := range SlotsSpanned(o.from, o.to, a.Len) {
			for _, k := range a.keys(st, c.NodeID, c, class) {
				a.slot(k).AddOccupancy(o.name, o.from, o.to)
			}
		}
	}
}

func endOf(l *Leg) time.Time {
	if !l.Hangup.IsZero() {
		return l.Hangup
	}
	return l.HangupComplete
}

// Rollup merges base slots into slots of length l.
func Rollup(base map[Key]*Slot, l int) map[Key]*Slot {
	out := map[Key]*Slot{}
	for k, s := range base {
		rk := k
		rk.Start = SlotStart(k.Start, l)
		rk.Len = l
		r := out[rk]
		if r == nil {
			r = NewSlot(rk)
			out[rk] = r
		}
		r.Merge(s)
	}
	return out
}
