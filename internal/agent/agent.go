// Package agent wires the monitoring agent: ESL reader -> raw channel ->
// normalizer -> bounded priority queue -> HTTPS sender, plus host metrics,
// read-only FreeSWITCH commands, and agent_status/gap messages.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	mrand "math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pumper/monitoring/internal/agent/config"
	"github.com/pumper/monitoring/internal/agent/fsstatus"
	"github.com/pumper/monitoring/internal/agent/hostmetrics"
	"github.com/pumper/monitoring/internal/agent/queue"
	"github.com/pumper/monitoring/internal/agent/sender"
	"github.com/pumper/monitoring/internal/esl"
	"github.com/pumper/monitoring/internal/event"
	"github.com/pumper/monitoring/internal/normalize"
)

// Version is set at build time.
var Version = "dev"

// EventsSubscribed is the fixed subscription list (section 4.3). Never ALL.
var EventsSubscribed = []string{
	"CHANNEL_CREATE", "CHANNEL_OUTGOING", "CHANNEL_PROGRESS", "CHANNEL_PROGRESS_MEDIA",
	"CHANNEL_ANSWER", "CHANNEL_BRIDGE", "CHANNEL_UNBRIDGE", "CHANNEL_HANGUP",
	"CHANNEL_HANGUP_COMPLETE", "HEARTBEAT",
}

// Agent runtime.
type Agent struct {
	cfg    *config.Config
	log    *slog.Logger
	norm   *normalize.Normalizer
	Q      *queue.Queue
	Sender *sender.Sender
	host   *hostmetrics.Collector
	raw    chan rawEvent
	start  time.Time

	connected      atomic.Bool
	reconnects     atomic.Int64
	received       sync.Map // type -> *atomic.Int64
	readerDrops    atomic.Int64
	lastEventAt    atomic.Int64
	clockOffsetMs  atomic.Int64 // received_at - occurred_at of last event (ms)
	heplifyDrops   atomic.Int64
	heplifyDropsOK atomic.Bool
	lastStatus     atomic.Int64

	connMu sync.Mutex
	conn   *esl.Conn

	// Dial is replaceable in tests (mock ESL).
	Dial func(ctx context.Context, c esl.Config) (*esl.Conn, error)
}

type rawEvent struct {
	ev *esl.Event
	at time.Time
}

// New builds an agent.
func New(cfg *config.Config, log *slog.Logger) (*Agent, error) {
	hm, err := hostmetrics.New(cfg.Host.Groups, cfg.Host.Mounts)
	if err != nil {
		return nil, err
	}
	q := queue.New(cfg.Queue.MaxEvents, cfg.Queue.MaxBytes)
	s, err := sender.New(sender.Config{URL: cfg.Server.URL, Token: cfg.Token, NodeID: cfg.NodeID,
		BatchSize: cfg.Server.BatchSize, FlushInterval: cfg.Server.FlushInterval, InFlight: cfg.Server.InFlight,
		Timeout: cfg.Server.Timeout, MaxRetries: cfg.Server.MaxRetries, CAFile: cfg.Server.CAFile, ServerName: cfg.Server.TLSServerName,
		InsecureHTTP: cfg.Server.AllowInsecureHTTP}, q, log)
	if err != nil {
		return nil, err
	}
	a := &Agent{cfg: cfg, log: log, Q: q, Sender: s, host: hm, start: time.Now(),
		norm: normalize.New(normalize.Config{NodeID: cfg.NodeID, AgentVersion: Version, TestTrafficVars: cfg.TestTrafficVars}),
		raw:  make(chan rawEvent, cfg.ESL.ReaderBuffer), Dial: esl.Dial}
	s.Extra = a.extraEvents
	s.OnExtraFailed = func(evs []event.Event) {
		for _, e := range evs {
			if e.EventType != "gap" {
				continue // agent_status is regenerated
			}
			var g queue.Gap
			if json.Unmarshal(e.Data, &g) == nil {
				q.MergeGap(&g)
			}
		}
	}
	return a, nil
}

