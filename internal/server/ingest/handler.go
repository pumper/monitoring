// Package ingest implements POST /api/v1/ingest/events: per-agent bearer
// tokens, size limit, per-agent rate limit, per-event validation, batch
// replay window, partial-success response, ack only after JetStream publish.
package ingest

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/pumper/monitoring/internal/event"
	"github.com/pumper/monitoring/internal/server/bus"
)

// Publisher publishes one message with a dedup id (JetStream Nats-Msg-Id).
type Publisher interface {
	PublishAsync(subject string, data []byte, msgID string) (jetstream.PubAckFuture, error)
}

// JSPublisher adapts jetstream.JetStream.
type JSPublisher struct{ JS jetstream.JetStream }

// PublishAsync publishes with the event id as message id.
func (p JSPublisher) PublishAsync(subject string, data []byte, msgID string) (jetstream.PubAckFuture, error) {
	return p.JS.PublishMsgAsync(&nats.Msg{Subject: subject, Data: data, Header: nats.Header{"Nats-Msg-Id": []string{msgID}}})
}

// Config of the handler.
type Config struct {
	MaxBodyBytes      int64         // compressed, default 8 MiB
	MaxDecodedBytes   int64         // default 64 MiB
	MaxEventsPerBatch int           // default 5000
	RatePerSecond     float64       // events per second per agent, default 20000
	Burst             float64       // default 2 * RatePerSecond
	ReplayWindow      time.Duration // remembered batch ids, default 30m
	PublishTimeout    time.Duration // default 5s
}

func (c *Config) defaults() {
	if c.MaxBodyBytes == 0 {
		c.MaxBodyBytes = 8 << 20
	}
	if c.MaxDecodedBytes == 0 {
		c.MaxDecodedBytes = 64 << 20
	}
	if c.MaxEventsPerBatch == 0 {
		c.MaxEventsPerBatch = 5000
	}
	if c.RatePerSecond == 0 {
		c.RatePerSecond = 20000
	}
	if c.Burst == 0 {
		c.Burst = 2 * c.RatePerSecond
	}
	if c.ReplayWindow == 0 {
		c.ReplayWindow = 30 * time.Minute
	}
	if c.PublishTimeout == 0 {
		c.PublishTimeout = 5 * time.Second
	}
}

// Handler is the ingestion endpoint.
type Handler struct {
	cfg    Config
	tokens *Tokens
	pub    Publisher
	log    *slog.Logger
	now    func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	batches map[string]batchRecord // "node/batch" -> record
	order   []batchKey

	m metrics
}

type bucket struct {
	tokens float64
	last   time.Time
}

type batchRecord struct {
	at   time.Time
	resp event.IngestResponse
}

type batchKey struct {
	key string
	at  time.Time
}

type metrics struct {
	requests  *prometheus.CounterVec // node, code
	events    *prometheus.CounterVec // node, result
	pubErrors prometheus.Counter
	latency   prometheus.Histogram
}

// New builds the handler and registers metrics on reg.
func New(cfg Config, tokens *Tokens, pub Publisher, log *slog.Logger, reg prometheus.Registerer) *Handler {
	cfg.defaults()
	h := &Handler{cfg: cfg, tokens: tokens, pub: pub, log: log, now: time.Now,
		buckets: map[string]*bucket{}, batches: map[string]batchRecord{}}
	h.m.requests = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "monitoring_ingest_requests_total",
		Help: "Ingest HTTP requests by node and status code."}, []string{"node_id", "code"})
	h.m.events = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "monitoring_ingest_events_total",
		Help: "Ingested events by node and result (accepted, rejected, duplicate)."}, []string{"node_id", "result"})
	h.m.pubErrors = prometheus.NewCounter(prometheus.CounterOpts{Name: "monitoring_ingest_publish_errors_total",
		Help: "JetStream publish failures."})
	h.m.latency = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "monitoring_ingest_request_seconds",
		Help: "Ingest request latency.", Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5}})
	if reg != nil {
		reg.MustRegister(h.m.requests, h.m.events, h.m.pubErrors, h.m.latency)
	}
	return h
}

func (h *Handler) reply(w http.ResponseWriter, node string, code int, resp any) {
	h.m.requests.WithLabelValues(labelNode(node), fmt.Sprint(code)).Inc()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(resp)
}

// labelNode bounds the label to authenticated node ids.
func labelNode(n string) string {
	if n == "" {
		return "unauthenticated"
	}
	return n
}

func (h *Handler) allow(node string, n int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	b := h.buckets[node]
	if b == nil {
		b = &bucket{tokens: h.cfg.Burst, last: now}
		h.buckets[node] = b
	}
	b.tokens = min(h.cfg.Burst, b.tokens+now.Sub(b.last).Seconds()*h.cfg.RatePerSecond)
	b.last = now
	if b.tokens < float64(n) {
		return false
	}
	b.tokens -= float64(n)
	return true
}

func (h *Handler) seenBatch(key string) (event.IngestResponse, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cut := h.now().Add(-h.cfg.ReplayWindow)
	for len(h.order) > 0 && h.order[0].at.Before(cut) {
		delete(h.batches, h.order[0].key)
		h.order = h.order[1:]
	}
	r, ok := h.batches[key]
	return r.resp, ok
}

func (h *Handler) rememberBatch(key string, resp event.IngestResponse) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	h.batches[key] = batchRecord{at: now, resp: resp}
	h.order = append(h.order, batchKey{key, now})
}

