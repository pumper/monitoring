package sender

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/agent/queue"
	"github.com/pumper/monitoring/internal/event"
)

type fakeServer struct {
	mu       sync.Mutex
	failNext atomic.Int32
	emptyOK  atomic.Int32 // answer 200 with an empty body this many times
	status   atomic.Int32
	batches  map[string][]string // batch id -> event ids
	events   map[string]int
	auth     []string
}

func newFake() *fakeServer {
	f := &fakeServer{batches: map[string][]string{}, events: map[string]int{}}
	f.status.Store(200)
	return f
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.failNext.Load() > 0 {
		f.failNext.Add(-1)
		w.WriteHeader(503)
		return
	}
	if f.emptyOK.Load() > 0 {
		f.emptyOK.Add(-1)
		w.WriteHeader(200)
		return
	}
	if s := f.status.Load(); s != 200 {
		w.WriteHeader(int(s))
		return
	}
	zr, err := gzip.NewReader(r.Body)
	if err != nil {
		w.WriteHeader(400)
		return
	}
	b, _ := io.ReadAll(zr)
	var batch event.Batch
	if err := json.Unmarshal(b, &batch); err != nil {
		w.WriteHeader(400)
		return
	}
	f.mu.Lock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	for _, e := range batch.Events {
		f.batches[batch.BatchID] = append(f.batches[batch.BatchID], e.EventID)
		f.events[e.EventID]++
	}
	f.mu.Unlock()
	_ = json.NewEncoder(w).Encode(event.IngestResponse{Status: "ok", Accepted: len(batch.Events)})
}

func (f *fakeServer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

func mk(t string, i int) event.Event {
	return event.Event{EventID: t + "-" + time.Unix(int64(i), 0).Format("150405") + "-" + string(rune('a'+i%26)) + itoa(i), EventType: t, OccurredAt: time.Unix(int64(i), 0)}
}

func itoa(i int) string {
	return string([]byte{byte('0' + i/1000%10), byte('0' + i/100%10), byte('0' + i/10%10), byte('0' + i%10)})
}

func TestBatchingRetryAndSameIDs(t *testing.T) {
	f := newFake()
	srv := httptest.NewServer(f)
	defer srv.Close()
	q := queue.New(100000, 1<<30)
	s, err := New(Config{URL: srv.URL, Token: "tok", NodeID: "n", BatchSize: 50, FlushInterval: 20 * time.Millisecond,
		InsecureHTTP: true, BackoffBase: 5 * time.Millisecond, BackoffMax: 20 * time.Millisecond}, q, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	f.failNext.Store(3)
	for i := 0; i < 1000; i++ {
		q.Push(mk("CHANNEL_CREATE", i), 100)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for f.count() < 1000 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if f.count() != 1000 {
		t.Fatalf("delivered %d", f.count())
	}
	if s.Stats.Retries.Load() < 3 {
		t.Fatalf("retries %d", s.Stats.Retries.Load())
	}
	for bid, ids := range f.batches {
		if len(ids) > 50 {
			t.Fatalf("batch %s has %d events", bid, len(ids))
		}
	}
	for _, a := range f.auth {
		if a != "Bearer tok" {
			t.Fatal("auth header")
		}
	}
}

func TestServerDownKeepsEventsQueued(t *testing.T) {
	f := newFake()
	f.status.Store(503)
	srv := httptest.NewServer(f)
	defer srv.Close()
	q := queue.New(1000, 1<<30)
	s, _ := New(Config{URL: srv.URL, NodeID: "n", BatchSize: 10, FlushInterval: 10 * time.Millisecond, InsecureHTTP: true,
		MaxRetries: 1, BackoffBase: time.Millisecond, BackoffMax: 2 * time.Millisecond}, q, slog.New(slog.DiscardHandler))
	for i := 0; i < 100; i++ {
		q.Push(mk("CHANNEL_HANGUP_COMPLETE", i), 10)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	s.Run(ctx)
	if q.Len() != 100 {
		t.Fatalf("queue %d, events lost while server down", q.Len())
	}
	if s.Stats.TransportErrors.Load() == 0 {
		t.Fatal("no transport errors counted")
	}
	// Server recovers: all delivered.
	f.status.Store(200)
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() {
		for f.count() < 100 {
			time.Sleep(5 * time.Millisecond)
		}
		cancel2()
	}()
	s.Run(ctx2)
	if f.count() != 100 {
		t.Fatalf("delivered %d", f.count())
	}
}

// A 200 without a valid ingest response is not a delivery (it used to be
// counted as sent, which silently lost the batch).
func TestEmpty200IsRetried(t *testing.T) {
	f := newFake()
	f.emptyOK.Store(3)
	srv := httptest.NewServer(f)
	defer srv.Close()
	q := queue.New(1000, 1<<30)
	s, _ := New(Config{URL: srv.URL, NodeID: "n", BatchSize: 50, FlushInterval: 10 * time.Millisecond, InsecureHTTP: true,
		MaxRetries: 5, BackoffBase: time.Millisecond, BackoffMax: 2 * time.Millisecond}, q, slog.New(slog.DiscardHandler))
	for i := 0; i < 50; i++ {
		q.Push(mk("CHANNEL_HANGUP_COMPLETE", i), 10)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for f.count() < 50 {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	s.Run(ctx)
	if f.count() != 50 || s.Stats.TransportErrors.Load() < 3 {
		t.Fatalf("delivered %d, transport errors %d", f.count(), s.Stats.TransportErrors.Load())
	}
}

func TestPlainHTTPRefused(t *testing.T) {
	if _, err := New(Config{URL: "http://x/api"}, queue.New(10, 10), slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("plain http accepted")
	}
}

func TestBackoffBounded(t *testing.T) {
	for a := 1; a < 30; a++ {
		d := backoff(100*time.Millisecond, time.Second, a)
		if d > time.Second || d < 50*time.Millisecond {
			t.Fatalf("attempt %d: %v", a, d)
		}
	}
}

// The latest failure reason is kept for the health endpoint, without credentials.
func TestLastErrorRecorded(t *testing.T) {
	f := newFake()
	f.status.Store(401)
	srv := httptest.NewServer(f)
	defer srv.Close()
	q := queue.New(100, 1<<20)
	s, _ := New(Config{URL: srv.URL, NodeID: "n", Token: "SECRET-TOKEN-VALUE", BatchSize: 5, FlushInterval: 10 * time.Millisecond, InsecureHTTP: true,
		MaxRetries: 1, BackoffBase: time.Millisecond, BackoffMax: 2 * time.Millisecond}, q, slog.New(slog.DiscardHandler))
	for i := 0; i < 5; i++ {
		q.Push(mk("CHANNEL_HANGUP_COMPLETE", i), 10)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	s.Run(ctx)
	msg, at := s.Stats.LastError()
	if !strings.Contains(msg, "status 401") || at.IsZero() {
		t.Fatalf("last error %q at %v", msg, at)
	}
	if strings.Contains(msg, "SECRET-TOKEN-VALUE") {
		t.Fatal("token leaked into the error")
	}
}
