package processor

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/pumper/monitoring/internal/kpi"
)

// Metrics of the processor. Labels are bounded: node_id, gateway (capped by
// config), event_type, kind, result.
type Metrics struct {
	events         *prometheus.CounterVec
	errors         *prometheus.CounterVec
	calls          *prometheus.CounterVec
	lag            prometheus.Gauge
	eventAge       prometheus.Gauge
	slotRecomputes prometheus.Counter

	// Call KPI counters (incremented once per call, at its first
	// finalization). Labels: node_id, gateway_in, gateway_out (capped to the
	// configured gateway set, others "other"), call_type, traffic_class.
	KCalls        *prometheus.CounterVec // + outcome: answered, failed, blocked
	KBids         *prometheus.CounterVec
	KSeizures     *prometheus.CounterVec
	KAnswered     *prometheus.CounterVec // seizure answered
	KBidsAnswered *prometheus.CounterVec
	KInv          *prometheus.CounterVec // invites by class: total, 3xx, 200, seer, isa, ner
	KEligible     *prometheus.CounterVec
	KBlocked      *prometheus.CounterVec   // + reason
	KCodes        *prometheus.CounterVec   // + code_class, producer
	KDelay        *prometheus.HistogramVec // + kind: d_create, srd, pdd, answer
	KHold         *prometheus.HistogramVec // + kind: aht, act (seconds)
	KMOS          *prometheus.HistogramVec
	KRTP          *prometheus.CounterVec   // + dir, kind: expected, lost
	KJitter       *prometheus.HistogramVec // worst-direction RMS jitter per relayed call (ms)
	KMedia        *prometheus.CounterVec   // + media: relayed, bypassed, no_stats
	KOccupancy    *prometheus.CounterVec   // + kind: in, out, bridged (seconds, added at finalization)

	// Node and agent gauges from HEARTBEAT / fs_status / agent_status.
	FSSessions, FSMaxSessions, FSSPS, FSSPSLimit, FSIdleCPU *prometheus.GaugeVec
	GatewayUp, GatewayRegistered, GatewayPingMs             *prometheus.GaugeVec
	GatewayCalls                                            *prometheus.GaugeVec // node, gateway, kind (in,out,failed_in,failed_out)
	GatewayFlaps                                            *prometheus.CounterVec
	AgentConnected, AgentQueueDepth, AgentQueueBytes        *prometheus.GaugeVec
	AgentCounter                                            *prometheus.GaugeVec // node, kind, event_type (cumulative from agent)
	AgentLastEvent, AgentLastStatus                         *prometheus.GaugeVec
	AgentClockOffset, HeplifyDrops                          *prometheus.GaugeVec
	Gaps                                                    *prometheus.CounterVec
	HostCPU, HostMemUsed, HostMemTotal, HostLoad1           *prometheus.GaugeVec
	HostFSUsedRatio                                         *prometheus.GaugeVec // node, mount
	HostNetBytes                                            *prometheus.GaugeVec // node, iface, dir
	GroupCPU, GroupRSS, GroupThreads, GroupFDs, GroupProcs  *prometheus.GaugeVec
}

func gv(name, help string, labels ...string) *prometheus.GaugeVec {
	return prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: name, Help: help}, labels)
}