// ServeHTTP handles one batch.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	defer func() { h.m.latency.Observe(time.Since(start).Seconds()) }()
	if r.Method != http.MethodPost {
		h.reply(w, "", http.StatusMethodNotAllowed, map[string]string{"error": "POST only"})
		return
	}
	auth := r.Header.Get("Authorization")
	tok, ok := strings.CutPrefix(auth, "Bearer ")
	node, authed := "", false
	if ok {
		node, authed = h.tokens.Authenticate(tok)
	}
	if !authed {
		h.reply(w, "", http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	body := http.MaxBytesReader(w, r.Body, h.cfg.MaxBodyBytes)
	var rd io.Reader = body
	if r.Header.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(body)
		if err != nil {
			h.reply(w, node, http.StatusBadRequest, map[string]string{"error": "bad gzip"})
			return
		}
		defer zr.Close()
		rd = zr
	}
	rd = io.LimitReader(rd, h.cfg.MaxDecodedBytes+1)
	raw, err := io.ReadAll(rd)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			h.reply(w, node, http.StatusRequestEntityTooLarge, map[string]string{"error": "body too large"})
			return
		}
		h.reply(w, node, http.StatusBadRequest, map[string]string{"error": "read error"})
		return
	}
	if int64(len(raw)) > h.cfg.MaxDecodedBytes {
		h.reply(w, node, http.StatusRequestEntityTooLarge, map[string]string{"error": "decoded body too large"})
		return
	}
	var b event.Batch
	if err := json.Unmarshal(raw, &b); err != nil {
		h.reply(w, node, http.StatusBadRequest, map[string]string{"error": "invalid JSON"})
		return
	}
	if b.NodeID != node {
		h.reply(w, node, http.StatusForbidden, map[string]string{"error": "node_id does not match token"})
		return
	}
	if len(b.BatchID) < 8 || len(b.BatchID) > 64 || len(b.Events) > h.cfg.MaxEventsPerBatch {
		h.reply(w, node, http.StatusBadRequest, map[string]string{"error": "invalid batch_id or too many events"})
		return
	}
	key := node + "/" + b.BatchID
	if prev, dup := h.seenBatch(key); dup {
		prev.Status = "duplicate_batch"
		h.m.events.WithLabelValues(node, "duplicate").Add(float64(len(b.Events)))
		h.reply(w, node, http.StatusOK, prev)
		return
	}
	if !h.allow(node, len(b.Events)) {
		w.Header().Set("Retry-After", "1")
		h.reply(w, node, http.StatusTooManyRequests, map[string]string{"error": "rate limited"})
		return
	}
	resp, code := h.publish(r.Context(), node, b.Events)
	if code == http.StatusOK || code == http.StatusMultiStatus {
		h.rememberBatch(key, resp)
	}
	h.reply(w, node, code, resp)
}

func (h *Handler) publish(ctx context.Context, node string, evs []event.Event) (event.IngestResponse, int) {
	resp := event.IngestResponse{}
	now := h.now()
	type pending struct {
		f   jetstream.PubAckFuture
		idx int
	}
	var futs []pending
	for i := range evs {
		e := &evs[i]
		if e.NodeID != node {
			resp.Rejected++
			resp.AddErr(i, "node_id mismatch")
			continue
		}
		if err := e.Validate(now); err != nil {
			resp.Rejected++
			resp.AddErr(i, err.Error())
			continue
		}
		data, err := json.Marshal(e)
		if err != nil {
			resp.Rejected++
			continue
		}
		f, err := h.pub.PublishAsync(bus.SubjectFor(e.Kind), data, e.EventID)
		if err != nil {
			h.m.pubErrors.Inc()
			h.log.Warn("jetstream publish failed", "err", err.Error())
			return event.IngestResponse{Status: "unavailable"}, http.StatusServiceUnavailable
		}
		futs = append(futs, pending{f, i})
	}
	t := time.NewTimer(h.cfg.PublishTimeout)
	defer t.Stop()
	for _, p := range futs {
		select {
		case ack := <-p.f.Ok():
			if ack.Duplicate {
				resp.Duplicate++
			} else {
				resp.Accepted++
			}
		case err := <-p.f.Err():
			h.m.pubErrors.Inc()
			h.log.Warn("jetstream publish not acknowledged", "err", err.Error())
			return event.IngestResponse{Status: "unavailable"}, http.StatusServiceUnavailable
		case <-t.C:
			h.m.pubErrors.Inc()
			return event.IngestResponse{Status: "unavailable"}, http.StatusServiceUnavailable
		case <-ctx.Done():
			return event.IngestResponse{Status: "cancelled"}, http.StatusServiceUnavailable
		}
	}
	h.m.events.WithLabelValues(node, "accepted").Add(float64(resp.Accepted))
	h.m.events.WithLabelValues(node, "rejected").Add(float64(resp.Rejected))
	h.m.events.WithLabelValues(node, "duplicate").Add(float64(resp.Duplicate))
	resp.Status = "ok"
	code := http.StatusOK
	if resp.Rejected > 0 {
		resp.Status = "partial"
		code = http.StatusMultiStatus
		if resp.Accepted+resp.Duplicate == 0 && len(evs) > 0 {
			resp.Status = "rejected"
			code = http.StatusOK // permanent: retrying would not help, so the agent must not retry
		}
	}
	return resp, code
}
