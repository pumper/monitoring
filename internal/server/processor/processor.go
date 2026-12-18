// Package processor consumes MONITORING_EVENTS from JetStream, deduplicates,
// builds leg and call records, runs the KPI engine and writes PostgreSQL in
// batches. Idempotent: the raw_events primary key (event_id) is the dedup
// gate, so replays never change legs, calls or slots.
package processor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/pumper/monitoring/internal/event"
	"github.com/pumper/monitoring/internal/kpi"
	"github.com/pumper/monitoring/internal/server/bus"
	"github.com/pumper/monitoring/internal/server/db"
)

// Config of the processor.
type Config struct {
	BatchSize      int           // messages per fetch, default 2000
	FetchWait      time.Duration // default 500ms
	Settle         time.Duration // wait after last leg event before finalizing, default 5s
	MaxOpen        time.Duration // finalize calls with open legs after, default 6h
	FinalizeEvery  time.Duration // default 5s
	Retention      db.Retention
	PartitionAhead int // days, default 3
	Privacy        *Privacy
}

// Processor runtime.
type Processor struct {
	cfg   Config
	store *Store
	kcfg  *kpi.Config
	js    jetstream.JetStream
	log   *slog.Logger
	M     *Metrics
	now   func() time.Time

	mu       sync.Mutex
	dirty    map[slotDirty]struct{} // node/slot ranges to recompute
	gwState  map[string]gwInfo
	lastSeen map[string]time.Time
	gwSeen   map[string]bool
}

type slotDirty struct {
	node  string
	start time.Time
}

type gwInfo struct{ state, ping string }

// New builds a processor.
func New(cfg Config, store *Store, kcfg *kpi.Config, js jetstream.JetStream, log *slog.Logger, reg prometheus.Registerer) *Processor {
	if cfg.BatchSize == 0 {
		cfg.BatchSize = 2000
	}
	if cfg.FetchWait == 0 {
		cfg.FetchWait = 500 * time.Millisecond
	}
	if cfg.Settle == 0 {
		cfg.Settle = 5 * time.Second
	}
	if cfg.MaxOpen == 0 {
		cfg.MaxOpen = 6 * time.Hour
	}
	if cfg.FinalizeEvery == 0 {
		cfg.FinalizeEvery = 5 * time.Second
	}
	if cfg.Retention.RawEvents == 0 {
		cfg.Retention = db.DefaultRetention()
	}
	if cfg.PartitionAhead == 0 {
		cfg.PartitionAhead = 3
	}
	if cfg.Privacy == nil {
		cfg.Privacy = &Privacy{Mode: "full"}
	}
	return &Processor{cfg: cfg, store: store, kcfg: kcfg, js: js, log: log, M: NewMetrics(reg), now: time.Now,
		dirty: map[slotDirty]struct{}{}, gwState: map[string]gwInfo{}, lastSeen: map[string]time.Time{}}
}

// Run consumes until ctx is done.
func (p *Processor) Run(ctx context.Context) error {
	if err := db.EnsurePartitions(ctx, p.store.Pool, p.now().Add(-p.cfg.Retention.Legs), p.now().AddDate(0, 0, p.cfg.PartitionAhead)); err != nil {
		return err
	}
	cons, err := p.js.CreateOrUpdateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
		Durable: bus.ConsumerProcess, AckPolicy: jetstream.AckExplicitPolicy, AckWait: 2 * time.Minute,
		MaxAckPending: 4 * p.cfg.BatchSize, DeliverPolicy: jetstream.DeliverAllPolicy, MaxDeliver: -1,
	})
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); p.finalizeLoop(ctx) }()
	go func() { defer wg.Done(); p.maintenanceLoop(ctx) }()
	defer wg.Wait()
	for ctx.Err() == nil {
		batch, err := cons.Fetch(p.cfg.BatchSize, jetstream.FetchMaxWait(p.cfg.FetchWait))
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			p.M.errors.WithLabelValues("fetch").Inc()
			time.Sleep(time.Second)
			continue
		}
		var msgs []jetstream.Msg
		for m := range batch.Messages() {
			msgs = append(msgs, m)
		}
		if len(msgs) == 0 {
			continue
		}
		if err := p.handle(ctx, msgs); err != nil {
			p.M.errors.WithLabelValues("persist").Inc()
			p.log.Warn("batch failed; will be redelivered", "err", err.Error(), "msgs", len(msgs))
			for _, m := range msgs {
				_ = m.NakWithDelay(2 * time.Second)
			}
			continue
		}
		for _, m := range msgs {
			_ = m.Ack()
		}
		if md, err := msgs[len(msgs)-1].Metadata(); err == nil {
			p.M.lag.Set(float64(md.NumPending))
			p.M.eventAge.Set(p.now().Sub(md.Timestamp).Seconds())
		}
	}
	return nil
}

