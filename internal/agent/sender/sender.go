// Package sender drains the queue in batches and POSTs them (gzip JSON) to
// the ingestion server. At-least-once: a batch is removed from memory only
// after the server acknowledged it; retries reuse the same batch_id and
// event_ids. No disk spool.
package sender

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	mrand "math/rand/v2"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pumper/monitoring/internal/agent/queue"
	"github.com/pumper/monitoring/internal/event"
)

// Config of the sender.
type Config struct {
	URL           string // https://monitor.example.com/api/v1/ingest/events
	Token         string // bearer token, never logged
	NodeID        string
	BatchSize     int           // default 500
	FlushInterval time.Duration // default 1s
	InFlight      int           // default 4
	Timeout       time.Duration // default 5s
	MaxRetries    int           // per batch attempt cycle, default 8; afterwards requeued
	BackoffBase   time.Duration // default 200ms
	BackoffMax    time.Duration // default 10s
	CAFile        string        // optional custom CA
	ServerName    string        // optional TLS server name (when URL uses an IP address)
	InsecureHTTP  bool          // allow http:// (tests only)
}

func (c *Config) defaults() {
	if c.BatchSize == 0 {
		c.BatchSize = 500
	}
	if c.FlushInterval == 0 {
		c.FlushInterval = time.Second
	}
	if c.InFlight == 0 {
		c.InFlight = 4
	}
	if c.Timeout == 0 {
		c.Timeout = 5 * time.Second
	}
	if c.MaxRetries == 0 {
		c.MaxRetries = 8
	}
	if c.BackoffBase == 0 {
		c.BackoffBase = 200 * time.Millisecond
	}
	if c.BackoffMax == 0 {
		c.BackoffMax = 10 * time.Second
	}
}

// Stats counters.
type Stats struct {
	Sent            atomic.Int64 // events acknowledged by server
	Rejected        atomic.Int64 // events the server rejected (validation)
	Batches         atomic.Int64
	TransportErrors atomic.Int64
	Retries         atomic.Int64
	LastSuccess     atomic.Int64 // unix nano
	SentByType      sync.Map     // string -> *atomic.Int64
	lastError       atomic.Value // string: the latest send error (no credentials), for diagnosis
	lastErrorAt     atomic.Int64 // unix nano
}

// setError remembers why the latest send failed. Errors from net/http carry
// the URL and the network reason ("no such host", "certificate signed by
// unknown authority", "status 401") but never request headers.
func (s *Stats) setError(err error) {
	msg := err.Error()
	if len(msg) > 300 {
		msg = msg[:300]
	}
	s.lastError.Store(msg)
	s.lastErrorAt.Store(time.Now().UnixNano())
}

// LastError returns the latest send error and when it happened.
func (s *Stats) LastError() (string, time.Time) {
	m, _ := s.lastError.Load().(string)
	if m == "" {
		return "", time.Time{}
	}
	return m, time.Unix(0, s.lastErrorAt.Load()).UTC()
}

func (s *Stats) addType(t string) {
	v, _ := s.SentByType.LoadOrStore(t, new(atomic.Int64))
	v.(*atomic.Int64).Add(1)
}

// SentTypes returns a copy of per-type sent counters.
func (s *Stats) SentTypes() map[string]int64 {
	m := map[string]int64{}
	s.SentByType.Range(func(k, v any) bool { m[k.(string)] = v.(*atomic.Int64).Load(); return true })
	return m
}

// Sender drains q.
type Sender struct {
	cfg    Config
	q      *queue.Queue
	client *http.Client
	log    *slog.Logger
	Stats  Stats
	// Extra returns events (agent_status, gap) to append to the next batch.
	Extra func() []event.Event
	// OnExtraFailed is called with extra events of a batch that could not be
	// delivered (gap records must be merged back, not lost).
	OnExtraFailed func([]event.Event)
}

// New builds a sender.
func New(cfg Config, q *queue.Queue, log *slog.Logger) (*Sender, error) {
	cfg.defaults()
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: cfg.ServerName}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("sender: no certificates in CA file")
		}
		tlsCfg.RootCAs = pool
	}
	if !cfg.InsecureHTTP && len(cfg.URL) >= 7 && cfg.URL[:7] == "http://" {
		return nil, errors.New("sender: plain http not allowed (TLS required)")
	}
	tr := &http.Transport{TLSClientConfig: tlsCfg, MaxIdleConnsPerHost: cfg.InFlight,
		IdleConnTimeout: 90 * time.Second, ForceAttemptHTTP2: true}
	return &Sender{cfg: cfg, q: q, log: log,
		client: &http.Client{Transport: tr, Timeout: cfg.Timeout}}, nil
}

// SetTransport replaces the HTTP transport (tests).
func (s *Sender) SetTransport(rt http.RoundTripper) { s.client.Transport = rt }

