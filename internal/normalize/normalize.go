// Package normalize turns raw ESL events into the stable envelope
// (internal/event). It applies the identity rules verified in M0
// (docs/VERIFICATION.md F3) and the data whitelist (section 4.5).
//
// Identity rules:
//   - leg_id  = Unique-ID (per channel)
//   - call_id = variable_call_uuid / Channel-Call-UUID (shared by both legs of
//     a bridged call), made sticky per leg: the first call_id seen for a leg is
//     kept, and a B-leg inherits the call_id of its validated parent, because
//     FreeSWITCH rewrites call_uuid on ROUTING/RESET and on signal-bridge
//     teardown (switch_core_state_machine.c:180,232; switch_ivr_bridge.c:1446).
//   - leg_role = b_leg when variable_originator (or, on CHANNEL_OUTGOING,
//     Other-Type=originator + Other-Leg-Unique-ID) names another channel;
//     a_leg when Call-Direction=inbound and there is no originator;
//     otherwise unknown. Never guessed.
//   - parent_leg_id = variable_originator, only for a B-leg, only when the
//     parent leg is known to this normalizer, never a self reference.
package normalize

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pumper/monitoring/internal/esl"
	"github.com/pumper/monitoring/internal/event"
)

// Config for the normalizer.
type Config struct {
	NodeID          string
	AgentVersion    string
	TestTrafficVars []string // channel variable names; default relay_call
	MaxLegs         int      // bound of the leg identity cache; default 50000
	LegTTL          time.Duration
}

// Normalizer is safe for use by one goroutine at a time per call to Normalize;
// the internal cache is mutex protected.
type Normalizer struct {
	cfg  Config
	mu   sync.Mutex
	legs map[string]legInfo
	now  func() time.Time
}

type legInfo struct {
	callID string
	seen   time.Time
}

// New returns a normalizer.
func New(cfg Config) *Normalizer {
	if len(cfg.TestTrafficVars) == 0 {
		cfg.TestTrafficVars = []string{"relay_call"}
	}
	if cfg.MaxLegs == 0 {
		cfg.MaxLegs = 50000
	}
	if cfg.LegTTL == 0 {
		cfg.LegTTL = 6 * time.Hour
	}
	return &Normalizer{cfg: cfg, legs: make(map[string]legInfo), now: time.Now}
}

// EventID is the deterministic id: hash of core uuid, Unique-ID, event name,
// Event-Sequence and Event-Date-Timestamp.
func EventID(coreUUID, uniqueID, name, seq, ts string) string {
	h := sha256.New()
	for _, s := range []string{coreUUID, uniqueID, name, seq, ts} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// ParseMicros converts Event-Date-Timestamp (microseconds since epoch).
func ParseMicros(s string) (time.Time, bool) {
	us, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || us <= 0 {
		return time.Time{}, false
	}
	return time.UnixMicro(us).UTC(), true
}

// Normalize converts a raw event. It returns ok=false for events this project
// does not forward.
func (n *Normalizer) Normalize(ev *esl.Event, receivedAt time.Time) (event.Event, bool) {
	name := ev.Name()
	etype := name
	if name == "CUSTOM" {
		if ev.Get("Event-Subclass") != "sofia::gateway_state" {
			return event.Event{}, false
		}
		etype = "gateway_state"
	}
	kind := event.KindOf(etype)
	if kind == "" {
		return event.Event{}, false
	}
	occ, ok := ParseMicros(ev.Get("Event-Date-Timestamp"))
	if !ok {
		occ = receivedAt.UTC()
	}
	seq, _ := strconv.ParseInt(ev.Get("Event-Sequence"), 10, 64)
	out := event.Event{
		EventType:           etype,
		Kind:                kind,
		EventVersion:        1,
		SchemaVersion:       event.SchemaVersion,
		Source:              "esl",
		AgentVersion:        n.cfg.AgentVersion,
		NodeID:              n.cfg.NodeID,
		CoreUUID:            ev.Get("Core-UUID"),
		SourceEventSequence: seq,
		OccurredAt:          occ,
		ReceivedAt:          receivedAt.UTC(),
	}
	uid := ev.Get("Unique-ID")
	out.EventID = EventID(out.CoreUUID, uid, name+"/"+ev.Get("Event-Subclass"), ev.Get("Event-Sequence"), ev.Get("Event-Date-Timestamp"))

	var data map[string]any
	switch kind {
	case event.KindLifecycle:
		if uid == "" {
			return event.Event{}, false
		}
		n.identity(ev, &out)
		out.TestTraffic = n.isTest(ev)
		data = lifecycleData(ev, name)
	case event.KindSystem:
		if etype == "HEARTBEAT" {
			data = pick(ev, heartbeatFields)
		} else {
			data = pick(ev, gatewayStateFields)
		}
	}
	b, err := json.Marshal(data)
	if err == nil && len(b) <= event.MaxDataBytes {
		out.Data = b
	} else {
		out.Data = json.RawMessage(`{"_truncated":true}`)
	}
	return out, true
}

func (n *Normalizer) isTest(ev *esl.Event) bool {
	for _, v := range n.cfg.TestTrafficVars {
		if truthy(ev.Get("variable_" + v)) {
			return true
		}
	}
	return false
}

func truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "on", "1", "enabled", "active", "allow":
		return true
	}
	return false
}

