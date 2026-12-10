package processor

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/pumper/monitoring/internal/agent"
	"github.com/pumper/monitoring/internal/agent/hostmetrics"
	"github.com/pumper/monitoring/internal/agent/queue"
	"github.com/pumper/monitoring/internal/event"
)

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// systemEvent stores node samples and updates gauges.
func (p *Processor) systemEvent(ctx context.Context, tx pgx.Tx, e *event.Event) error {
	node := e.NodeID
	kind := map[string]string{"HEARTBEAT": "heartbeat", "host_metrics": "host", "fs_status": "fs_status",
		"gap": "gap", "gateway_state": "gateway_state"}[e.EventType]
	if _, err := tx.Exec(ctx, `INSERT INTO nodes (node_id, agent_version, core_uuid) VALUES ($1,$2,$3)
		ON CONFLICT (node_id) DO UPDATE SET last_seen=now(), agent_version=EXCLUDED.agent_version,
		core_uuid=COALESCE(EXCLUDED.core_uuid, nodes.core_uuid)`, node, e.AgentVersion, nullStr(e.CoreUUID)); err != nil {
		return err
	}
	if e.EventType == "agent_status" {
		var s agent.Status
		if err := json.Unmarshal(e.Data, &s); err == nil {
			p.agentStatus(node, &s, e)
		}
		_, err := tx.Exec(ctx, `INSERT INTO agent_status (node_id, reported_at, status) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`,
			node, e.OccurredAt, []byte(e.Data))
		return err
	}
	if kind != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO node_samples (node_id, at, kind, event_id, data) VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`,
			node, e.OccurredAt, kind, e.EventID, []byte(e.Data)); err != nil {
			return err
		}
	}
	switch e.EventType {
	case "HEARTBEAT":
		var d map[string]any
		_ = json.Unmarshal(e.Data, &d)
		for k, g := range map[string]func(float64){
			"session_count": p.M.FSSessions.WithLabelValues(node).Set, "max_sessions": p.M.FSMaxSessions.WithLabelValues(node).Set,
			"sps_last": p.M.FSSPS.WithLabelValues(node).Set, "sps_limit": p.M.FSSPSLimit.WithLabelValues(node).Set,
			"idle_cpu": p.M.FSIdleCPU.WithLabelValues(node).Set,
		} {
			if v, ok := d[k].(float64); ok {
				g(v)
			}
		}
		if v, ok := d["fs_version"].(string); ok {
			_, _ = tx.Exec(ctx, `UPDATE nodes SET fs_version=$2, hostname=$3 WHERE node_id=$1`, node, v, d["hostname"])
		}
	case "gateway_state":
		var d struct {
			Gateway, State, PingStatus string
			Status                     *int
		}
		var raw map[string]any
		_ = json.Unmarshal(e.Data, &raw)
		d.Gateway, _ = raw["gateway"].(string)
		d.State, _ = raw["state"].(string)
		d.PingStatus, _ = raw["ping_status"].(string)
		if d.Gateway == "" {
			return nil
		}
		return p.gatewayChange(ctx, tx, node, d.Gateway, d.State, d.PingStatus, e)
	case "fs_status":
		var s agent.FSStatus
		if json.Unmarshal(e.Data, &s) != nil {
			return nil
		}
		for _, g := range s.Gateways {
			if g == nil || g.Name == "" {
				continue
			}
			p.M.GatewayUp.WithLabelValues(node, g.Name).Set(b2f(strings.EqualFold(g.Status, "UP")))
			if g.State != "NOREG" {
				p.M.GatewayRegistered.WithLabelValues(node, g.Name).Set(b2f(g.State == "REGED"))
			} else {
				p.M.GatewayRegistered.DeleteLabelValues(node, g.Name)
			}
			if g.PingTime != nil {
				p.M.GatewayPingMs.WithLabelValues(node, g.Name).Set(*g.PingTime)
			}
			for k, v := range map[string]*int64{"in": g.CallsIn, "out": g.CallsOut, "failed_in": g.FailedCallsIn, "failed_out": g.FailedCallsOut} {
				if v != nil {
					p.M.GatewayCalls.WithLabelValues(node, g.Name, k).Set(float64(*v))
				}
			}
			if err := p.gatewayChange(ctx, tx, node, g.Name, g.State, g.Status, e); err != nil {
				return err
			}
		}
		if s.Status != nil {
			if s.Status.Sessions != nil {
				p.M.FSSessions.WithLabelValues(node).Set(float64(*s.Status.Sessions))
			}
			if s.Status.SPSLimit != nil {
				p.M.FSSPSLimit.WithLabelValues(node).Set(float64(*s.Status.SPSLimit))
			}
			if s.Status.MaxSessions != nil {
				p.M.FSMaxSessions.WithLabelValues(node).Set(float64(*s.Status.MaxSessions))
			}
		}
	case "host_metrics":
		var h hostmetrics.Snapshot
		if json.Unmarshal(e.Data, &h) != nil {
			return nil
		}
		if h.CPUPercent != nil {
			p.M.HostCPU.WithLabelValues(node).Set(*h.CPUPercent)
		}
		if h.MemUsed != nil {
			p.M.HostMemUsed.WithLabelValues(node).Set(float64(*h.MemUsed))
		}
		if h.MemTotal != nil {
			p.M.HostMemTotal.WithLabelValues(node).Set(float64(*h.MemTotal))
		}
		if h.Load1 != nil {
			p.M.HostLoad1.WithLabelValues(node).Set(*h.Load1)
		}
		for _, f := range h.Filesystems {
			if f.TotalBytes > 0 {
				p.M.HostFSUsedRatio.WithLabelValues(node, f.Mount).Set(1 - float64(f.AvailBytes)/float64(f.TotalBytes))
			}
		}
		for i, n := range h.Net {
			if i >= 16 {
				break
			}
			p.M.HostNetBytes.WithLabelValues(node, n.Name, "rx").Set(float64(n.RxBytes))
			p.M.HostNetBytes.WithLabelValues(node, n.Name, "tx").Set(float64(n.TxBytes))
		}
		for _, g := range h.Groups {
			p.M.GroupProcs.WithLabelValues(node, g.Name).Set(float64(g.Procs))
			p.M.GroupRSS.WithLabelValues(node, g.Name).Set(float64(g.RSSBytes))
			p.M.GroupThreads.WithLabelValues(node, g.Name).Set(float64(g.Threads))
			if g.CPUPercent != nil {
				p.M.GroupCPU.WithLabelValues(node, g.Name).Set(*g.CPUPercent)
			}
			if g.FDs != nil {
				p.M.GroupFDs.WithLabelValues(node, g.Name).Set(float64(*g.FDs))
			}
		}
	case "gap":
		var g queue.Gap
		if json.Unmarshal(e.Data, &g) == nil {
			for t, n := range g.ByType {
				p.M.Gaps.WithLabelValues(node, t).Add(float64(n))
			}
		}
	}
	return nil
}

func (p *Processor) gatewayChange(ctx context.Context, tx pgx.Tx, node, gw, state, ping string, e *event.Event) error {
	key := node + "/" + gw
	p.mu.Lock()
	prev, known := p.gwState[key]
	changed := known && (prev.state != state || !strings.EqualFold(prev.ping, ping))
	p.gwState[key] = gwInfo{state, ping}
	p.mu.Unlock()
	if changed {
		p.M.GatewayFlaps.WithLabelValues(node, gw).Inc()
	}
	_, err := tx.Exec(ctx, `
INSERT INTO gateway_states (node_id, gateway, state, ping_status, changed_at, last_seen, flap_count)
VALUES ($1,$2,$3,$4,$5,$5,0)
ON CONFLICT (node_id, gateway) DO UPDATE SET
  flap_count = gateway_states.flap_count + CASE WHEN gateway_states.state IS DISTINCT FROM EXCLUDED.state
      OR upper(gateway_states.ping_status) IS DISTINCT FROM upper(EXCLUDED.ping_status) THEN 1 ELSE 0 END,
  changed_at = CASE WHEN gateway_states.state IS DISTINCT FROM EXCLUDED.state
      OR upper(gateway_states.ping_status) IS DISTINCT FROM upper(EXCLUDED.ping_status) THEN EXCLUDED.changed_at ELSE gateway_states.changed_at END,
  state = EXCLUDED.state, ping_status = EXCLUDED.ping_status, last_seen = EXCLUDED.last_seen`,
		node, gw, nullStr(state), nullStr(ping), e.OccurredAt)
	if err != nil {
		return err
	}
	if changed || !known {
		_, err = tx.Exec(ctx, `INSERT INTO gateway_state_changes (node_id, gateway, at, state, ping_status) VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`,
			node, gw, e.OccurredAt, nullStr(state), nullStr(ping))
	}
	return err
}

func (p *Processor) agentStatus(node string, s *agent.Status, e *event.Event) {
	p.M.AgentConnected.WithLabelValues(node).Set(b2f(s.Connected))
	p.M.AgentQueueDepth.WithLabelValues(node).Set(float64(s.QueueDepth))
	p.M.AgentQueueBytes.WithLabelValues(node).Set(float64(s.QueueBytes))
	p.M.AgentLastStatus.WithLabelValues(node).Set(float64(e.OccurredAt.Unix()))
	if s.LastEventAt != nil {
		p.M.AgentLastEvent.WithLabelValues(node).Set(float64(s.LastEventAt.Unix()))
	}
	if s.ClockOffsetMs != nil {
		p.M.AgentClockOffset.WithLabelValues(node).Set(float64(*s.ClockOffsetMs))
	}
	if s.HeplifyDrops != nil {
		p.M.HeplifyDrops.WithLabelValues(node).Set(float64(*s.HeplifyDrops))
	}
	for kind, m := range map[string]map[string]int64{"received": s.Received, "sent": s.Sent, "dropped": s.Dropped, "enqueued": s.Enqueued} {
		for t, v := range m {
			if strings.HasPrefix(t, "reader_drop:") {
				p.M.AgentCounter.WithLabelValues(node, "reader_dropped", strings.TrimPrefix(t, "reader_drop:")).Set(float64(v))
				continue
			}
			if event.KindOf(t) == "" {
				continue // bounded label set
			}
			p.M.AgentCounter.WithLabelValues(node, kind, t).Set(float64(v))
		}
	}
	p.M.AgentCounter.WithLabelValues(node, "transport_errors", "all").Set(float64(s.TransportErrors))
	p.M.AgentCounter.WithLabelValues(node, "reconnects", "all").Set(float64(s.Reconnects))
}
