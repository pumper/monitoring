// Package synth is a TEST-ONLY ESL event synthesizer. It emits realistic
// CHANNEL_* and HANGUP_COMPLETE header maps (header names verified against
// FreeSWITCH 1.11.4, see docs/VERIFICATION.md) for calls with known
// parameters, so that KPI computations can be checked against known values.
// It is not a product component and not a SIP traffic generator.
package synth

import (
	"fmt"
	"math/rand/v2"
	"sort"
	"strconv"
	"time"
)

// Outcome of a synthetic call.
type Outcome int

const (
	Answered     Outcome = iota // 200, normal clearing
	Busy                        // 486 USER_BUSY
	NoAnswer                    // 480 / NO_ANSWER (ring no answer)
	Rejected                    // 603 CALL_REJECTED
	Unavailable                 // 503 from carrier
	Timeout                     // 408 RECOVERY_ON_TIMER_EXPIRE
	CallerCancel                // A-leg CANCEL before answer (487 on B)
	NoRoute                     // A-leg only, no B-leg (internal blocking: routing failure)
)

// Call describes one synthetic call.
type Call struct {
	Start       time.Time     // A-leg CHANNEL_CREATE
	DCreate     time.Duration // A create -> B create
	SRD         time.Duration // B create (INVITE sent) -> first provisional (180)
	PDDMedia    time.Duration // B create -> 183 (0 = none)
	RingTime    time.Duration // B create -> final answer/failure
	Hold        time.Duration // answer -> release (answered calls)
	Outcome     Outcome
	InGateway   string // A-leg gateway name ("" = extension)
	OutGateway  string
	Destination string
	Test        bool
	Bypass      bool
	NoSIPCallID bool // legs carry no variable_sip_call_id (originate legs)
	// RTP in/out per leg (answered, not bypassed).
	RTPInPackets, RTPOutPackets int64
	RTPLossRate                 float64 // fraction lost on A-leg inbound
}

// Event is an ordered header map with an emission time.
type Event struct {
	At      time.Time
	Headers map[string]string
}

// Gen generates events with unique ids and a monotonic Event-Sequence.
type Gen struct {
	CoreUUID string
	Hostname string
	seq      int64
	n        int64
	R        *rand.Rand
}

// NewGen returns a generator with a fixed seed.
func NewGen(seed uint64) *Gen {
	return &Gen{CoreUUID: "c0de0000-0000-4000-8000-000000000001", Hostname: "pbx-synth",
		R: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))}
}

func (g *Gen) uuid() string {
	g.n++
	return fmt.Sprintf("5e5e%04x-%04x-4%03x-8%03x-%012x", g.n>>48&0xffff, g.n>>32&0xffff, g.n>>20&0xfff, g.n>>8&0xfff, g.n)
}

func us(t time.Time) string { return strconv.FormatInt(t.UnixMicro(), 10) }

func (g *Gen) base(name string, at time.Time, uid string) map[string]string {
	g.seq++
	return map[string]string{
		"Event-Name": name, "Core-UUID": g.CoreUUID, "FreeSWITCH-Hostname": g.Hostname,
		"FreeSWITCH-Version": "1.11.4-release", "Event-Date-Timestamp": us(at),
		"Event-Sequence": strconv.FormatInt(g.seq, 10), "Unique-ID": uid,
	}
}

type leg struct {
	uid, callUUID, dir, gw, sipCallID, originator, profile string
	created, progress, progressMedia, answered, hangup     time.Time
}

func (g *Gen) legHeaders(name string, at time.Time, l *leg, c *Call) map[string]string {
	h := g.base(name, at, l.uid)
	h["Call-Direction"] = l.dir
	h["Channel-Call-UUID"] = l.callUUID
	h["variable_call_uuid"] = l.callUUID
	h["variable_uuid"] = l.uid
	if !c.NoSIPCallID {
		h["variable_sip_call_id"] = l.sipCallID
	}
	h["variable_sofia_profile_name"] = l.profile
	h["Channel-Name"] = "sofia/" + l.profile + "/" + c.Destination
	h["Caller-Caller-ID-Number"] = "0211234567"
	h["Caller-Destination-Number"] = c.Destination
	h["Caller-Channel-Created-Time"] = us(l.created)
	h["Channel-Read-Codec-Name"] = "PCMA"
	h["Channel-Write-Codec-Name"] = "PCMA"
	if l.gw != "" {
		h["variable_sip_gateway_name"] = l.gw
	}
	if l.originator != "" {
		h["variable_originator"] = l.originator
	}
	if c.Test {
		h["variable_relay_call"] = "true"
	}
	if c.Bypass {
		h["variable_bypass_media"] = "true"
	}
	if c.OutGateway != "" {
		h["variable_pbx_cdr_egress_gateway"] = c.OutGateway
	}
	h["variable_sip_network_ip"] = "203.0.113.5"
	set := func(k string, t time.Time) {
		if !t.IsZero() && !t.After(at) {
			h[k] = us(t)
		} else {
			h[k] = "0"
		}
	}
	set("Caller-Channel-Answered-Time", l.answered)
	set("Caller-Channel-Progress-Time", l.progress)
	set("Caller-Channel-Progress-Media-Time", l.progressMedia)
	set("Caller-Channel-Hangup-Time", l.hangup)
	return h
}

