package integration

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/pumper/monitoring/internal/esl"
	"github.com/pumper/monitoring/internal/event"
	"github.com/pumper/monitoring/internal/normalize"
	"github.com/pumper/monitoring/internal/testutil/pipeline"
	"github.com/pumper/monitoring/internal/testutil/synth"
)

// Agent (mock ESL) -> HTTPS -> ingestion -> JetStream -> processor -> PostgreSQL.
func TestPipelineEndToEnd(t *testing.T) {
	e := pipeline.Start(t, pipeline.Options{})
	g := synth.NewGen(11)
	start := time.Now().UTC().Add(-20 * time.Minute)
	nEvents := 0
	for i := 0; i < 50; i++ {
		o := synth.Answered
		if i%5 == 0 {
			o = synth.Busy
		}
		for _, ev := range g.Events(&synth.Call{Start: start.Add(time.Duration(i) * time.Second), DCreate: 30 * time.Millisecond,
			SRD: 800 * time.Millisecond, RingTime: 3 * time.Second, Hold: 20 * time.Second, Outcome: o, InGateway: "gwIn",
			OutGateway: "gwOut", Destination: "09121234567", RTPInPackets: 1000, RTPOutPackets: 1000}) {
			e.ESL.Broadcast(ev.Headers)
			nEvents++
		}
	}
	e.ESL.Broadcast(g.Heartbeat(time.Now(), 5))
	e.WaitFor(30*time.Second, "raw events", func() bool {
		return e.Count(`SELECT count(*) FROM raw_events WHERE event_type LIKE 'CHANNEL_%'`) == int64(nEvents)
	})
	e.WaitFor(30*time.Second, "calls", func() bool { return e.Count(`SELECT count(*) FROM calls`) == 50 })
	if n := e.Count(`SELECT count(*) FROM legs`); n != 100 {
		t.Fatalf("legs %d", n)
	}
	if n := e.Count(`SELECT count(*) FROM calls WHERE call_type='transit' AND answered`); n != 40 {
		t.Fatalf("answered transit calls %d", n)
	}
	if n := e.Count(`SELECT count(*) FROM calls WHERE final_sip_code=486 AND producer='outbound_trunk'`); n != 10 {
		t.Fatalf("486 %d", n)
	}
	if n := e.Count(`SELECT count(*) FROM node_samples WHERE kind='heartbeat'`); n != 1 {
		t.Fatalf("heartbeat samples %d", n)
	}
	e.WaitFor(30*time.Second, "kpi slots", func() bool {
		return e.Count(`SELECT COALESCE(sum((counters->>'seizures')::numeric),0)::bigint FROM kpi_slots
			WHERE slot_len=300 AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group='*'`) == 50
	})
	// Legs carry SIP Call-IDs of both legs for HOMER correlation.
	if n := e.Count(`SELECT count(*) FROM calls WHERE cardinality(sip_call_ids)=2`); n != 50 {
		t.Fatalf("sip call ids %d", n)
	}
}

// Calls whose legs carry no SIP Call-ID (originate legs) once made the whole
// finalize batch fail on calls.sip_call_ids NOT NULL, so no call was stored.
func TestCallsWithoutSIPCallIDDoNotBlockOthers(t *testing.T) {
	e := pipeline.Start(t, pipeline.Options{})
	g := synth.NewGen(12)
	start := time.Now().UTC().Add(-20 * time.Minute)
	for i := 0; i < 6; i++ {
		for _, ev := range g.Events(&synth.Call{Start: start.Add(time.Duration(i) * time.Second), DCreate: 30 * time.Millisecond,
			SRD: 800 * time.Millisecond, RingTime: 3 * time.Second, Hold: 20 * time.Second, Outcome: synth.Answered,
			InGateway: "gwIn", OutGateway: "gwOut", Destination: "09121234567", RTPInPackets: 1000, RTPOutPackets: 1000,
			NoSIPCallID: i%2 == 0}) {
			e.ESL.Broadcast(ev.Headers)
		}
	}
	e.ESL.Broadcast(g.Heartbeat(time.Now(), 5))
	e.WaitFor(30*time.Second, "all calls stored", func() bool { return e.Count(`SELECT count(*) FROM calls`) == 6 })
	if n := e.Count(`SELECT count(*) FROM calls WHERE cardinality(sip_call_ids)=0`); n != 3 {
		t.Fatalf("calls without sip call ids: %d", n)
	}
}