// Run drains until ctx is cancelled. On cancellation it makes one final
// best-effort flush bounded by the HTTP timeout.
func (s *Sender) Run(ctx context.Context) {
	sem := make(chan struct{}, s.cfg.InFlight)
	var wg sync.WaitGroup
	t := time.NewTicker(s.cfg.FlushInterval)
	defer t.Stop()
	for {
		full := s.q.Len() >= s.cfg.BatchSize
		if !full {
			select {
			case <-ctx.Done():
				wg.Wait()
				s.finalFlush()
				return
			case <-t.C:
			case <-s.q.Wait():
				if s.q.Len() < s.cfg.BatchSize {
					continue
				}
			}
		}
		items := s.q.PopBatch(s.cfg.BatchSize)
		extra := s.extra()
		if len(items) == 0 && len(extra) == 0 {
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			s.q.Requeue(items)
			s.requeueExtra(extra)
			wg.Wait()
			s.finalFlush()
			return
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if err := s.sendWithRetry(ctx, items, extra); err != nil {
				s.q.Requeue(items)
				s.requeueExtra(extra)
			}
		}()
	}
}

func (s *Sender) extra() []event.Event {
	if s.Extra == nil {
		return nil
	}
	return s.Extra()
}

func (s *Sender) requeueExtra(ex []event.Event) {
	if s.OnExtraFailed != nil && len(ex) > 0 {
		s.OnExtraFailed(ex)
	}
}

func (s *Sender) finalFlush() {
	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.Timeout)
	defer cancel()
	for i := 0; i < 20 && s.q.Len() > 0; i++ {
		items := s.q.PopBatch(s.cfg.BatchSize)
		ex := s.extra()
		if err := s.post(ctx, newBatchID(), items, ex); err != nil {
			s.q.Requeue(items)
			s.requeueExtra(ex)
			return
		}
	}
}

func newBatchID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Sender) sendWithRetry(ctx context.Context, items []queue.Item, extra []event.Event) error {
	id := newBatchID()
	var err error
	for attempt := 0; attempt <= s.cfg.MaxRetries; attempt++ {
		if attempt > 0 {
			s.Stats.Retries.Add(1)
			d := backoff(s.cfg.BackoffBase, s.cfg.BackoffMax, attempt)
			select {
			case <-time.After(d):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		err = s.post(ctx, id, items, extra)
		if err == nil {
			return nil
		}
		var pe permanentError
		if errors.As(err, &pe) {
			s.log.Warn("batch permanently rejected; dropping", "err", err.Error(), "events", len(items))
			return nil
		}
		s.Stats.TransportErrors.Add(1)
		if ctx.Err() == nil { // a send aborted by shutdown says nothing about the server
			s.Stats.setError(err)
		}
	}
	return err
}

func backoff(base, max time.Duration, attempt int) time.Duration {
	d := float64(base) * math.Pow(2, float64(attempt-1))
	if d > float64(max) {
		d = float64(max)
	}
	return time.Duration(d/2 + mrand.Float64()*d/2) // equal jitter
}

type permanentError struct{ msg string }

func (p permanentError) Error() string { return p.msg }

func (s *Sender) post(ctx context.Context, batchID string, items []queue.Item, extra []event.Event) error {
	b := event.Batch{BatchID: batchID, NodeID: s.cfg.NodeID, SentAt: time.Now().UTC(),
		Events: make([]event.Event, 0, len(items)+len(extra))}
	for _, it := range items {
		b.Events = append(b.Events, it.Ev)
	}
	b.Events = append(b.Events, extra...)
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err := json.NewEncoder(zw).Encode(&b); err != nil {
		return permanentError{err.Error()}
	}
	zw.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.URL, &buf)
	if err != nil {
		return permanentError{err.Error()}
	}
	if s.cfg.ServerName != "" {
		req.Host = s.cfg.ServerName // virtual-host routing at the reverse proxy
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Authorization", "Bearer "+s.cfg.Token)
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch resp.StatusCode {
	case http.StatusOK, http.StatusMultiStatus:
		// A 2xx without a well-formed ingest response (empty body from a
		// misbehaving proxy, truncated reply) is NOT a delivery: retry with
		// the same batch_id; the server's replay window makes that safe.
		var r event.IngestResponse
		if err := json.Unmarshal(body, &r); err != nil || r.Status == "" ||
			(r.Status != "duplicate_batch" && r.Accepted+r.Duplicate+r.Rejected != len(b.Events)) {
			return fmt.Errorf("sender: status %d without a valid ingest response", resp.StatusCode)
		}
		s.Stats.Batches.Add(1)
		s.Stats.Sent.Add(int64(r.Accepted + r.Duplicate))
		s.Stats.Rejected.Add(int64(r.Rejected))
		if r.Status == "duplicate_batch" {
			s.Stats.Sent.Add(int64(len(b.Events)))
		}
		for _, e := range b.Events {
			s.Stats.addType(e.EventType)
		}
		s.Stats.LastSuccess.Store(time.Now().UnixNano())
		return nil
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return permanentError{fmt.Sprintf("status %d", resp.StatusCode)}
	default: // 401/403 (token may be rotated), 429, 5xx: retry
		return fmt.Errorf("sender: status %d", resp.StatusCode)
	}
}
