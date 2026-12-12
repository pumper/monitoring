package kpi

import "math"

// LegMedia summarizes one leg's inbound RTP as seen by FreeSWITCH.
type LegMedia struct {
	InPackets     float64  `json:"in_packets"`  // media packets received
	InExpected    float64  `json:"in_expected"` // received + lost
	InLost        float64  `json:"in_lost"`     // from flaw_total (includes consecutive-flaw penalty: approximation)
	LossPct       float64  `json:"loss_pct"`
	BurstRatio    float64  `json:"burst_ratio"`         // FreeSWITCH in_jitter_burst_rate, >=1
	JitterMaxVar  *float64 `json:"jitter_max_variance"` // ms^2: max interarrival variance
	JitterRMSMs   *float64 `json:"jitter_rms_ms"`       // sqrt(JitterMaxVar), RMS jitter in ms
	OutPackets    float64  `json:"out_packets"`
	Skipped       float64  `json:"skipped"` // late/discarded (skip_packet_count)
	DTMF, CNG     float64
	FSMOS         *float64 `json:"fs_mos"` // FreeSWITCH's own heuristic, for reference
	R             float64  `json:"r_factor"`
	MOS           float64  `json:"mos"`
	Rated         bool     `json:"rated"` // false: no E-model parameters for this codec, R/MOS are not computed
	Codec         string   `json:"codec"`
	DelayMeasured bool     `json:"one_way_delay_measured"` // always false in Phase 1
}

// CallMedia is the media summary of a relayed (not bypassed) call.
type CallMedia struct {
	A *LegMedia `json:"a"` // received from the caller side (A-leg inbound)
	B *LegMedia `json:"b"` // received from the callee side (B-leg inbound)
	// System-added loss (approximation): packets received on one leg versus
	// packets sent on the other, minus DTMF/CNG. Positive = the relay sent
	// fewer than it received. Percent of received media.
	SysLossAtoBPct *float64 `json:"sys_loss_a_to_b_pct"`
	SysLossBtoAPct *float64 `json:"sys_loss_b_to_a_pct"`
	WorstMOS       *float64 `json:"worst_mos"`
	WorstR         *float64 `json:"worst_r"`
	// One-way delay and per-packet relay delay are NOT measured (no RTCP, no
	// packet capture): always null.
	OneWayDelayMs *float64 `json:"one_way_delay_ms"`
}

func legMedia(c *Config, l *Leg) *LegMedia {
	if l == nil || l.RTP == nil {
		return nil
	}
	in, ok := l.RTP["rtp_in_media_packet_count"]
	if !ok {
		return nil
	}
	m := &LegMedia{InPackets: in, InLost: l.RTP["rtp_in_flaw_total"], OutPackets: l.RTP["rtp_out_media_packet_count"],
		Skipped: l.RTP["rtp_in_skip_packet_count"], DTMF: l.RTP["rtp_in_dtmf_packet_count"], CNG: l.RTP["rtp_in_cng_packet_count"],
		BurstRatio: 1, Codec: l.ReadCodec}
	if m.InLost > m.InPackets {
		m.InLost = m.InPackets // FreeSWITCH resets flaws > received; keep the bound
	}
	m.InExpected = m.InPackets + m.InLost
	if m.InExpected > 0 {
		m.LossPct = 100 * m.InLost / m.InExpected
	}
	if br, ok := l.RTP["rtp_in_jitter_burst_rate"]; ok && br > 1 {
		m.BurstRatio = br
	}
	if v, ok := l.RTP["rtp_in_jitter_max_variance"]; ok && v >= 0 {
		m.JitterMaxVar = &v
		rms := math.Sqrt(v)
		m.JitterRMSMs = &rms
	}
	if v, ok := l.RTP["rtp_in_mos"]; ok {
		m.FSMOS = &v
	}
	codec, ok := Codecs[m.Codec]
	if cp, has := c.Media.Codecs[m.Codec]; has && cp.Ie != nil && cp.Bpl != nil && *cp.Bpl > 0 {
		codec, ok = Codec{Ie: *cp.Ie, Bpl: *cp.Bpl}, true
	}
	if !ok {
		return m // no parameters: never score another codec with G.711 values
	}
	if bpl, ok := c.Media.Bpl[m.Codec]; ok && bpl > 0 {
		codec.Bpl = bpl
	}
	m.Rated = true
	m.R = RFactor(codec, m.LossPct, m.BurstRatio, c.Media.AssumedOneWayDelayMs)
	m.MOS = MOS(m.R)
	return m
}

func callMedia(c *Config, call *Call) (*CallMedia, *bool) {
	var bypassed *bool
	for _, l := range append([]*Leg{call.ALeg}, call.BLegs...) {
		if l != nil && l.MediaBypassed != nil {
			v := *l.MediaBypassed
			if bypassed == nil || v {
				bypassed = &v
			}
		}
	}
	if bypassed != nil && *bypassed {
		return nil, bypassed
	}
	am, bm := legMedia(c, call.ALeg), legMedia(c, call.BLeg)
	if am == nil && bm == nil {
		return nil, bypassed
	}
	cm := &CallMedia{A: am, B: bm}
	if am != nil && bm != nil {
		rxA := am.InPackets - am.DTMF - am.CNG
		rxB := bm.InPackets - bm.DTMF - bm.CNG
		if rxA > 0 {
			v := 100 * (rxA - bm.OutPackets) / rxA
			cm.SysLossAtoBPct = &v
		}
		if rxB > 0 {
			v := 100 * (rxB - am.OutPackets) / rxB
			cm.SysLossBtoAPct = &v
		}
	}
	for _, m := range []*LegMedia{am, bm} {
		if m == nil || m.InExpected == 0 || !m.Rated {
			continue
		}
		if cm.WorstMOS == nil || m.MOS < *cm.WorstMOS {
			cm.WorstMOS, cm.WorstR = ptr(m.MOS), ptr(m.R)
		}
	}
	f := false
	if bypassed == nil {
		bypassed = &f
	}
	return cm, bypassed
}
