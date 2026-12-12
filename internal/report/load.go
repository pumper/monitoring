package report

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pumper/monitoring/internal/kpi"
)

// LoadRun reads a test run.
func LoadRun(ctx context.Context, pool *pgxpool.Pool, id int64) (Run, error) {
	var r Run
	var cps []byte
	err := pool.QueryRow(ctx, `SELECT id, label, start_at, end_at, planned_cps, planned_aht_s, planned_erlang FROM test_runs WHERE id=$1`, id).
		Scan(&r.ID, &r.Label, &r.Start, &r.End, &cps, &r.PlannedAHTs, &r.PlannedErlang)
	if err == pgx.ErrNoRows {
		return r, fmt.Errorf("test run %d not found", id)
	}
	r.PlannedCPS = cps
	return r, err
}

// LoadSlots reads the totals rows of traffic class test_run inside the run
// window, summed over nodes (node is "" for all nodes).
func LoadSlots(ctx context.Context, pool *pgxpool.Pool, run Run, slotLen int, node string) ([]*kpi.Slot, error) {
	rows, err := pool.Query(ctx, `SELECT slot_start, node_id, counters, histograms, maps FROM kpi_slots
		WHERE slot_len=$1 AND traffic_class='test_run' AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group='*'
		  AND slot_start >= $2 AND slot_start < $3 AND ($4 = '' OR node_id = $4)
		ORDER BY slot_start`, slotLen, run.Start.Add(-time.Duration(slotLen)*time.Second+time.Second), run.End, node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	merged := map[time.Time]*kpi.Slot{}
	for rows.Next() {
		var st time.Time
		var nodeID string
		var cb, hb, mb []byte
		if err := rows.Scan(&st, &nodeID, &cb, &hb, &mb); err != nil {
			return nil, err
		}
		s := kpi.NewSlot(kpi.Key{Start: st.UTC(), Len: slotLen, Node: nodeID, InGateway: "*", OutGateway: "*", CallType: "*", DestGroup: "*", TrafficClass: "test_run"})
		var h struct {
			H      map[string]*kpi.Hist `json:"h"`
			CPSIn  []int32              `json:"cps_in"`
			CPSOut []int32              `json:"cps_out"`
		}
		if err := json.Unmarshal(cb, &s.C); err != nil {
			return nil, fmt.Errorf("counters: %w", err)
		}
		if err := json.Unmarshal(hb, &h); err != nil {
			return nil, fmt.Errorf("histograms: %w", err)
		}
		if err := json.Unmarshal(mb, &s.M); err != nil {
			return nil, fmt.Errorf("maps: %w", err)
		}
		if h.H != nil {
			s.H = h.H
		}
		copy(s.CPSIn, h.CPSIn)
		copy(s.CPSOut, h.CPSOut)
		if m := merged[st]; m != nil {
			m.Merge(s)
		} else {
			merged[st] = s
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]*kpi.Slot, 0, len(merged))
	for _, s := range merged {
		out = append(out, s)
	}
	return out, nil
}

// LoadHost reads host CPU/memory and FreeSWITCH session samples in the run
// window.
func LoadHost(ctx context.Context, pool *pgxpool.Pool, run Run, node string) ([]HostSample, error) {
	rows, err := pool.Query(ctx, `SELECT at, kind,
		  (data->>'cpu_percent')::float8 AS cpu,
		  CASE WHEN (data->>'mem_total_bytes')::float8 > 0 THEN 100 * (data->>'mem_used_bytes')::float8 / (data->>'mem_total_bytes')::float8 END AS mem,
		  (data->>'session_count')::float8 AS sessions
		FROM node_samples WHERE kind IN ('host','heartbeat') AND at >= $1 AND at < $2 AND ($3 = '' OR node_id = $3)`, run.Start, run.End, node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HostSample
	for rows.Next() {
		var h HostSample
		var kind string
		if err := rows.Scan(&h.At, &kind, &h.CPUPct, &h.MemUsedPct, &h.SessionsMax); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// LoadSIPWindows reads the sip-kpi windows that start inside the run.
func LoadSIPWindows(ctx context.Context, pool *pgxpool.Pool, run Run, node string) ([]SIPWindow, error) {
	rows, err := pool.Query(ctx, `SELECT window_start, window_len, messages, retransmissions, rtcp_reports, rtcp_loss_sum, rtcp_loss_max
		FROM sip_kpi_windows WHERE window_start >= $1 AND window_start < $2 AND ($3 = '' OR node_id = $3)`, run.Start, run.End, node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SIPWindow
	for rows.Next() {
		var w SIPWindow
		if err := rows.Scan(&w.Start, &w.Len, &w.Messages, &w.Retrans, &w.RTCPReports, &w.RTCPLossSum, &w.RTCPLossMax); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}
