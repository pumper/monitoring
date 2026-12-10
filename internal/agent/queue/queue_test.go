package queue

import (
	"fmt"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/event"
)

func ev(t string, i int) event.Event {
	return event.Event{EventID: fmt.Sprintf("%s-%d", t, i), EventType: t, OccurredAt: time.Unix(int64(i), 0)}
}

func TestPriorityDropOrder(t *testing.T) {
	q := New(10, 1<<30)
	for i := 0; i < 4; i++ {
		q.Push(ev("CHANNEL_PROGRESS", i), 10)
		q.Push(ev("CHANNEL_CREATE", i), 10)
	}
	q.Push(ev("CHANNEL_HANGUP_COMPLETE", 0), 10)
	q.Push(ev("CHANNEL_HANGUP_COMPLETE", 1), 10)
	// Full (10). Push 6 HANGUP_COMPLETE: evicts 4 progress first, then 2 create.
	for i := 2; i < 8; i++ {
		if !q.Push(ev("CHANNEL_HANGUP_COMPLETE", i), 10) {
			t.Fatal("HANGUP_COMPLETE dropped while lower priority present")
		}
	}
	s := q.Snapshot()
	if s.Dropped["CHANNEL_PROGRESS"] != 4 || s.Dropped["CHANNEL_CREATE"] != 2 || s.Dropped["CHANNEL_HANGUP_COMPLETE"] != 0 {
		t.Fatalf("drops %v", s.Dropped)
	}
	// A lower-priority event can never evict a higher one.
	if q.Push(ev("CHANNEL_BRIDGE", 99), 10) {
		t.Fatal("bridge accepted into full queue")
	}
	for i := 0; i < 2; i++ {
		q.Push(ev("CHANNEL_HANGUP_COMPLETE", 100+i), 10)
	}
	// queue now: 2 CREATE + 8 HC; the two HC above evicted the creates; these 5 are dropped.
	for i := 0; i < 5; i++ {
		q.Push(ev("CHANNEL_HANGUP_COMPLETE", 200+i), 10)
	}
	s = q.Snapshot()
	if s.Depth != 10 || s.Dropped["CHANNEL_CREATE"] != 4 || s.Dropped["CHANNEL_HANGUP_COMPLETE"] != 5 {
		t.Fatalf("depth %d drops %v", s.Depth, s.Dropped)
	}
	g := q.TakeGap()
	if g == nil || g.Count != 4+4+1+5 || g.ByType["CHANNEL_BRIDGE"] != 1 {
		t.Fatalf("gap %+v", g)
	}
	if q.TakeGap() != nil {
		t.Fatal("gap not cleared")
	}
}

func TestByteBound(t *testing.T) {
	q := New(1000, 1000)
	for i := 0; i < 50; i++ {
		q.Push(ev("CHANNEL_CREATE", i), 100)
	}
	s := q.Snapshot()
	if s.Bytes > 1000 || s.Depth != 10 {
		t.Fatalf("bytes %d depth %d", s.Bytes, s.Depth)
	}
	if q.Push(ev("CHANNEL_HANGUP_COMPLETE", 1), 5000) {
		t.Fatal("oversized accepted")
	}
}

func TestPopBatchOrderAndRequeue(t *testing.T) {
	q := New(100, 1<<20)
	q.Push(ev("CHANNEL_HANGUP_COMPLETE", 3), 1)
	q.Push(ev("CHANNEL_PROGRESS", 1), 1)
	q.Push(ev("CHANNEL_CREATE", 2), 1)
	b := q.PopBatch(10)
	if len(b) != 3 || b[0].Ev.EventType != "CHANNEL_PROGRESS" || b[2].Ev.EventType != "CHANNEL_HANGUP_COMPLETE" {
		t.Fatalf("order %v", b)
	}
	q.Requeue(b)
	if q.Len() != 3 || q.Snapshot().Enqueued["CHANNEL_CREATE"] != 1 {
		t.Fatal("requeue")
	}
}

func TestPushNeverBlocks(t *testing.T) {
	q := New(1000, 1<<20)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100000; i++ {
			q.Push(ev("CHANNEL_CREATE", i), 100)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("push blocked")
	}
}