// HandleEvents processes events directly (tests and replay tool).
func (p *Processor) HandleEvents(ctx context.Context, evs []event.Event) error {
	return p.process(ctx, evs)
}

func (p *Processor) handle(ctx context.Context, msgs []jetstream.Msg) error {
	evs := make([]event.Event, 0, len(msgs))
	for _, m := range msgs {
		var e event.Event
		if err := json.Unmarshal(m.Data(), &e); err != nil {
			p.M.errors.WithLabelValues("decode").Inc()
			continue
		}
		evs = append(evs, e)
	}
	return p.process(ctx, evs)
}

func (p *Processor) process(ctx context.Context, evs []event.Event) error {
	cut := p.now().Add(-p.cfg.Retention.RawEvents + time.Hour)
	keep := evs[:0]
	for _, e := range evs {
		if e.OccurredAt.Before(cut) {
			p.M.events.WithLabelValues(e.EventType, "too_old").Inc()
			continue
		}
		keep = append(keep, e)
	}
	evs = keep
	if len(evs) == 0 {
		return nil
	}
	// Make sure the partitions for these days exist (late or clock-skewed events).
	minT, maxT := evs[0].OccurredAt, evs[0].OccurredAt
	for _, e := range evs {
		minT, maxT = minTime(minT, e.OccurredAt), maxTime(maxT, e.OccurredAt)
	}
	if err := db.EnsurePartitions(ctx, p.store.Pool, minT.Add(-24*time.Hour), maxT); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, p.store.Pool, func(tx pgx.Tx) error {
		fresh, err := p.store.InsertRawEvents(ctx, tx, evs)
		if err != nil {
			return err
		}
		legs := map[string]*LegUpdate{}
		var order []string
		for i := range evs {
			e := &evs[i]
			if !fresh[e.EventID] {
				p.M.events.WithLabelValues(e.EventType, "duplicate").Inc()
				continue
			}
			p.M.events.WithLabelValues(e.EventType, "new").Inc()
			switch e.Kind {
			case event.KindLifecycle:
				l := legs[e.LegID]
				if l == nil {
					l = newLeg(e)
					legs[e.LegID] = l
					order = append(order, e.LegID)
				}
				l.Apply(e)
			case event.KindSystem, event.KindHealth, event.KindGap:
				if err := p.systemEvent(ctx, tx, e); err != nil {
					return err
				}
			}
			p.mu.Lock()
			if e.OccurredAt.After(p.lastSeen[e.NodeID]) {
				p.lastSeen[e.NodeID] = e.OccurredAt
			}
			p.mu.Unlock()
		}
		ups := make([]*LegUpdate, 0, len(order))
		for _, id := range order {
			l := legs[id]
			p.cfg.Privacy.ApplyLeg(l)
			ups = append(ups, l)
		}
		return p.store.UpsertLegs(ctx, tx, ups)
	})
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// finalizeLoop turns completed legs into calls and recomputes affected slots.
func (p *Processor) finalizeLoop(ctx context.Context) {
	t := time.NewTicker(p.cfg.FinalizeEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := p.FinalizeOnce(ctx); err != nil && !errors.Is(err, context.Canceled) {
			p.M.errors.WithLabelValues("finalize").Inc()
			p.log.Warn("finalize failed", "err", err.Error())
		}
	}
}

// FinalizeOnce finalizes ready calls and recomputes their slots.
func (p *Processor) FinalizeOnce(ctx context.Context) error {
	if err := p.reclassify(ctx); err != nil {
		return err
	}
	for {
		ids, err := p.store.CallsReady(ctx, p.cfg.Settle, p.cfg.MaxOpen, 5000)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			break
		}
		if err := p.finalizeCalls(ctx, ids); err != nil {
			return err
		}
		if len(ids) < 5000 {
			break
		}
	}
	return p.RecomputeDirty(ctx)
}

