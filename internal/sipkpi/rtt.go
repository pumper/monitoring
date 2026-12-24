package sipkpi

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Round-trip time between FreeSWITCH and the far end of one leg, from RTCP
// (RFC 3550 6.4.1): FreeSWITCH's sender report is timestamped when it leaves,
// the far end's report block echoes it (LSR) with the time it held it (DLSR).
//
//	RTT = arrival of the report block - departure of the SR - DLSR
//
// Both times come from the capture on the PBX host, so no clock sync with the
// far end is needed. Only reports arriving at FreeSWITCH are used: the other
// direction would measure FreeSWITCH's own turnaround, not the network.
const (
	srTTL      = time.Minute
	maxSR      = 100000
	maxRTTCall = 50000
	maxRTT     = 10 * time.Second
)

type srKey struct {
	cid  string
	ssrc uint32
	mid  uint32 // middle 32 bits of the NTP timestamp, what LSR echoes
}

// RTTAgg is the round-trip samples of one leg (SIP Call-ID) in a window.
type RTTAgg struct {
	N     int64
	SumMs float64
	MaxMs float64
}

// observeRTT must be called with c.mu held.
func (c *Collector) observeRTT(p *Packet, r *rtcpPacket) {
	if p.CorrID == "" {
		return
	}
	if r.Type == 200 && c.isPBX(p.Src.Addr()) && len(c.sr) < maxSR {
		mid := r.Sender.NTPSec<<16 | r.Sender.NTPFrac>>16
		c.sr[srKey{p.CorrID, r.SSRC, mid}] = p.Ts
	}
	if !c.isPBX(p.Dst.Addr()) {
		return
	}
	for _, b := range r.ReportBlocks {
		if b.LSR == 0 {
			continue
		}
		sent, ok := c.sr[srKey{p.CorrID, b.SourceSSRC, b.LSR}]
		if !ok {
			continue
		}
		rtt := p.Ts.Sub(sent) - time.Duration(float64(b.DLSR)/65536*float64(time.Second))
		if rtt < 0 || rtt > maxRTT {
			continue // inconsistent DLSR: no sample rather than a made-up one
		}
		a := c.rtt[p.CorrID]
		if a == nil {
			if len(c.rtt) >= maxRTTCall {
				c.m.dropped.WithLabelValues("rtt_table_full").Inc()
				continue
			}
			a = &RTTAgg{}
			c.rtt[p.CorrID] = a
		}
		ms := float64(rtt) / float64(time.Millisecond)
		a.N++
		a.SumMs += ms
		a.MaxMs = max(a.MaxMs, ms)
	}
}

// FlushRTT returns the per-leg samples, resets them and drops old sender reports.
func (c *Collector) FlushRTT(now time.Time) map[string]*RTTAgg {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, at := range c.sr {
		if now.Sub(at) > srTTL {
			delete(c.sr, k)
		}
	}
	out := c.rtt
	c.rtt = map[string]*RTTAgg{}
	return out
}

// WriteRTT stores one flushed window of per-leg round-trip samples.
func WriteRTT(ctx context.Context, pool *pgxpool.Pool, node string, start time.Time, m map[string]*RTTAgg) error {
	if len(m) == 0 || pool == nil {
		return nil
	}
	b := &pgx.Batch{}
	for cid, a := range m {
		b.Queue(`INSERT INTO rtcp_rtt (window_start, node_id, sip_call_id, samples, sum_ms, max_ms) VALUES ($1,$2,$3,$4,$5,$6)
			ON CONFLICT (sip_call_id, window_start, node_id) DO UPDATE SET samples = rtcp_rtt.samples + EXCLUDED.samples,
			 sum_ms = rtcp_rtt.sum_ms + EXCLUDED.sum_ms, max_ms = GREATEST(rtcp_rtt.max_ms, EXCLUDED.max_ms)`,
			start, node, cid, a.N, a.SumMs, a.MaxMs)
	}
	return pool.SendBatch(ctx, b).Close()
}
