package kpi

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// Leg is the KPI view of one FreeSWITCH channel (from the legs table).
type Leg struct {
	LegID, CallID, NodeID   string
	Role                    string // a_leg | b_leg | unknown
	ParentLegID             string
	Direction               string // inbound | outbound (FreeSWITCH Call-Direction)
	TestTraffic             bool
	SIPCallID               string
	Profile                 string
	Gateway                 string // outbound gateway (variable_sip_gateway_name)
	InboundGateway          string // variable_sip_gateway on inbound legs
	EgressGateway           string
	RemoteIP                string
	Caller, Destination     string
	Created, Outgoing       time.Time
	Progress, ProgressMedia time.Time
	Answered, Bridged       time.Time
	Hangup, HangupComplete  time.Time
	HangupCause             string
	SIPTermStatus           int
	SIPInviteFailureStatus  int
	SIPHangupDisposition    string
	ProtoSpecificCause      string
	MediaBypassed           *bool
	ReadCodec               string
	RTP                     map[string]float64
}

// Done reports whether the leg is complete.
func (l *Leg) Done() bool { return !l.HangupComplete.IsZero() }

// Call is the derived per-call record (one shared call id).
type Call struct {
	CallID, NodeID        string
	Start, End            time.Time
	Type                  string // inbound | outbound | transit | internal | unknown
	Test                  bool
	ALeg                  *Leg
	BLegs                 []*Leg
	BLeg                  *Leg // the B-leg that decided the outcome (answered, else last)
	InGateway, OutGateway string
	DestGroup             string
	IsBid, IsSeizure      bool
	Answered              bool
	DCreate, SRD, PDD     *float64 // ms
	AnswerDelay           *float64 // ms, from B-leg INVITE to answer
	AHT, ACT              *float64 // ms
	FinalSIP              int
	RespClass             string
	NERCat                string
	Producer              string // pbx | outbound_trunk | inbound_trunk | unknown
	ReleaseParty          string // caller | callee | pbx | unknown
	HangupCause           string
	Eligible, Blocked     bool
	BlockReason           string
	MediaBypassed         *bool
	Media                 *CallMedia
	SIPCallIDs            []string
	MissingTimestamps     bool
	Complete              bool
}

func msBetween(a, b time.Time) *float64 {
	if a.IsZero() || b.IsZero() || b.Before(a) {
		return nil
	}
	v := float64(b.Sub(a).Microseconds()) / 1000
	return &v
}

// BuildCall derives the call record from all known legs of one call_id.
// Rules (docs/kpi-catalog.md):
//   - A-leg: role a_leg (else earliest-created leg with no parent).
//   - B-legs: legs whose parent is the A-leg, or role b_leg in the same call.
//   - Bid: A-leg that arrived from a trunk (inbound gateway, trunk-facing
//     profile or configured peer), direction inbound.
//   - Seizure: a B-leg sent to a gateway (sip_gateway_name set).
func BuildCall(c *Config, legs []*Leg) *Call {
	if len(legs) == 0 {
		return nil
	}
	sort.Slice(legs, func(i, j int) bool { return legs[i].Created.Before(legs[j].Created) })
	call := &Call{CallID: legs[0].CallID, NodeID: legs[0].NodeID, Complete: true}
	for _, l := range legs {
		if l.Role == "a_leg" && call.ALeg == nil {
			call.ALeg = l
		}
	}
	if call.ALeg == nil {
		for _, l := range legs {
			if l.ParentLegID == "" && l.Role != "b_leg" {
				call.ALeg = l
				break
			}
		}
	}
	for _, l := range legs {
		if l == call.ALeg {
			continue
		}
		if l.Role == "b_leg" || (call.ALeg != nil && l.ParentLegID == call.ALeg.LegID) {
			call.BLegs = append(call.BLegs, l)
		}
	}
	for _, l := range legs {
		if l.TestTraffic {
			call.Test = true
		}
		if !l.Done() {
			call.Complete = false
		}
		if l.SIPCallID != "" {
			call.SIPCallIDs = append(call.SIPCallIDs, l.SIPCallID)
		}
		if call.Start.IsZero() || l.Created.Before(call.Start) {
			call.Start = l.Created
		}
		end := l.Hangup
		if end.IsZero() {
			end = l.HangupComplete
		}
		if end.After(call.End) {
			call.End = end
		}
	}
	// Decisive B-leg: answered one, else last created.
	for _, b := range call.BLegs {
		if !b.Answered.IsZero() {
			call.BLeg = b
			break
		}
	}
	if call.BLeg == nil && len(call.BLegs) > 0 {
		call.BLeg = call.BLegs[len(call.BLegs)-1]
	}
	a, b := call.ALeg, call.BLeg

	// Trunks and call type.
	if a != nil {
		call.InGateway = a.InboundGateway
		if call.InGateway == "" {
			call.InGateway = c.PeerName(a.RemoteIP)
		}
		fromTrunk := a.Direction == "inbound" && (call.InGateway != "" || c.InboundProfile(a.Profile))
		if fromTrunk && call.InGateway == "" {
			call.InGateway = "profile:" + a.Profile
		}
		call.IsBid = fromTrunk
		call.DestGroup = c.DestinationGroup(a.Destination)
	}
	if b != nil && b.Gateway != "" {
		call.OutGateway = b.Gateway
		call.IsSeizure = true
	}
	switch {
	case call.IsBid && call.IsSeizure:
		call.Type = "transit"
	case call.IsBid:
		call.Type = "inbound"
	case call.IsSeizure:
		call.Type = "outbound"
	case a != nil && len(call.BLegs) > 0:
		call.Type = "internal"
	case a != nil:
		call.Type = "inbound_local"
		if a.Direction != "inbound" {
			call.Type = "unknown"
		}
	default:
		call.Type = "unknown"
	}
	if a == nil && b != nil && call.IsSeizure {
		call.Type = "outbound"
	}

	// Answer: final 2xx on the outbound leg (seizure), or A-leg answered by the
	// PBX itself for calls without a trunk B-leg.
	if b != nil {
		call.Answered = !b.Answered.IsZero()
	} else if a != nil {
		call.Answered = !a.Answered.IsZero()
	}

	// Delays.
	if a != nil && b != nil {
		bStart := b.Outgoing
		if bStart.IsZero() {
			bStart = b.Created
		}
		call.DCreate = msBetween(a.Created, bStart)
	}
	if b != nil {
		inv := b.Created
		first := earliest(b.Progress, b.ProgressMedia)
		call.SRD = msBetween(inv, first)
		call.PDD = msBetween(inv, earliest(first, b.Answered))
		call.AnswerDelay = msBetween(inv, b.Answered)
		rel := b.Hangup
		if !rel.IsZero() {
			call.AHT = msBetween(inv, rel)
			if call.Answered {
				call.ACT = msBetween(b.Answered, rel)
			}
		}
		if b.Done() && (b.Hangup.IsZero() || (call.Answered && b.Answered.IsZero())) {
			call.MissingTimestamps = true
		}
	} else if a != nil {
		// No B-leg: SRD/PDD as seen on the A-leg (PBX-generated provisional
		// or answer). AHT/ACT are defined from the outbound INVITE, so they
		// stay null for calls without a B-leg (documented in the KPI catalog).
		call.SRD = msBetween(a.Created, earliest(a.Progress, a.ProgressMedia))
		call.PDD = msBetween(a.Created, earliest(earliest(a.Progress, a.ProgressMedia), a.Answered))
	}

	// Final SIP code, producer, release party.
	call.FinalSIP, call.Producer = finalSIP(c, call)
	call.RespClass = ResponseClass(call.FinalSIP)
	call.NERCat = c.NERCategory(call.FinalSIP)
	call.ReleaseParty = releaseParty(call)
	if b != nil {
		call.HangupCause = b.HangupCause
	} else if a != nil {
		call.HangupCause = a.HangupCause
	}

	// Forwarding and internal blocking (A-legs from trunks or extensions that
	// should have been forwarded).
	if a != nil {
		if len(call.BLegs) > 0 {
			call.Eligible = true
		} else if !c.notElig[a.HangupCause] && a.Answered.IsZero() {
			call.Eligible = true
			call.Blocked = true
			call.BlockReason = c.blockCause[a.HangupCause]
			if call.BlockReason == "" {
				call.BlockReason = "other"
			}
		}
	}

	// Media.
	call.Media, call.MediaBypassed = callMedia(c, call)
	return call
}