// Events renders a call into its ordered events.
func (g *Gen) Events(c *Call) []Event {
	var out []Event
	add := func(at time.Time, h map[string]string) { out = append(out, Event{at, h}) }
	a := &leg{uid: g.uuid(), dir: "inbound", gw: c.InGateway, profile: "internal", created: c.Start}
	a.callUUID = a.uid
	a.sipCallID = "a-" + a.uid + "@203.0.113.5"
	add(a.created, g.legHeaders("CHANNEL_CREATE", a.created, a, c))

	if c.Outcome == NoRoute {
		a.hangup = c.Start.Add(c.DCreate)
		h := g.legHeaders("CHANNEL_HANGUP", a.hangup, a, c)
		h["Hangup-Cause"] = "NO_ROUTE_DESTINATION"
		add(a.hangup, h)
		hc := g.hangupComplete(a, c, "NO_ROUTE_DESTINATION", 3, "404", "send_refuse", 0)
		add(a.hangup.Add(time.Millisecond), hc)
		return out
	}
	b := &leg{uid: g.uuid(), dir: "outbound", gw: c.OutGateway, profile: "external", originator: a.uid, callUUID: a.uid}
	b.created = c.Start.Add(c.DCreate)
	b.sipCallID = "b-" + b.uid + "@198.51.100.30"
	add(b.created, g.legHeaders("CHANNEL_CREATE", b.created, b, c))
	add(b.created.Add(50*time.Microsecond), g.legHeaders("CHANNEL_OUTGOING", b.created.Add(50*time.Microsecond), b, c))
	if c.SRD > 0 && c.SRD < c.RingTime {
		b.progress = b.created.Add(c.SRD)
		add(b.progress, g.legHeaders("CHANNEL_PROGRESS", b.progress, b, c))
		a.progress = b.progress.Add(200 * time.Microsecond)
		add(a.progress, g.legHeaders("CHANNEL_PROGRESS", a.progress, a, c))
	}
	if c.PDDMedia > 0 && c.PDDMedia < c.RingTime {
		b.progressMedia = b.created.Add(c.PDDMedia)
		add(b.progressMedia, g.legHeaders("CHANNEL_PROGRESS_MEDIA", b.progressMedia, b, c))
	}
	final := b.created.Add(c.RingTime)
	switch c.Outcome {
	case Answered:
		b.answered = final
		a.answered = final.Add(300 * time.Microsecond)
		add(b.answered, g.legHeaders("CHANNEL_ANSWER", b.answered, b, c))
		add(a.answered, g.legHeaders("CHANNEL_ANSWER", a.answered, a, c))
		br := a.answered.Add(100 * time.Microsecond)
		hb := g.legHeaders("CHANNEL_BRIDGE", br, a, c)
		hb["Other-Leg-Unique-ID"] = b.uid
		add(br, hb)
		rel := a.answered.Add(c.Hold)
		b.hangup = rel
		a.hangup = rel.Add(time.Millisecond)
		hu := g.legHeaders("CHANNEL_UNBRIDGE", rel, a, c)
		add(rel, hu)
		add(b.hangup, withCause(g.legHeaders("CHANNEL_HANGUP", b.hangup, b, c), "NORMAL_CLEARING"))
		add(a.hangup, withCause(g.legHeaders("CHANNEL_HANGUP", a.hangup, a, c), "NORMAL_CLEARING"))
		add(b.hangup.Add(2*time.Millisecond), g.hangupComplete(b, c, "NORMAL_CLEARING", 16, "200", "recv_bye", 0))
		add(a.hangup.Add(2*time.Millisecond), g.hangupComplete(a, c, "NORMAL_CLEARING", 16, "200", "send_bye", 0))
	default:
		cause, q850, sip, disp := failure(c.Outcome)
		b.hangup = final
		a.hangup = final.Add(time.Millisecond)
		add(b.hangup, withCause(g.legHeaders("CHANNEL_HANGUP", b.hangup, b, c), cause))
		add(a.hangup, withCause(g.legHeaders("CHANNEL_HANGUP", a.hangup, a, c), cause))
		bd := "recv_refuse"
		if c.Outcome == CallerCancel {
			bd = "send_cancel"
		}
		add(b.hangup.Add(2*time.Millisecond), g.hangupComplete(b, c, cause, q850, "", bd, sip))
		add(a.hangup.Add(2*time.Millisecond), g.hangupComplete(a, c, cause, q850, strconv.Itoa(sip), disp, 0))
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

func withCause(h map[string]string, cause string) map[string]string {
	h["Hangup-Cause"] = cause
	return h
}

func failure(o Outcome) (cause string, q850 int, sip int, aDisp string) {
	switch o {
	case Busy:
		return "USER_BUSY", 17, 486, "send_refuse"
	case NoAnswer:
		return "NO_ANSWER", 19, 480, "send_refuse"
	case Rejected:
		return "CALL_REJECTED", 21, 603, "send_refuse"
	case Unavailable:
		return "NORMAL_TEMPORARY_FAILURE", 41, 503, "send_refuse"
	case Timeout:
		return "RECOVERY_ON_TIMER_EXPIRE", 102, 408, "send_refuse"
	case CallerCancel:
		return "ORIGINATOR_CANCEL", 487, 487, "recv_cancel"
	}
	return "NORMAL_CLEARING", 16, 200, "send_bye"
}

func (g *Gen) hangupComplete(l *leg, c *Call, cause string, q850 int, termStatus, disp string, inviteFail int) map[string]string {
	at := l.hangup.Add(2 * time.Millisecond)
	h := g.legHeaders("CHANNEL_HANGUP_COMPLETE", at, l, c)
	h["Hangup-Cause"] = cause
	h["variable_hangup_cause"] = cause
	h["variable_hangup_cause_q850"] = strconv.Itoa(q850)
	if termStatus != "" {
		h["variable_sip_term_status"] = termStatus
	}
	if inviteFail > 0 {
		h["variable_sip_invite_failure_status"] = strconv.Itoa(inviteFail)
		h["variable_proto_specific_hangup_cause"] = "sip:" + strconv.Itoa(inviteFail)
	}
	h["variable_sip_hangup_disposition"] = disp
	h["variable_start_uepoch"] = us(l.created)
	h["variable_end_uepoch"] = us(l.hangup)
	ms := func(t time.Time) string {
		if t.IsZero() {
			return "0"
		}
		return strconv.FormatInt(t.Sub(l.created).Milliseconds(), 10)
	}
	if !l.answered.IsZero() {
		h["variable_answer_uepoch"] = us(l.answered)
		h["variable_billmsec"] = strconv.FormatInt(l.hangup.Sub(l.answered).Milliseconds(), 10)
		h["variable_billsec"] = strconv.FormatInt(int64(l.hangup.Sub(l.answered).Seconds()), 10)
	} else {
		h["variable_answer_uepoch"] = "0"
		h["variable_billmsec"] = "0"
		h["variable_billsec"] = "0"
	}
	h["variable_progressmsec"] = ms(l.progress)
	h["variable_progress_mediamsec"] = ms(l.progressMedia)
	h["variable_answermsec"] = ms(l.answered)
	h["variable_duration"] = strconv.FormatInt(int64(l.hangup.Sub(l.created).Seconds()), 10)
	h["variable_mduration"] = strconv.FormatInt(l.hangup.Sub(l.created).Milliseconds(), 10)
	if !l.answered.IsZero() && !c.Bypass {
		in := c.RTPInPackets
		lost := int64(float64(in) * c.RTPLossRate)
		h["variable_rtp_audio_in_packet_count"] = strconv.FormatInt(in-lost, 10)
		h["variable_rtp_audio_in_media_packet_count"] = strconv.FormatInt(in-lost, 10)
		h["variable_rtp_audio_in_skip_packet_count"] = "0"
		h["variable_rtp_audio_in_flaw_total"] = strconv.FormatInt(lost, 10)
		h["variable_rtp_audio_in_jitter_loss_rate"] = "0.00"
		h["variable_rtp_audio_in_jitter_burst_rate"] = "0.00"
		h["variable_rtp_audio_in_mos"] = "4.50"
		h["variable_rtp_audio_in_quality_percentage"] = "100.00"
		h["variable_rtp_audio_out_packet_count"] = strconv.FormatInt(c.RTPOutPackets, 10)
		h["variable_rtp_audio_out_media_packet_count"] = strconv.FormatInt(c.RTPOutPackets, 10)
		h["variable_rtp_audio_in_jitter_min_variance"] = "0.10"
		h["variable_rtp_audio_in_jitter_max_variance"] = "2.50"
		h["variable_rtp_audio_in_mean_interval"] = "20.00"
		h["variable_rtp_audio_rtcp_packet_count"] = "0"
	}
	return h
}

// Heartbeat returns a HEARTBEAT header map.
func (g *Gen) Heartbeat(at time.Time, sessions int) map[string]string {
	h := g.base("HEARTBEAT", at, "")
	delete(h, "Unique-ID")
	h["Session-Count"] = strconv.Itoa(sessions)
	h["Max-Sessions"] = "10000"
	h["Session-Per-Sec"] = "600"
	h["Session-Per-Sec-Last"] = "10"
	h["Session-Peak-Max"] = "100"
	h["Idle-CPU"] = "90.5"
	h["Uptime-msec"] = "1000"
	return h
}