// Run blocks until ctx is cancelled.
func (a *Agent) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	sctx, scancel := context.WithCancel(context.Background()) // sender outlives ctx for final flush
	run := func(f func()) { wg.Add(1); go func() { defer wg.Done(); f() }() }
	run(func() { a.eslLoop(ctx) })
	procDone := make(chan struct{})
	go func() { a.processLoop(); close(procDone) }()
	senderDone := make(chan struct{})
	go func() { a.Sender.Run(sctx); close(senderDone) }()
	run(func() { a.hostLoop(ctx) })
	if *a.cfg.Commands.Enabled {
		run(func() { a.commandLoop(ctx) })
	}
	if a.cfg.Heplify.StatsURL != "" {
		run(func() { a.heplifyLoop(ctx) })
	}
	run(func() { a.sweepLoop(ctx) })
	srv := a.healthServer()
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.log.Warn("health endpoint", "err", err.Error())
		}
	}()
	<-ctx.Done()
	wg.Wait()
	close(a.raw)
	<-procDone
	scancel()
	<-senderDone
	shctx, c := context.WithTimeout(context.Background(), time.Second)
	defer c()
	_ = srv.Shutdown(shctx)
	return nil
}

// eslLoop connects with backoff+jitter and runs the reader. The reader
// callback only hands raw events to a bounded channel; if that channel is
// full the event is counted as a reader drop (the socket is never slowed).
func (a *Agent) eslLoop(ctx context.Context) {
	backoff := a.cfg.ESL.BackoffMin
	for ctx.Err() == nil {
		c, err := a.Dial(ctx, esl.Config{Addr: a.cfg.ESL.Addr, Password: a.cfg.ESLPassword,
			Events: EventsSubscribed, Subclasses: a.cfg.ESL.Subclasses, ReadTimeout: a.cfg.ESL.ReadTimeout})
		if err != nil {
			a.log.Warn("esl connect failed", "addr", a.cfg.ESL.Addr, "err", err.Error())
			d := backoff/2 + time.Duration(mrand.Int64N(int64(backoff/2)+1))
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return
			}
			backoff = min(backoff*2, a.cfg.ESL.BackoffMax)
			continue
		}
		a.log.Info("esl connected", "addr", a.cfg.ESL.Addr)
		backoff = a.cfg.ESL.BackoffMin
		a.connMu.Lock()
		a.conn = c
		a.connMu.Unlock()
		a.connected.Store(true)
		err = c.Run(ctx, a.onRaw)
		a.connected.Store(false)
		a.connMu.Lock()
		a.conn = nil
		a.connMu.Unlock()
		if ctx.Err() != nil {
			return
		}
		a.reconnects.Add(1)
		a.log.Warn("esl disconnected", "err", err.Error())
	}
}

func (a *Agent) onRaw(ev *esl.Event) {
	select {
	case a.raw <- rawEvent{ev, time.Now()}:
	default:
		a.readerDrops.Add(1)
		a.countReceived("reader_drop:" + ev.Name())
	}
}

func (a *Agent) countReceived(t string) {
	v, _ := a.received.LoadOrStore(t, new(atomic.Int64))
	v.(*atomic.Int64).Add(1)
}

// processLoop normalizes and enqueues.
func (a *Agent) processLoop() {
	for r := range a.raw {
		e, ok := a.norm.Normalize(r.ev, r.at)
		if !ok {
			continue
		}
		a.countReceived(e.EventType)
		a.lastEventAt.Store(r.at.UnixNano())
		a.clockOffsetMs.Store(r.at.Sub(e.OccurredAt).Milliseconds())
		a.Q.Push(e, approxSize(&e))
	}
}

// Enqueue lets tests and internal producers enqueue a ready event.
func (a *Agent) Enqueue(e event.Event) { a.Q.Push(e, approxSize(&e)) }