func (p *Processor) finalizeCalls(ctx context.Context, ids []string) error {
	legs, err := p.store.LoadLegs(ctx, ids)
	if err != nil {
		return err
	}
	var from, to time.Time
	for _, ls := range legs {
		for _, l := range ls {
			if from.IsZero() || l.Created.Before(from) {
				from = l.Created
			}
			if l.Created.After(to) {
				to = l.Created
			}
		}
	}
	runs, err := p.store.TestRuns(ctx, from.Add(-24*time.Hour), to.Add(24*time.Hour))
	if err != nil {
		return err
	}
	base := p.kcfg.Slots.BaseSeconds
	return pgx.BeginFunc(ctx, p.store.Pool, func(tx pgx.Tx) error {
		for _, ls := range legs {
			// Slots touched by the previous version of this call (if any) are dirty too.
			var prevStart, prevEnd *time.Time
			_ = tx.QueryRow(ctx, `SELECT start_at, end_at FROM calls WHERE call_id=$1`, ls[0].CallID).Scan(&prevStart, &prevEnd)
			c := kpi.BuildCall(p.kcfg, ls)
			if c == nil {
				continue
			}
			class, runID := kpi.TrafficClass(c, runs)
			var caller, dest string
			if c.ALeg != nil {
				caller, dest = c.ALeg.Caller, c.ALeg.Destination
			} else if c.BLeg != nil {
				caller, dest = c.BLeg.Caller, c.BLeg.Destination
			}
			// A savepoint per call: one call that cannot be stored must not roll
			// back (and so block) every other call of the batch.
			sp, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			if err := p.store.UpsertCall(ctx, sp, c, class, runID, caller, dest); err != nil {
				_ = sp.Rollback(ctx)
				p.M.errors.WithLabelValues("finalize_call").Inc()
				p.log.Warn("call not stored, skipped", "call_id", c.CallID, "err", err.Error())
				continue
			}
			if err := sp.Commit(ctx); err != nil {
				return err
			}
			p.M.calls.WithLabelValues(c.Type, class).Inc()
			if prevStart == nil {
				p.observeCall(c, class)
			}
			end := c.End
			if end.IsZero() {
				end = c.Start
			}
			p.markDirty(c.NodeID, c.Start, end, base)
			if prevStart != nil {
				pe := *prevStart
				if prevEnd != nil {
					pe = *prevEnd
				}
				p.markDirty(c.NodeID, *prevStart, pe, base)
			}
		}
		return nil
	})
}

func (p *Processor) markDirty(node string, from, to time.Time, l int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range kpi.SlotsSpanned(from, to, l) {
		p.dirty[slotDirty{node, s}] = struct{}{}
	}
}

// RecomputeDirty rebuilds every dirty base slot (and its roll-ups) from the
// calls table. Slots are recomputed in full, so the result does not depend on
// the order in which calls were finalized.
func (p *Processor) RecomputeDirty(ctx context.Context) error {
	p.mu.Lock()
	d := p.dirty
	p.dirty = map[slotDirty]struct{}{}
	p.mu.Unlock()
	if len(d) == 0 {
		return nil
	}
	// Expand to roll-up windows: recompute every base slot inside each
	// affected roll-up window, so roll-ups can be rebuilt by merging.
	byNode := map[string]map[time.Time]bool{}
	for k := range d {
		if byNode[k.node] == nil {
			byNode[k.node] = map[time.Time]bool{}
		}
		byNode[k.node][k.start] = true
	}
	for node, starts := range byNode {
		if err := p.recomputeNode(ctx, node, starts); err != nil {
			p.mu.Lock()
			for s := range starts {
				p.dirty[slotDirty{node, s}] = struct{}{}
			}
			p.mu.Unlock()
			return err
		}
	}
	return nil
}

