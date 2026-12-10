package processor

import (
	"encoding/json"
	"time"

	"github.com/pumper/monitoring/internal/event"
)

// LegUpdate is the accumulated state of one leg from a set of events. Merging
// is commutative and idempotent (min/max timestamps, last-non-null fields), so
// replaying or reordering events never changes the result.
type LegUpdate struct {
	LegID, CallID, NodeID, CoreUUID string
	Role, ParentLegID, Direction    string
	TestTraffic                     bool
	CreatedAt                       time.Time
	Str                             map[string]string
	Int                             map[string]int64
	Times                           map[string]time.Time
	RTP                             map[string]any
	MediaBypassed                   *bool
	First, Last                     time.Time
	EventIDs                        map[string]struct{}
}

func newLeg(e *event.Event) *LegUpdate {
	return &LegUpdate{LegID: e.LegID, CallID: e.CallID, NodeID: e.NodeID, CoreUUID: e.CoreUUID, Role: e.LegRole,
		Direction: e.Direction, Str: map[string]string{}, Int: map[string]int64{}, Times: map[string]time.Time{},
		First: e.OccurredAt, Last: e.OccurredAt, EventIDs: map[string]struct{}{}}
}

// string fields copied from data into legs columns
var legStrFields = []string{"sip_call_id", "sip_from_tag", "sip_to_tag", "sofia_profile", "gateway", "inbound_gateway",
	"egress_gateway", "caller_number", "destination_number", "callee_number", "remote_ip", "read_codec", "write_codec",
	"hangup_cause", "sip_hangup_disposition", "originate_disposition", "proto_specific_hangup_cause"}

var legIntFields = []string{"hangup_cause_q850", "sip_term_status", "sip_invite_failure_status", "billmsec"}

// timestamp fields in data (µs) -> leg time key
var legTimeFields = map[string]string{
	"created_us": "created", "answered_us": "answered", "progress_us": "progress", "progress_media_us": "progress_media",
	"hangup_us": "hangup", "bridged_us": "bridged",
}

func usTime(v any) (time.Time, bool) {
	f, ok := v.(float64)
	if !ok || f <= 0 {
		return time.Time{}, false
	}
	return time.UnixMicro(int64(f)).UTC(), true
}

// Apply merges one lifecycle event.
func (l *LegUpdate) Apply(e *event.Event) {
	if _, dup := l.EventIDs[e.EventID]; dup {
		return
	}
	l.EventIDs[e.EventID] = struct{}{}
	if e.OccurredAt.Before(l.First) {
		l.First = e.OccurredAt
	}
	if e.OccurredAt.After(l.Last) {
		l.Last = e.OccurredAt
	}
	if l.Role == event.RoleUnknown && e.LegRole != event.RoleUnknown {
		l.Role = e.LegRole
	}
	if l.ParentLegID == "" && e.ParentLegID != "" && e.ParentLegID != l.LegID {
		l.ParentLegID = e.ParentLegID
	}
	if e.TestTraffic {
		l.TestTraffic = true
	}
	if l.Direction == "" {
		l.Direction = e.Direction
	}
	var d map[string]any
	_ = json.Unmarshal(e.Data, &d)
	for _, k := range legStrFields {
		if v, ok := d[k].(string); ok && v != "" {
			l.Str[k] = v
		}
	}
	for _, k := range legIntFields {
		if v, ok := d[k].(float64); ok {
			l.Int[k] = int64(v)
		}
	}
	for k, name := range legTimeFields {
		if t, ok := usTime(d[k]); ok {
			l.setTime(name, t)
		}
	}
	// HANGUP_COMPLETE absolute epochs (µs) as fallback.
	for k, name := range map[string]string{"answer_us": "answered", "start_us": "created", "end_us": "hangup"} {
		if t, ok := usTime(d[k]); ok {
			l.setTime(name, t)
		}
	}
	switch e.EventType {
	case "CHANNEL_OUTGOING":
		l.setTime("outgoing", e.OccurredAt)
	case "CHANNEL_HANGUP_COMPLETE":
		l.setTime("hangup_complete", e.OccurredAt)
		rtp := map[string]any{}
		for k, v := range d {
			if len(k) > 4 && (k[:4] == "rtp_" || k[:5] == "rtcp_") {
				rtp[k] = v
			}
		}
		if len(rtp) > 0 {
			l.RTP = rtp
		}
	}
	if b, ok := d["media_bypassed"].(bool); ok {
		if l.MediaBypassed == nil || b {
			l.MediaBypassed = &b
		}
	}
	if c, ok := l.Times["created"]; ok {
		l.CreatedAt = c
	} else if l.CreatedAt.IsZero() || e.OccurredAt.Before(l.CreatedAt) {
		l.CreatedAt = e.OccurredAt
	}
}

// setTime keeps the earliest value (events are snapshots; the first time a
// state is reported is authoritative).
func (l *LegUpdate) setTime(k string, t time.Time) {
	if old, ok := l.Times[k]; !ok || t.Before(old) {
		l.Times[k] = t
	}
}