func approxSize(e *event.Event) int { return 400 + len(e.Data) }

func (a *Agent) sweepLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.norm.Sweep()
		}
	}
}

func (a *Agent) systemEvent(etype string, data any) event.Event {
	now := time.Now().UTC()
	b, _ := json.Marshal(data)
	if len(b) > event.MaxDataBytes {
		b = []byte(`{"_truncated":true}`)
	}
	id := normalize.EventID(a.cfg.NodeID, "", etype, "", now.Format(time.RFC3339Nano))
	return event.Event{EventID: id, EventType: etype, Kind: event.KindOf(etype), EventVersion: 1,
		SchemaVersion: event.SchemaVersion, Source: "agent", AgentVersion: Version, NodeID: a.cfg.NodeID,
		OccurredAt: now, ReceivedAt: now, Data: b}
}

func (a *Agent) hostLoop(ctx context.Context) {
	t := time.NewTicker(a.cfg.Host.Interval)
	defer t.Stop()
	a.host.Collect() // prime rate counters
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.Enqueue(a.systemEvent("host_metrics", a.host.Collect()))
		}
	}
}

// FSStatus is the data of an fs_status event.
type FSStatus struct {
	Status   *fsstatus.Status    `json:"status,omitempty"`
	Channels *int64              `json:"channels,omitempty"`
	Entries  []fsstatus.Entry    `json:"entries,omitempty"`
	Gateways []*fsstatus.Gateway `json:"gateways,omitempty"`
	Profiles []*fsstatus.Profile `json:"profiles,omitempty"`
	Errors   []string            `json:"errors,omitempty"`
}

func (a *Agent) commandLoop(ctx context.Context) {
	t := time.NewTicker(a.cfg.Commands.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		a.connMu.Lock()
		c := a.conn
		a.connMu.Unlock()
		if c == nil {
			continue
		}
		a.Enqueue(a.systemEvent("fs_status", PollStatus(ctx, c, a.cfg.Commands.Profiles, a.cfg.Commands.Gateways)))
	}
}

// APIConn is the subset of esl.Conn used for polling.
type APIConn interface {
	Api(ctx context.Context, cmd string) (string, error)
}

// PollStatus runs the allowlisted read-only commands and parses them.
func PollStatus(ctx context.Context, c APIConn, profiles, gateways []string) FSStatus {
	var out FSStatus
	addErr := func(what string, err error) { out.Errors = append(out.Errors, what+": "+err.Error()) }
	if s, err := c.Api(ctx, "status"); err == nil {
		st := fsstatus.ParseStatus(s)
		out.Status = &st
	} else {
		addErr("status", err)
	}
	if s, err := c.Api(ctx, "show channels count"); err == nil {
		out.Channels = fsstatus.ParseChannelsCount(s)
	} else {
		addErr("show channels count", err)
	}
	if s, err := c.Api(ctx, "sofia xmlstatus"); err == nil {
		if es, perr := fsstatus.ParseSofiaXMLStatus(s); perr == nil {
			out.Entries = es
			if len(profiles) == 0 && len(gateways) == 0 {
				for _, e := range es {
					switch e.Kind {
					case "profile":
						profiles = append(profiles, e.Name)
					case "gateway":
						gateways = append(gateways, e.Name)
					}
				}
			}
		} else {
			addErr("sofia xmlstatus parse", perr)
		}
	} else {
		addErr("sofia xmlstatus", err)
	}
	for i, p := range profiles {
		if i >= 32 {
			break
		}
		if s, err := c.Api(ctx, "sofia xmlstatus profile "+p); err == nil {
			if pr, perr := fsstatus.ParseProfile(s); perr == nil {
				out.Profiles = append(out.Profiles, pr)
			}
		} else {
			addErr("profile "+p, err)
		}
	}
	for i, g := range gateways {
		if i >= 256 {
			break
		}
		if s, err := c.Api(ctx, "sofia xmlstatus gateway "+g); err == nil {
			if gw, perr := fsstatus.ParseGateway(s); perr == nil && gw.Name != "" {
				out.Gateways = append(out.Gateways, gw)
			}
		} else {
			addErr("gateway "+g, err)
		}
	}
	return out
}

