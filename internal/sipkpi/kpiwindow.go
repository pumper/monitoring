package sipkpi

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// KPIWindow is one flushed window of sip-kpi totals (all nodes' traffic seen by
// this collector, no per-gateway split: the capacity report needs one number
// per slot, per-gateway detail stays in Prometheus).
type KPIWindow struct {
	Messages        int64 // every SIP message seen, retransmissions included
	Retransmissions int64 // requests + responses seen again in the same transaction
	DupFinal        int64
	Timeouts        int64
	RTCPReports     int64   // RTCP report blocks (SR/RR) received
	RTCPLossSum     float64 // sum of fraction_lost (0..1) over report blocks
	RTCPLossMax     float64
	RTCPJitterSum   int64 // RTP timestamp units (clock rate unknown here): never shown as ms
	RTCPJitterMax   int64
}

func (w KPIWindow) empty() bool { return w == KPIWindow{} }

// callMethod reports whether a method belongs to call signaling. The window
// totals (and so the capacity report's retransmission rate) leave out
// keepalive and registration traffic: an unanswered trunk OPTIONS ping is
// retransmitted by design and would swamp the rate during a quiet test. The
// Prometheus counters still count every method.
func callMethod(m string) bool {
	switch m {
	case "INVITE", "ACK", "BYE", "CANCEL", "UPDATE", "PRACK", "REFER", "INFO", "MESSAGE":
		return true
	}
	return false
}

// FlushKPI returns the accumulated totals and resets them.
func (c *Collector) FlushKPI() KPIWindow {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.kpi
	c.kpi = KPIWindow{}
	return w
}

// rtcpPacket is the subset of heplify's RTCP JSON that is used. Only
// counters are read; SSRCs and addresses are not stored.
type rtcpPacket struct {
	Type   int    `json:"type"`
	SSRC   uint32 `json:"ssrc"`
	Sender struct {
		NTPSec  uint32 `json:"ntp_timestamp_sec"`
		NTPFrac uint32 `json:"ntp_timestamp_usec"` // heplify's name; it is the NTP fraction word
	} `json:"sender_information"`
	ReportBlocks []struct {
		SourceSSRC   uint32 `json:"source_ssrc"`
		LSR          uint32 `json:"lsr"`
		DLSR         uint32 `json:"dlsr"`
		FractionLost uint8  `json:"fraction_lost"`
		Jitter       uint32 `json:"ia_jitter"`
	} `json:"report_blocks"`
}

// ingestRTCP counts the report blocks of one SR/RR (HEP type 5, JSON payload).
func (c *Collector) ingestRTCP(p *Packet) {
	var r rtcpPacket
	if err := json.Unmarshal(p.Payload, &r); err != nil || (r.Type != 200 && r.Type != 201) {
		c.m.ignored.WithLabelValues("rtcp_unparsed").Inc()
		return
	}
	c.m.rtcp.WithLabelValues("report").Add(float64(len(r.ReportBlocks)))
	c.mu.Lock()
	defer c.mu.Unlock()
	c.observeRTT(p, &r)
	for _, b := range r.ReportBlocks {
		loss := float64(b.FractionLost) / 256 // RFC 3550 6.4.1: fixed point with the binary point at the left edge
		c.kpi.RTCPReports++
		c.kpi.RTCPLossSum += loss
		if loss > c.kpi.RTCPLossMax {
			c.kpi.RTCPLossMax = loss
		}
		c.kpi.RTCPJitterSum += int64(b.Jitter)
		if int64(b.Jitter) > c.kpi.RTCPJitterMax {
			c.kpi.RTCPJitterMax = int64(b.Jitter)
		}
	}
}

// WriteKPIWindow stores one flushed window. start is the window's start; an
// empty window is not written (no row = no data, never a fake zero).
func WriteKPIWindow(ctx context.Context, pool *pgxpool.Pool, node string, start time.Time, length time.Duration, w KPIWindow) error {
	if w.empty() || pool == nil {
		return nil
	}
	_, err := pool.Exec(ctx, `INSERT INTO sip_kpi_windows
		(window_start, window_len, node_id, messages, retransmissions, dup_final, timeouts,
		 rtcp_reports, rtcp_loss_sum, rtcp_loss_max, rtcp_jitter_sum, rtcp_jitter_max)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		ON CONFLICT (window_start, window_len, node_id) DO UPDATE SET
		 messages = sip_kpi_windows.messages + EXCLUDED.messages,
		 retransmissions = sip_kpi_windows.retransmissions + EXCLUDED.retransmissions,
		 dup_final = sip_kpi_windows.dup_final + EXCLUDED.dup_final,
		 timeouts = sip_kpi_windows.timeouts + EXCLUDED.timeouts,
		 rtcp_reports = sip_kpi_windows.rtcp_reports + EXCLUDED.rtcp_reports,
		 rtcp_loss_sum = sip_kpi_windows.rtcp_loss_sum + EXCLUDED.rtcp_loss_sum,
		 rtcp_loss_max = GREATEST(sip_kpi_windows.rtcp_loss_max, EXCLUDED.rtcp_loss_max),
		 rtcp_jitter_sum = sip_kpi_windows.rtcp_jitter_sum + EXCLUDED.rtcp_jitter_sum,
		 rtcp_jitter_max = GREATEST(sip_kpi_windows.rtcp_jitter_max, EXCLUDED.rtcp_jitter_max)`,
		start, int(length/time.Second), node, w.Messages, w.Retransmissions, w.DupFinal, w.Timeouts,
		w.RTCPReports, w.RTCPLossSum, w.RTCPLossMax, w.RTCPJitterSum, w.RTCPJitterMax)
	return err
}
