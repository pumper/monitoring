// Package pipeline assembles the real server path for tests: HTTPS ingestion
// (httptest TLS server) -> embedded JetStream -> processor -> PostgreSQL
// (docker), plus an agent wired to a mock ESL. Test-only.
package pipeline

import (
	"context"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/pumper/monitoring/internal/agent"
	"github.com/pumper/monitoring/internal/agent/config"
	"github.com/pumper/monitoring/internal/kpi"
	"github.com/pumper/monitoring/internal/server/bus"
	"github.com/pumper/monitoring/internal/server/db"
	"github.com/pumper/monitoring/internal/server/ingest"
	"github.com/pumper/monitoring/internal/server/processor"
	"github.com/pumper/monitoring/internal/testutil/mockesl"
	"github.com/pumper/monitoring/internal/testutil/testenv"
)

// Env is a running pipeline.
type Env struct {
	T        testing.TB
	Pool     *pgxpool.Pool
	DSN      string
	NATS     *natsserver.Server
	NC       *nats.Conn
	JS       jetstream.JetStream
	Ingest   *httptest.Server
	Handler  *ingest.Handler
	Proc     *processor.Processor
	ESL      *mockesl.Server
	Agent    *agent.Agent
	KPI      *kpi.Config
	CAFile   string
	Token    string
	Node     string
	ingestUp sync.Mutex
	down     bool
	hang     bool
	unhang   chan struct{}
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	procCtx  context.Context
	stopProc context.CancelFunc
}

// Options for Start.
type Options struct {
	QueueMaxEvents int
	QueueMaxBytes  int
	BatchSize      int
	FlushInterval  time.Duration
	KPI            *kpi.Config
	NoAgent        bool
	Settle         time.Duration
}