func earliest(a, b time.Time) time.Time {
	switch {
	case a.IsZero():
		return b
	case b.IsZero():
		return a
	case a.Before(b):
		return a
	}
	return b
}

// finalSIP determines the final response code of the call and who produced it.
// Outbound leg: the trunk's final response (sip_term_status, or the INVITE
// failure status) -> producer outbound_trunk. Calls without B-leg: the
// response the PBX sent on the A-leg -> producer pbx.
func finalSIP(c *Config, call *Call) (int, string) {
	b := call.BLeg
	if b != nil {
		if !b.Answered.IsZero() {
			return 200, producerFor(call, b)
		}
		if b.SIPHangupDisposition == "send_cancel" {
			return 487, "pbx" // PBX cancelled (A-leg caller hung up or pickup)
		}
		if b.SIPInviteFailureStatus > 0 {
			return b.SIPInviteFailureStatus, producerFor(call, b)
		}
		if b.SIPTermStatus > 0 {
			return b.SIPTermStatus, producerFor(call, b)
		}
		if code, ok := sipFromProto(b.ProtoSpecificCause); ok {
			return code, producerFor(call, b)
		}
		if code := c.SIPForCause(b.HangupCause); code > 0 {
			return code, "unknown"
		}
		return 0, "unknown"
	}
	a := call.ALeg
	if a == nil {
		return 0, "unknown"
	}
	if !a.Answered.IsZero() {
		return 200, "pbx"
	}
	if a.SIPHangupDisposition == "recv_cancel" {
		return 487, "inbound_trunk"
	}
	if a.SIPTermStatus > 0 {
		return a.SIPTermStatus, "pbx"
	}
	if code := c.SIPForCause(a.HangupCause); code > 0 {
		return code, "pbx"
	}
	return 0, "unknown"
}

func producerFor(call *Call, b *Leg) string {
	if b.Gateway != "" {
		return "outbound_trunk"
	}
	return "unknown"
}

func sipFromProto(s string) (int, bool) {
	if v, ok := strings.CutPrefix(s, "sip:"); ok {
		n, err := strconv.Atoi(v)
		return n, err == nil
	}
	return 0, false
}

// releaseParty from the hangup disposition of the A-leg (caller side):
// recv_bye/recv_cancel on the A-leg = caller released; send_bye on the A-leg
// with recv_bye on the B-leg = callee released.
func releaseParty(call *Call) string {
	a, b := call.ALeg, call.BLeg
	if b != nil {
		switch b.SIPHangupDisposition {
		case "recv_bye", "recv_refuse", "recv_cancel":
			return "callee"
		}
	}
	if a != nil {
		switch a.SIPHangupDisposition {
		case "recv_bye", "recv_cancel", "recv_refuse":
			return "caller"
		case "send_bye", "send_refuse", "send_cancel":
			if b == nil {
				return "pbx"
			}
		}
	}
	if b != nil && (b.SIPHangupDisposition == "send_bye" || b.SIPHangupDisposition == "send_cancel") {
		return "caller"
	}
	return "unknown"
}