func postBatch(t *testing.T, e *pipeline.Env, b event.Batch) (int, event.IngestResponse) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_ = json.NewEncoder(zw).Encode(b)
	zw.Close()
	req, _ := http.NewRequest(http.MethodPost, e.Ingest.URL+"/api/v1/ingest/events", &buf)
	req.Header.Set("Authorization", "Bearer "+e.Token)
	req.Header.Set("Content-Encoding", "gzip")
	resp, err := e.Ingest.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var r event.IngestResponse
	_ = json.NewDecoder(resp.Body).Decode(&r)
	return resp.StatusCode, r
}

// Duplicates (same event ids in a new batch, same batch id replayed) and
// partial batches with invalid events.
func TestDuplicatesAndPartialBatches(t *testing.T) {
	e := pipeline.Start(t, pipeline.Options{NoAgent: true})
	n := normalize.New(normalize.Config{NodeID: e.Node})
	g := synth.NewGen(5)
	var evs []event.Event
	for _, ev := range g.Events(&synth.Call{Start: time.Now().Add(-10 * time.Minute), DCreate: 10 * time.Millisecond,
		SRD: time.Second, RingTime: 2 * time.Second, Hold: 5 * time.Second, Outcome: synth.Answered, OutGateway: "gw", Destination: "1"}) {
		out, _ := n.Normalize(&esl.Event{Headers: ev.Headers}, ev.At)
		evs = append(evs, out)
	}
	code, r := postBatch(t, e, event.Batch{BatchID: "batch-000001", NodeID: e.Node, Events: evs})
	if code != 200 || r.Accepted != len(evs) {
		t.Fatalf("%d %+v", code, r)
	}
	code, r = postBatch(t, e, event.Batch{BatchID: "batch-000001", NodeID: e.Node, Events: evs})
	if code != 200 || r.Status != "duplicate_batch" {
		t.Fatalf("replayed batch: %d %+v", code, r)
	}
	code, r = postBatch(t, e, event.Batch{BatchID: "batch-000002", NodeID: e.Node, Events: evs})
	if code != 200 || r.Duplicate != len(evs) || r.Accepted != 0 {
		t.Fatalf("dup events: %d %+v", code, r)
	}
	bad := evs[0]
	bad.EventID = "short"
	bad2 := evs[1]
	bad2.EventType = "NOPE"
	bad3 := evs[2]
	bad3.NodeID = "other-node"
	good := evs[3]
	good.EventID = "ffffffffffffffffffffffffffffffff"
	code, r = postBatch(t, e, event.Batch{BatchID: "batch-000003", NodeID: e.Node, Events: []event.Event{bad, bad2, bad3, good}})
	if code != http.StatusMultiStatus || r.Rejected != 3 || r.Accepted != 1 || len(r.Errors) != 3 {
		t.Fatalf("partial: %d %+v", code, r)
	}
	code, _ = postBatch(t, e, event.Batch{BatchID: "batch-000004", NodeID: "other-node", Events: evs})
	if code != http.StatusForbidden {
		t.Fatalf("foreign node id: %d", code)
	}
	req, _ := http.NewRequest(http.MethodPost, e.Ingest.URL+"/api/v1/ingest/events", bytes.NewReader([]byte("{}")))
	req.Header.Set("Authorization", "Bearer wrong")
	resp, _ := e.Ingest.Client().Do(req)
	if resp.StatusCode != 401 {
		t.Fatalf("bad token: %d", resp.StatusCode)
	}
	resp.Body.Close()
	e.WaitFor(20*time.Second, "events persisted", func() bool { return e.Count(`SELECT count(*) FROM raw_events`) == int64(len(evs)+1) })
	e.WaitFor(20*time.Second, "call", func() bool { return e.Count(`SELECT count(*) FROM calls`) == 1 })
	// Replaying through the processor directly (JetStream redelivery) must not change anything.
	before := e.Count(`SELECT sum(event_count) FROM legs`)
	if err := e.Proc.HandleEvents(context.Background(), evs); err != nil {
		t.Fatal(err)
	}
	if after := e.Count(`SELECT sum(event_count) FROM legs`); after != before {
		t.Fatalf("replay changed legs: %d -> %d", before, after)
	}
}