// Start brings up everything. Requires docker (postgres).
func Start(t testing.TB, o Options) *Env {
	t.Helper()
	testenv.RequireIntegration(t)
	e := &Env{T: t, Token: "test-token-0123456789abcdef", Node: "pbx-test"}
	e.Pool, e.DSN, _ = testenv.StartPostgres(t)
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	t.Cleanup(e.Stop)
	if err := db.Migrate(ctx, e.Pool); err != nil {
		t.Fatal(err)
	}
	var url string
	e.NATS, url = testenv.StartNATS(t)
	var err error
	e.NC, e.JS, err = bus.Connect(ctx, bus.Config{URL: url, MaxBytes: 2 << 30}, "test")
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	if os.Getenv("PIPELINE_LOG") == "1" {
		log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	e.Handler = ingest.New(ingest.Config{RatePerSecond: 1e6}, ingest.NewStaticTokens(map[string]string{e.Node: e.Token}),
		ingest.JSPublisher{JS: e.JS}, log, prometheus.NewRegistry())
	mux := http.NewServeMux()
	mux.Handle("/api/v1/ingest/events", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.ingestUp.Lock()
		d, h, rel := e.down, e.hang, e.unhang
		e.ingestUp.Unlock()
		if h {
			// Accept the connection and never answer (blackholed server)
			// until the client gives up or the hang is lifted.
			select {
			case <-r.Context().Done():
			case <-rel:
			}
			panic(http.ErrAbortHandler) // drop the connection, never a response
		}
		if d {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		e.Handler.ServeHTTP(w, r)
	}))
	e.Ingest = httptest.NewTLSServer(mux)
	ca := e.Ingest.Certificate()
	e.CAFile = filepath.Join(t.TempDir(), "ca.pem")
	_ = os.WriteFile(e.CAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw}), 0o600)
	e.KPI = o.KPI
	if e.KPI == nil {
		e.KPI = kpi.DefaultConfig()
	}
	settle := o.Settle
	if settle == 0 {
		settle = 500 * time.Millisecond
	}
	e.Proc = processor.New(processor.Config{Settle: settle, FinalizeEvery: 200 * time.Millisecond,
		Retention: db.Retention{RawEvents: 30 * 24 * time.Hour, Legs: 30 * 24 * time.Hour, Slots5m: 3650 * 24 * time.Hour,
			SlotsHour: 3650 * 24 * time.Hour, SlotsDay: 3650 * 24 * time.Hour, SipSources: 24 * time.Hour, Samples: 3650 * 24 * time.Hour}},
		&processor.Store{Pool: e.Pool}, e.KPI, e.JS, log, prometheus.NewRegistry())
	e.StartProcessor()
	if !o.NoAgent {
		e.ESL, err = mockesl.Start("pw")
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("ESL_PASSWORD", "pw")
		t.Setenv("MONITORING_AGENT_TOKEN", e.Token)
		qe, qb := o.QueueMaxEvents, o.QueueMaxBytes
		if qe == 0 {
			qe = 200000
		}
		if qb == 0 {
			qb = 256 << 20
		}
		bs := o.BatchSize
		if bs == 0 {
			bs = 500
		}
		fi := o.FlushInterval
		if fi == 0 {
			fi = 200 * time.Millisecond
		}
		y := "node_id: " + e.Node + "\nesl:\n  addr: " + e.ESL.Addr() + "\n  backoff_min: 20ms\n  backoff_max: 200ms\n  reader_buffer: 65536\nserver:\n  url: " +
			e.Ingest.URL + "/api/v1/ingest/events\n  ca_file: " + e.CAFile + "\n  batch_size: " + itoa(bs) + "\n  flush_interval: " + fi.String() +
			"\n  max_retries: 3\nqueue:\n  max_events: " + itoa(qe) + "\n  max_bytes: " + itoa(qb) +
			"\ncommands:\n  enabled: false\nhost:\n  interval: 1h\nhealth:\n  listen: 127.0.0.1:0\n"
		cfg, err := config.Parse([]byte(y))
		if err != nil {
			t.Fatal(err)
		}
		e.Agent, err = agent.New(cfg, log)
		if err != nil {
			t.Fatal(err)
		}
		e.wg.Add(1)
		go func() { defer e.wg.Done(); _ = e.Agent.Run(ctx) }()
		deadline := time.Now().Add(10 * time.Second)
		for e.ESL.Connected() == 0 {
			if time.Now().After(deadline) {
				t.Fatal("agent did not connect to mock ESL")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	return e
}

func itoa(n int) string { return strconv.Itoa(n) }

// StartProcessor (re)starts the processor loop.
func (e *Env) StartProcessor() {
	e.procCtx, e.stopProc = context.WithCancel(context.Background())
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		for e.procCtx.Err() == nil {
			if err := e.Proc.Run(e.procCtx); err != nil && e.procCtx.Err() == nil {
				e.T.Logf("processor: %v", err)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
}

// StopProcessor stops the processor loop.
func (e *Env) StopProcessor() { e.stopProc() }

// SetIngestDown simulates the monitoring server being unavailable.
func (e *Env) SetIngestDown(d bool) {
	e.ingestUp.Lock()
	e.down = d
	e.ingestUp.Unlock()
}

// SetIngestHang makes the server accept requests and never answer them,
// until the client gives up (blackholed server, TCP accepted).
func (e *Env) SetIngestHang(h bool) {
	e.ingestUp.Lock()
	defer e.ingestUp.Unlock()
	if h && !e.hang {
		e.unhang = make(chan struct{})
	}
	if !h && e.hang {
		close(e.unhang)
	}
	e.hang = h
}

// Stop tears everything down.
func (e *Env) Stop() {
	if e.cancel == nil {
		return
	}
	e.cancel()
	if e.stopProc != nil {
		e.stopProc()
	}
	e.wg.Wait()
	if e.ESL != nil {
		e.ESL.Close()
	}
	if e.Ingest != nil {
		e.SetIngestHang(false)
		e.Ingest.CloseClientConnections()
		e.Ingest.Close()
	}
	if e.NC != nil {
		e.NC.Close()
	}
	e.cancel = nil
}

// Count returns a count(*) from SQL.
func (e *Env) Count(sql string, args ...any) int64 {
	var n int64
	if err := e.Pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.T.Fatalf("%s: %v", sql, err)
	}
	return n
}

// WaitFor polls until f is true or timeout.
func (e *Env) WaitFor(timeout time.Duration, what string, f func() bool) {
	e.T.Helper()
	deadline := time.Now().Add(timeout)
	for !f() {
		if time.Now().After(deadline) {
			e.T.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
