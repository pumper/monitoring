// Package queue is the agent's bounded, priority-aware in-memory queue.
//
// It is bounded by event count AND bytes. When full, a new event evicts the
// oldest queued event of the LOWEST priority class that is strictly lower than
// the incoming event's class; if none exists, the incoming event is dropped.
// Priority classes (low to high):
//
//	0 CHANNEL_PROGRESS, CHANNEL_PROGRESS_MEDIA, CHANNEL_BRIDGE, CHANNEL_UNBRIDGE
//	1 other lifecycle and system events
//	2 health, gap
//	3 CHANNEL_HANGUP_COMPLETE (dropped last)
//
// Every drop is counted per event type and recorded in a pending gap record
// (count, event types, time range) that the sender turns into a `gap` event.
// Push never blocks.
package queue

import (
	"sync"
	"time"

	"github.com/pumper/monitoring/internal/event"
)

// Priority of an event type.
func Priority(eventType string) int {
	switch eventType {
	case "CHANNEL_PROGRESS", "CHANNEL_PROGRESS_MEDIA", "CHANNEL_BRIDGE", "CHANNEL_UNBRIDGE":
		return 0
	case "CHANNEL_HANGUP_COMPLETE":
		return 3
	case "agent_status", "gap":
		return 2
	}
	return 1
}

const nClasses = 4

// Item is a queued event plus its encoded size.
type Item struct {
	Ev   event.Event
	Size int
}

type ring struct {
	buf        []Item
	head, size int
}

func (r *ring) push(it Item) {
	if r.size == len(r.buf) {
		n := len(r.buf) * 2
		if n == 0 {
			n = 64
		}
		nb := make([]Item, n)
		for i := 0; i < r.size; i++ {
			nb[i] = r.buf[(r.head+i)%len(r.buf)]
		}
		r.buf, r.head = nb, 0
	}
	r.buf[(r.head+r.size)%len(r.buf)] = it
	r.size++
}

func (r *ring) pop() Item {
	it := r.buf[r.head]
	r.buf[r.head] = Item{}
	r.head = (r.head + 1) % len(r.buf)
	r.size--
	return it
}

func (r *ring) peekTime() time.Time { return r.buf[r.head].Ev.OccurredAt }

// Gap describes dropped data.
type Gap struct {
	Count  int64            `json:"count"`
	ByType map[string]int64 `json:"by_type"`
	From   time.Time        `json:"from"`
	To     time.Time        `json:"to"`
}

// Stats is a snapshot.
type Stats struct {
	Depth     int
	Bytes     int
	Enqueued  map[string]int64
	Dropped   map[string]int64
	MaxEvents int
	MaxBytes  int
}

// Queue is the bounded priority queue.
type Queue struct {
	mu        sync.Mutex
	notEmpty  chan struct{}
	classes   [nClasses]ring
	n, bytes  int
	maxN      int
	maxBytes  int
	enq, drop map[string]int64
	gap       *Gap
}

// New creates a queue bounded by maxEvents and maxBytes.
func New(maxEvents, maxBytes int) *Queue {
	return &Queue{maxN: maxEvents, maxBytes: maxBytes, notEmpty: make(chan struct{}, 1),
		enq: map[string]int64{}, drop: map[string]int64{}}
}

// Push adds an event; never blocks. Returns false if the incoming event was
// dropped (some lower-priority event may have been evicted instead).
func (q *Queue) Push(ev event.Event, size int) bool { return q.push(ev, size, true) }

func (q *Queue) push(ev event.Event, size int, count bool) bool {
	p := Priority(ev.EventType)
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.n+1 > q.maxN || q.bytes+size > q.maxBytes {
		if q.n == 0 { // single event larger than the byte budget
			q.recordDrop(ev)
			return false
		}
		victim := -1
		for c := 0; c < p; c++ {
			if q.classes[c].size > 0 {
				victim = c
				break
			}
		}
		if victim < 0 {
			q.recordDrop(ev)
			return false
		}
		it := q.classes[victim].pop()
		q.n--
		q.bytes -= it.Size
		q.recordDrop(it.Ev)
	}
	q.classes[p].push(Item{Ev: ev, Size: size})
	q.n++
	q.bytes += size
	if count {
		q.enq[ev.EventType]++
	}
	select {
	case q.notEmpty <- struct{}{}:
	default:
	}
	return true
}

func (q *Queue) recordDrop(ev event.Event) {
	q.drop[ev.EventType]++
	if q.gap == nil {
		q.gap = &Gap{ByType: map[string]int64{}, From: ev.OccurredAt, To: ev.OccurredAt}
	}
	q.gap.Count++
	q.gap.ByType[ev.EventType]++
	if ev.OccurredAt.Before(q.gap.From) {
		q.gap.From = ev.OccurredAt
	}
	if ev.OccurredAt.After(q.gap.To) {
		q.gap.To = ev.OccurredAt
	}
}

// TakeGap returns and clears the pending gap record (nil if no drops).
func (q *Queue) TakeGap() *Gap {
	q.mu.Lock()
	defer q.mu.Unlock()
	g := q.gap
	q.gap = nil
	return g
}

// MergeGap puts an undelivered gap record back so that it is reported with
// the next batch. Gap records never occupy queue capacity and are never
// evicted.
func (q *Queue) MergeGap(g *Gap) {
	if g == nil || g.Count == 0 {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.gap == nil {
		q.gap = &Gap{ByType: map[string]int64{}, From: g.From, To: g.To}
	}
	q.gap.Count += g.Count
	for k, v := range g.ByType {
		q.gap.ByType[k] += v
	}
	if g.From.Before(q.gap.From) {
		q.gap.From = g.From
	}
	if g.To.After(q.gap.To) {
		q.gap.To = g.To
	}
}

// PopBatch removes up to max events, highest class first is NOT used: events
// are taken oldest-first across classes so ordering stays close to arrival.
func (q *Queue) PopBatch(max int) []Item {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]Item, 0, min(max, q.n))
	for len(out) < max && q.n > 0 {
		best := -1
		var bt time.Time
		for c := 0; c < nClasses; c++ {
			if q.classes[c].size == 0 {
				continue
			}
			t := q.classes[c].peekTime()
			if best < 0 || t.Before(bt) {
				best, bt = c, t
			}
		}
		it := q.classes[best].pop()
		q.n--
		q.bytes -= it.Size
		out = append(out, it)
	}
	return out
}

// Requeue puts items back after a failed send (they keep priority rules and
// may be dropped if the queue filled up meanwhile).
func (q *Queue) Requeue(items []Item) {
	for _, it := range items {
		q.push(it.Ev, it.Size, false)
	}
}

// Wait returns a channel signalled when events may be available.
func (q *Queue) Wait() <-chan struct{} { return q.notEmpty }

// Len returns the number of queued events.
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.n
}

// Snapshot returns counters.
func (q *Queue) Snapshot() Stats {
	q.mu.Lock()
	defer q.mu.Unlock()
	s := Stats{Depth: q.n, Bytes: q.bytes, Enqueued: map[string]int64{}, Dropped: map[string]int64{},
		MaxEvents: q.maxN, MaxBytes: q.maxBytes}
	for k, v := range q.enq {
		s.Enqueued[k] = v
	}
	for k, v := range q.drop {
		s.Dropped[k] = v
	}
	return s
}
