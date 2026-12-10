// Package event defines the wire envelope shared by the agent, ingestion and
// processor. Field names are part of the contract (schema_version).
package event

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// SchemaVersion of the envelope.
const SchemaVersion = 1

// Kinds of messages carried in a batch.
const (
	KindLifecycle = "lifecycle" // CHANNEL_* events
	KindSystem    = "system"    // HEARTBEAT, gateway state, read-only command results, host metrics
	KindHealth    = "health"    // agent_status
	KindGap       = "gap"       // agent dropped events
)

// Event is one normalized message. Only whitelisted data is ever carried.
type Event struct {
	EventID             string          `json:"event_id"`
	EventType           string          `json:"event_type"` // e.g. CHANNEL_CREATE, HEARTBEAT, gateway_state, host_metrics, agent_status, gap
	Kind                string          `json:"kind"`
	EventVersion        int             `json:"event_version"`
	SchemaVersion       int             `json:"schema_version"`
	Source              string          `json:"source"` // "esl", "agent"
	AgentVersion        string          `json:"agent_version"`
	NodeID              string          `json:"node_id"`
	CoreUUID            string          `json:"core_uuid,omitempty"`
	SourceEventSequence int64           `json:"source_event_sequence,omitempty"`
	OccurredAt          time.Time       `json:"occurred_at"`
	ReceivedAt          time.Time       `json:"received_at"`
	CallID              string          `json:"call_id,omitempty"`
	LegID               string          `json:"leg_id,omitempty"`
	ParentLegID         string          `json:"parent_leg_id,omitempty"`
	OtherLegID          string          `json:"other_leg_id,omitempty"`
	LegRole             string          `json:"leg_role,omitempty"` // a_leg, b_leg, unknown
	Direction           string          `json:"direction,omitempty"`
	TestTraffic         bool            `json:"test_traffic"`
	Data                json.RawMessage `json:"data,omitempty"`
}

// Batch is the body of POST /api/v1/ingest/events (gzip-compressed JSON).
type Batch struct {
	BatchID string    `json:"batch_id"`
	NodeID  string    `json:"node_id"`
	SentAt  time.Time `json:"sent_at"`
	Events  []Event   `json:"events"`
}

// Result per batch.
type IngestResponse struct {
	Status    string   `json:"status"` // ok, partial, duplicate_batch, rejected
	Accepted  int      `json:"accepted"`
	Rejected  int      `json:"rejected"`
	Duplicate int      `json:"duplicate"`
	Errors    []string `json:"errors,omitempty"` // "index: reason", bounded
}

// MaxDataBytes is the hard cap on the data object of one event.
const MaxDataBytes = 16 << 10

// Leg roles.
const (
	RoleA       = "a_leg"
	RoleB       = "b_leg"
	RoleUnknown = "unknown"
)

var validTypes = map[string]string{
	"CHANNEL_CREATE": KindLifecycle, "CHANNEL_OUTGOING": KindLifecycle, "CHANNEL_PROGRESS": KindLifecycle,
	"CHANNEL_PROGRESS_MEDIA": KindLifecycle, "CHANNEL_ANSWER": KindLifecycle, "CHANNEL_BRIDGE": KindLifecycle,
	"CHANNEL_UNBRIDGE": KindLifecycle, "CHANNEL_HANGUP": KindLifecycle, "CHANNEL_HANGUP_COMPLETE": KindLifecycle,
	"HEARTBEAT": KindSystem, "gateway_state": KindSystem, "fs_status": KindSystem, "host_metrics": KindSystem,
	"agent_status": KindHealth, "gap": KindGap,
}

// KindOf returns the kind for an event type, or "".
func KindOf(eventType string) string { return validTypes[eventType] }

// Validate checks one event as received by ingestion.
func (e *Event) Validate(now time.Time) error {
	if len(e.EventID) < 16 || len(e.EventID) > 64 {
		return errors.New("event_id length")
	}
	k := KindOf(e.EventType)
	if k == "" {
		return fmt.Errorf("unknown event_type %q", e.EventType)
	}
	if e.Kind != k {
		return fmt.Errorf("kind %q does not match event_type", e.Kind)
	}
	if e.SchemaVersion != SchemaVersion {
		return fmt.Errorf("schema_version %d unsupported", e.SchemaVersion)
	}
	if e.NodeID == "" {
		return errors.New("node_id missing")
	}
	if e.OccurredAt.IsZero() {
		return errors.New("occurred_at missing")
	}
	if e.OccurredAt.After(now.Add(10 * time.Minute)) {
		return errors.New("occurred_at in the future")
	}
	if len(e.Data) > MaxDataBytes {
		return errors.New("data too large")
	}
	if k == KindLifecycle {
		if e.LegID == "" || e.CallID == "" {
			return errors.New("lifecycle event without call_id/leg_id")
		}
		switch e.LegRole {
		case RoleA, RoleB, RoleUnknown:
		default:
			return fmt.Errorf("leg_role %q invalid", e.LegRole)
		}
		if e.ParentLegID != "" && e.ParentLegID == e.LegID {
			return errors.New("parent_leg_id is a self reference")
		}
	}
	return nil
}

// maxErrors bounds the error list in a response.
const maxErrors = 50

// AddErr records "index: reason" (bounded).
func (r *IngestResponse) AddErr(i int, msg string) {
	if len(r.Errors) < maxErrors {
		r.Errors = append(r.Errors, fmt.Sprintf("%d: %s", i, msg))
	}
}