// Status is the agent_status payload.
type Status struct {
	Connected       bool             `json:"connected"`
	Version         string           `json:"version"`
	UptimeSeconds   float64          `json:"uptime_seconds"`
	Received        map[string]int64 `json:"received"`
	Enqueued        map[string]int64 `json:"enqueued"`
	Sent            map[string]int64 `json:"sent"`
	Dropped         map[string]int64 `json:"dropped"`
	ReaderDrops     int64            `json:"reader_drops"`
	QueueDepth      int              `json:"queue_depth"`
	QueueBytes      int              `json:"queue_bytes"`
	QueueMaxEvents  int              `json:"queue_max_events"`
	QueueMaxBytes   int              `json:"queue_max_bytes"`
	Reconnects      int64            `json:"reconnects"`
	TransportErrors int64            `json:"transport_errors"`
	LastError       string           `json:"last_send_error,omitempty"` // why the latest send failed
	LastErrorAt     *time.Time       `json:"last_send_error_at,omitempty"`
	Retries         int64            `json:"retries"`
	LastEventAt     *time.Time       `json:"last_event_at"`
	ClockOffsetMs   *int64           `json:"clock_offset_ms"`
	LegCache        int              `json:"leg_cache"`
	HeplifyDrops    *int64           `json:"heplify_drops"`
}

// StatusSnapshot builds agent_status.
func (a *Agent) StatusSnapshot() Status {
	qs := a.Q.Snapshot()
	s := Status{Connected: a.connected.Load(), Version: Version, UptimeSeconds: time.Since(a.start).Seconds(),
		Received: map[string]int64{}, Enqueued: qs.Enqueued, Sent: a.Sender.Stats.SentTypes(), Dropped: qs.Dropped,
		ReaderDrops: a.readerDrops.Load(), QueueDepth: qs.Depth, QueueBytes: qs.Bytes,
		QueueMaxEvents: qs.MaxEvents, QueueMaxBytes: qs.MaxBytes, Reconnects: a.reconnects.Load(),
		TransportErrors: a.Sender.Stats.TransportErrors.Load(), Retries: a.Sender.Stats.Retries.Load(),
		LegCache: a.norm.Legs()}
	if m, at := a.Sender.Stats.LastError(); m != "" {
		s.LastError, s.LastErrorAt = m, &at
	}
	a.received.Range(func(k, v any) bool { s.Received[k.(string)] = v.(*atomic.Int64).Load(); return true })
	if t := a.lastEventAt.Load(); t > 0 {
		tt := time.Unix(0, t).UTC()
		s.LastEventAt = &tt
		o := a.clockOffsetMs.Load()
		s.ClockOffsetMs = &o
	}
	if a.heplifyDropsOK.Load() {
		d := a.heplifyDrops.Load()
		s.HeplifyDrops = &d
	}
	return s
}

// extraEvents is appended to each batch: one agent_status per batch at most
// every 10s, plus a gap event when drops happened.
func (a *Agent) extraEvents() []event.Event {
	var out []event.Event
	if g := a.Q.TakeGap(); g != nil {
		out = append(out, a.systemEvent("gap", g))
	}
	now := time.Now().UnixNano()
	if prev := a.lastStatus.Load(); now-prev >= int64(10*time.Second) && a.lastStatus.CompareAndSwap(prev, now) {
		out = append(out, a.systemEvent("agent_status", a.StatusSnapshot()))
	}
	return out
}

func (a *Agent) healthServer() *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(a.StatusSnapshot())
	})
	return &http.Server{Addr: a.cfg.Health.Listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
}