// NewMetrics registers processor metrics.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	kl := []string{"node_id", "gateway_in", "gateway_out", "call_type", "traffic_class"}
	cv := func(name, help string, extra ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, append(append([]string{}, kl...), extra...))
	}
	hv := func(name, help string, b []float64, extra ...string) *prometheus.HistogramVec {
		return prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: name, Help: help, Buckets: b}, append(append([]string{}, kl...), extra...))
	}
	m := &Metrics{
		KCalls:        cv("pbx_calls_total", "Finalized calls.", "outcome"),
		KBids:         cv("pbx_bids_total", "Inbound bids (initial INVITE on an inbound trunk, from ESL A-leg)."),
		KSeizures:     cv("pbx_seizures_total", "Outbound seizures (B-leg INVITE sent on a gateway)."),
		KAnswered:     cv("pbx_seizures_answered_total", "Answered seizures (final 2xx on the outbound INVITE)."),
		KBidsAnswered: cv("pbx_bids_answered_total", "Answered bids."),
		KInv:          cv("pbx_invites_total", "Outbound INVITE outcome counters for SER/SEER/ISA/NER (class: total, 3xx, 200, seer, isa, ner).", "class"),
		KEligible:     cv("pbx_forward_eligible_total", "A-leg calls eligible for forwarding."),
		KBlocked:      cv("pbx_internal_blocked_total", "Eligible A-leg calls without a B-leg, by reason.", "reason"),
		KCodes:        cv("pbx_final_responses_total", "Final response class by producer.", "code_class", "producer"),
		KDelay:        hv("pbx_signaling_delay_ms", "Signaling delays from ESL: d_create, srd, pdd, answer.", []float64{5, 10, 20, 50, 100, 200, 300, 500, 750, 1000, 1500, 2000, 3000, 5000, 10000, 20000, 30000}, "kind"),
		KHold:         hv("pbx_holding_seconds", "AHT (release - outbound INVITE) and ACT (release - answer).", []float64{1, 5, 10, 20, 30, 60, 90, 120, 180, 300, 600, 1200, 3600}, "kind"),
		KMOS:          hv("pbx_call_mos", "Worst-direction E-model MOS per relayed call.", []float64{1.5, 2, 2.5, 3, 3.25, 3.5, 3.75, 4, 4.1, 4.2, 4.3, 4.4, 4.5}),
		KRTP:          cv("pbx_rtp_packets_total", "RTP packets per direction (a = from caller side, b = from callee side): expected, lost.", "dir", "kind"),
		KJitter:       hv("pbx_call_jitter_ms", "Worst-leg RMS jitter per relayed call in ms (root of FreeSWITCH interarrival variance, ms^2). Bypassed calls are absent.", kpi.JitterBucketsMs),
		KMedia:        cv("pbx_media_calls_total", "Answered calls by media handling: relayed, bypassed, no_stats.", "media"),
		KOccupancy:    cv("pbx_occupancy_seconds_total", "Channel occupancy added at call finalization (in, out, bridged). Slot-accurate Erlang is in PostgreSQL kpi_slots.", "kind"),

		events:         prometheus.NewCounterVec(prometheus.CounterOpts{Name: "monitoring_processor_events_total", Help: "Events processed by type and result (new, duplicate, too_old)."}, []string{"event_type", "result"}),
		errors:         prometheus.NewCounterVec(prometheus.CounterOpts{Name: "monitoring_processor_errors_total", Help: "Processor errors by stage."}, []string{"stage"}),
		calls:          prometheus.NewCounterVec(prometheus.CounterOpts{Name: "monitoring_processor_calls_finalized_total", Help: "Call finalizations (re-finalizations included)."}, []string{"call_type", "traffic_class"}),
		lag:            prometheus.NewGauge(prometheus.GaugeOpts{Name: "monitoring_processor_jetstream_pending", Help: "Messages pending for the processor consumer."}),
		eventAge:       prometheus.NewGauge(prometheus.GaugeOpts{Name: "monitoring_processor_last_message_age_seconds", Help: "Age of the last processed JetStream message."}),
		slotRecomputes: prometheus.NewCounter(prometheus.CounterOpts{Name: "monitoring_processor_slot_recomputes_total", Help: "Day-windows of KPI slots recomputed."}),

		FSSessions:    gv("freeswitch_sessions", "Active sessions (HEARTBEAT Session-Count).", "node_id"),
		FSMaxSessions: gv("freeswitch_max_sessions", "Configured max sessions.", "node_id"),
		FSSPS:         gv("freeswitch_sessions_per_second", "Sessions per second (HEARTBEAT Session-Per-Sec-Last).", "node_id"),
		FSSPSLimit:    gv("freeswitch_sessions_per_second_limit", "Configured sessions-per-second limit (HEARTBEAT Session-Per-Sec).", "node_id"),
		FSIdleCPU:     gv("freeswitch_idle_cpu_percent", "FreeSWITCH reported idle CPU.", "node_id"),

		GatewayUp:         gv("freeswitch_gateway_up", "1 when the gateway OPTIONS ping status is UP.", "node_id", "gateway"),
		GatewayRegistered: gv("freeswitch_gateway_registered", "1 when REGED; 0 when registering but not REGED; absent for NOREG gateways.", "node_id", "gateway"),
		GatewayPingMs:     gv("freeswitch_gateway_ping_ms", "OPTIONS ping time reported by sofia (ms).", "node_id", "gateway"),
		GatewayCalls:      gv("freeswitch_gateway_calls", "sofia gateway call counters (cumulative since gateway start).", "node_id", "gateway", "kind"),
		GatewayFlaps:      prometheus.NewCounterVec(prometheus.CounterOpts{Name: "freeswitch_gateway_state_changes_total", Help: "Gateway state or ping-status changes."}, []string{"node_id", "gateway"}),

		AgentConnected:   gv("monitoring_agent_esl_connected", "1 when the agent is connected to ESL.", "node_id"),
		AgentQueueDepth:  gv("monitoring_agent_queue_events", "Agent queue depth (events).", "node_id"),
		AgentQueueBytes:  gv("monitoring_agent_queue_bytes", "Agent queue size (bytes).", "node_id"),
		AgentCounter:     gv("monitoring_agent_events", "Agent cumulative counters by kind (received, sent, dropped) and event type.", "node_id", "kind", "event_type"),
		AgentLastEvent:   gv("monitoring_agent_last_event_timestamp_seconds", "Time of the last ESL event seen by the agent.", "node_id"),
		AgentLastStatus:  gv("monitoring_agent_last_status_timestamp_seconds", "Time of the last agent_status message.", "node_id"),
		AgentClockOffset: gv("monitoring_agent_clock_offset_ms", "Agent receive time minus FreeSWITCH event time (ms).", "node_id"),
		HeplifyDrops:     gv("monitoring_heplify_hep_dropped", "heplify HEP send drops + errors reported via the agent (cumulative).", "node_id"),
		Gaps:             prometheus.NewCounterVec(prometheus.CounterOpts{Name: "monitoring_agent_gap_events_total", Help: "Events lost by the agent, from gap records."}, []string{"node_id", "event_type"}),

		HostCPU:         gv("host_cpu_percent", "Host CPU busy percent.", "node_id"),
		HostMemUsed:     gv("host_memory_used_bytes", "Host memory used (total - available).", "node_id"),
		HostMemTotal:    gv("host_memory_total_bytes", "Host memory total.", "node_id"),
		HostLoad1:       gv("host_load1", "1-minute load average.", "node_id"),
		HostFSUsedRatio: gv("host_filesystem_used_ratio", "Used fraction of a monitored filesystem.", "node_id", "mount"),
		HostNetBytes:    gv("host_network_bytes", "Cumulative interface bytes.", "node_id", "iface", "dir"),
		GroupCPU:        gv("host_process_group_cpu_percent", "Process group CPU (percent of one core).", "node_id", "group"),
		GroupRSS:        gv("host_process_group_rss_bytes", "Process group RSS.", "node_id", "group"),
		GroupThreads:    gv("host_process_group_threads", "Process group threads.", "node_id", "group"),
		GroupFDs:        gv("host_process_group_fds", "Process group open fds.", "node_id", "group"),
		GroupProcs:      gv("host_process_group_processes", "Processes in the group.", "node_id", "group"),
	}
	if reg != nil {
		reg.MustRegister(m.KCalls, m.KBids, m.KSeizures, m.KAnswered, m.KBidsAnswered, m.KInv, m.KEligible, m.KBlocked,
			m.KCodes, m.KDelay, m.KHold, m.KMOS, m.KJitter, m.KRTP, m.KMedia, m.KOccupancy)
		reg.MustRegister(m.events, m.errors, m.calls, m.lag, m.eventAge, m.slotRecomputes,
			m.FSSessions, m.FSMaxSessions, m.FSSPS, m.FSSPSLimit, m.FSIdleCPU,
			m.GatewayUp, m.GatewayRegistered, m.GatewayPingMs, m.GatewayCalls, m.GatewayFlaps,
			m.AgentConnected, m.AgentQueueDepth, m.AgentQueueBytes, m.AgentCounter, m.AgentLastEvent, m.AgentLastStatus,
			m.AgentClockOffset, m.HeplifyDrops, m.Gaps,
			m.HostCPU, m.HostMemUsed, m.HostMemTotal, m.HostLoad1, m.HostFSUsedRatio, m.HostNetBytes,
			m.GroupCPU, m.GroupRSS, m.GroupThreads, m.GroupFDs, m.GroupProcs)
	}
	return m
}