func (p *Processor) recomputeNode(ctx context.Context, node string, starts map[time.Time]bool) error {
	base := p.kcfg.Slots.BaseSeconds
	late := p.kcfg.Slots.LateWindow
	// Group by day: daily roll-up is the largest window; recompute whole days touched.
	days := map[time.Time]bool{}
	for s := range starts {
		days[kpi.SlotStart(s, 86400)] = true
	}
	for day := range days {
		from, to := day, day.Add(24*time.Hour)
		calls, err := p.loadCallsSpanning(ctx, node, from, to)
		if err != nil {
			return err
		}
		ag := kpi.NewAggregator(p.kcfg, base)
		for _, cc := range calls {
			ag.Add(cc.call, cc.class)
		}
		// Keep only slots inside the day (occupancy of calls spanning days lands in neighbours, which are recomputed when touched).
		baseSlots := map[kpi.Key]*kpi.Slot{}
		for k, s := range ag.Slots {
			if !k.Start.Before(from) && k.Start.Before(to) {
				baseSlots[k] = s
			}
		}
		now := p.now()
		err = pgx.BeginFunc(ctx, p.store.Pool, func(tx pgx.Tx) error {
			for _, l := range append([]int{base}, p.kcfg.Slots.Rollups...) {
				if err := p.store.DeleteSlots(ctx, tx, node, l, from, to); err != nil {
					return err
				}
				slots := baseSlots
				if l != base {
					slots = kpi.Rollup(baseSlots, l)
				}
				fin := map[kpi.Key]*kpi.Slot{}
				open := map[kpi.Key]*kpi.Slot{}
				for k, s := range slots {
					if k.Start.Add(time.Duration(k.Len)*time.Second + late).Before(now) {
						fin[k] = s
					} else {
						open[k] = s
					}
				}
				if err := p.store.WriteSlots(ctx, tx, fin, true); err != nil {
					return err
				}
				if err := p.store.WriteSlots(ctx, tx, open, false); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		p.M.slotRecomputes.Inc()
	}
	return nil
}

type classedCall struct {
	call  *kpi.Call
	class string
}

// loadCallsSpanning rebuilds kpi.Calls for calls of a node that overlap
// [from,to) from their legs (the legs table is the source of truth).
func (p *Processor) loadCallsSpanning(ctx context.Context, node string, from, to time.Time) ([]classedCall, error) {
	rows, err := p.store.Pool.Query(ctx, `SELECT call_id, traffic_class FROM calls
		WHERE node_id=$1 AND start_at < $3 AND COALESCE(end_at, start_at) >= $2 AND start_at > $2 - interval '2 days'`, node, from, to)
	if err != nil {
		return nil, err
	}
	classes := map[string]string{}
	var ids []string
	for rows.Next() {
		var id, cl string
		if err := rows.Scan(&id, &cl); err != nil {
			rows.Close()
			return nil, err
		}
		classes[id] = cl
		ids = append(ids, id)
	}
	rows.Close()
	var out []classedCall
	for i := 0; i < len(ids); i += 5000 {
		j := min(i+5000, len(ids))
		legs, err := p.store.LoadLegs(ctx, ids[i:j])
		if err != nil {
			return nil, err
		}
		for id, ls := range legs {
			if c := kpi.BuildCall(p.kcfg, ls); c != nil {
				out = append(out, classedCall{c, classes[id]})
			}
		}
	}
	return out, nil
}

func (p *Processor) maintenanceLoop(ctx context.Context) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		if err := p.Maintenance(ctx); err != nil && ctx.Err() == nil {
			p.M.errors.WithLabelValues("maintenance").Inc()
			p.log.Warn("maintenance failed", "err", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Maintenance creates future partitions and applies retention.
func (p *Processor) Maintenance(ctx context.Context) error {
	now := p.now()
	if err := db.EnsurePartitions(ctx, p.store.Pool, now.Add(-24*time.Hour), now.AddDate(0, 0, p.cfg.PartitionAhead)); err != nil {
		return err
	}
	dropped, err := db.DropExpiredPartitions(ctx, p.store.Pool, now, p.cfg.Retention)
	if err != nil {
		return err
	}
	for _, d := range dropped {
		p.log.Info("dropped expired partition", "partition", d)
	}
	return db.DeleteExpiredRows(ctx, p.store.Pool, now, p.cfg.Retention)
}

// reclassify re-finalizes calls inside newly registered test-run windows, so
// test traffic that was already classified "test_excluded" moves to
// "test_run" (requests are written by POST /api/v1/test-runs).
func (p *Processor) reclassify(ctx context.Context) error {
	rows, err := p.store.Pool.Query(ctx, `SELECT key, value->>'from', value->>'to' FROM processing_status
		WHERE component='processor' AND key LIKE 'reclassify:%'`)
	if err != nil {
		return err
	}
	type req struct {
		key      string
		from, to time.Time
	}
	var reqs []req
	for rows.Next() {
		var r req
		var f, t string
		if err := rows.Scan(&r.key, &f, &t); err != nil {
			rows.Close()
			return err
		}
		r.from, _ = time.Parse(time.RFC3339, f)
		r.to, _ = time.Parse(time.RFC3339, t)
		reqs = append(reqs, r)
	}
	rows.Close()
	for _, r := range reqs {
		r2, err := p.store.Pool.Query(ctx, `SELECT call_id FROM calls WHERE start_at >= $1 AND start_at < $2 AND traffic_class <> 'production'`, r.from, r.to)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(r2, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for i := 0; i < len(ids); i += 5000 {
			if err := p.finalizeCalls(ctx, ids[i:min(i+5000, len(ids))]); err != nil {
				return err
			}
		}
		if _, err := p.store.Pool.Exec(ctx, `DELETE FROM processing_status WHERE component='processor' AND key=$1`, r.key); err != nil {
			return err
		}
	}
	return nil
}

// gwLabel bounds gateway label cardinality.
func (p *Processor) gwLabel(g string) string {
	if g == "" {
		return "none"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gwSeen == nil {
		p.gwSeen = map[string]bool{}
	}
	if p.gwSeen[g] {
		return g
	}
	if len(p.gwSeen) >= p.kcfg.Trunks.MaxGateways {
		return "other"
	}
	p.gwSeen[g] = true
	return g
}

// observeCall exports a finalized call into Prometheus counters/histograms.
func (p *Processor) observeCall(c *kpi.Call, class string) {
	M := p.M
	l := []string{c.NodeID, p.gwLabel(c.InGateway), p.gwLabel(c.OutGateway), c.Type, class}
	with := func(extra ...string) []string { return append(append([]string{}, l...), extra...) }
	outcome := "failed"
	switch {
	case c.Answered:
		outcome = "answered"
	case c.Blocked:
		outcome = "blocked"
	}
	M.KCalls.WithLabelValues(with(outcome)...).Inc()
	if c.IsBid {
		M.KBids.WithLabelValues(l...).Inc()
		if c.Answered {
			M.KBidsAnswered.WithLabelValues(l...).Inc()
		}
	}
	if c.IsSeizure {
		M.KSeizures.WithLabelValues(l...).Inc()
		if c.Answered {
			M.KAnswered.WithLabelValues(l...).Inc()
		}
		M.KInv.WithLabelValues(with("total")...).Inc()
		code := c.FinalSIP
		if code >= 300 && code < 400 {
			M.KInv.WithLabelValues(with("3xx")...).Inc()
		}
		if code == 200 {
			M.KInv.WithLabelValues(with("200")...).Inc()
		}
		switch code {
		case 200, 480, 486, 600, 603:
			M.KInv.WithLabelValues(with("seer")...).Inc()
		}
		switch code {
		case 408, 500, 503, 504:
			M.KInv.WithLabelValues(with("isa")...).Inc()
		}
		if c.NERCat != "" {
			M.KInv.WithLabelValues(with("ner")...).Inc()
		}
	}
	if c.Eligible {
		M.KEligible.WithLabelValues(l...).Inc()
	}
	if c.Blocked {
		M.KBlocked.WithLabelValues(with(c.BlockReason)...).Inc()
	}
	M.KCodes.WithLabelValues(with(c.RespClass, c.Producer)...).Inc()
	for kind, v := range map[string]*float64{"d_create": c.DCreate, "srd": c.SRD, "pdd": c.PDD, "answer": c.AnswerDelay} {
		if v != nil {
			M.KDelay.WithLabelValues(with(kind)...).Observe(*v)
		}
	}
	if c.AHT != nil {
		M.KHold.WithLabelValues(with("aht")...).Observe(*c.AHT / 1000)
	}
	if c.ACT != nil {
		M.KHold.WithLabelValues(with("act")...).Observe(*c.ACT / 1000)
	}
	if c.Answered {
		switch {
		case c.MediaBypassed != nil && *c.MediaBypassed:
			M.KMedia.WithLabelValues(with("bypassed")...).Inc()
		case c.Media != nil:
			M.KMedia.WithLabelValues(with("relayed")...).Inc()
		default:
			M.KMedia.WithLabelValues(with("no_stats")...).Inc()
		}
	}
	if c.Media != nil {
		if c.Media.WorstMOS != nil {
			M.KMOS.WithLabelValues(l...).Observe(*c.Media.WorstMOS)
		}
		if j := kpi.WorstJitter(c.Media); j != nil {
			M.KJitter.WithLabelValues(l...).Observe(*j)
		}
		for dir, lm := range map[string]*kpi.LegMedia{"a": c.Media.A, "b": c.Media.B} {
			if lm != nil {
				M.KRTP.WithLabelValues(with(dir, "expected")...).Add(lm.InExpected)
				M.KRTP.WithLabelValues(with(dir, "lost")...).Add(lm.InLost)
			}
		}
	}
	add := func(kind string, from, to time.Time) {
		if !from.IsZero() && to.After(from) {
			M.KOccupancy.WithLabelValues(with(kind)...).Add(to.Sub(from).Seconds())
		}
	}
	if c.ALeg != nil && c.IsBid {
		add("in", c.ALeg.Created, c.ALeg.Hangup)
	}
	if c.BLeg != nil && c.IsSeizure {
		add("out", c.BLeg.Created, c.BLeg.Hangup)
	}
	if c.BLeg != nil && c.ALeg != nil {
		add("bridged", c.BLeg.Answered, c.BLeg.Hangup)
	}
}