func (n *Normalizer) identity(ev *esl.Event, out *event.Event) {
	uid := ev.Get("Unique-ID")
	out.LegID = uid
	out.Direction = strings.ToLower(ev.Get("Call-Direction"))
	if o := ev.Get("Other-Leg-Unique-ID"); o != uid {
		out.OtherLegID = o
	}
	shared := firstNonEmpty(ev.Get("variable_call_uuid"), ev.Get("Channel-Call-UUID"), uid)
	originator := ev.Get("variable_originator")
	if originator == "" && ev.Get("Other-Type") == "originator" {
		// CHANNEL_OUTGOING carries no channel variables (verified live on
		// 1.11.4); its parent is named by Other-Type/Other-Leg-Unique-ID.
		originator = ev.Get("Other-Leg-Unique-ID")
	}
	if originator == uid {
		originator = "" // an A-leg may name itself
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	switch {
	case originator != "":
		out.LegRole = event.RoleB
		if p, ok := n.legs[originator]; ok {
			out.ParentLegID = originator
			shared = p.callID
		}
	case originator == "" && out.Direction == "inbound":
		out.LegRole = event.RoleA
	default:
		out.LegRole = event.RoleUnknown
	}
	if li, ok := n.legs[uid]; ok {
		out.CallID = li.callID // sticky
		li.seen = now
		n.legs[uid] = li
	} else {
		out.CallID = shared
		n.put(uid, legInfo{callID: shared, seen: now})
	}
	if ev.Name() == "CHANNEL_HANGUP_COMPLETE" {
		// Keep entry briefly so a late B-leg can still validate its parent;
		// the TTL sweep removes it.
		li := n.legs[uid]
		li.seen = now.Add(-n.cfg.LegTTL + 5*time.Minute)
		n.legs[uid] = li
	}
}

func (n *Normalizer) put(k string, v legInfo) {
	if len(n.legs) >= n.cfg.MaxLegs {
		n.sweepLocked()
	}
	if len(n.legs) >= n.cfg.MaxLegs {
		// Still full: evict an arbitrary entry; bounded memory wins.
		for k2 := range n.legs {
			delete(n.legs, k2)
			break
		}
	}
	n.legs[k] = v
}

func (n *Normalizer) sweepLocked() {
	cut := n.now().Add(-n.cfg.LegTTL)
	for k, v := range n.legs {
		if v.seen.Before(cut) {
			delete(n.legs, k)
		}
	}
}

// Sweep removes expired leg identities. Call periodically.
func (n *Normalizer) Sweep() {
	n.mu.Lock()
	n.sweepLocked()
	n.mu.Unlock()
}

// Legs returns the number of cached leg identities.
func (n *Normalizer) Legs() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.legs)
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
