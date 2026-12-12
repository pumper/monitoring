package sipkpi

import "github.com/prometheus/client_golang/prometheus"

type metrics struct {
	messages        *prometheus.CounterVec   // method, kind, direction, gateway, proto
	responses       *prometheus.CounterVec   // method, code, class, producer, gateway, direction
	initialInvites  *prometheus.CounterVec   // gateway, direction
	retrans         *prometheus.CounterVec   // kind, method, gateway, direction
	dupFinal        *prometheus.CounterVec   // method, gateway, direction
	timeouts        *prometheus.CounterVec   // method, gateway, direction
	delay           *prometheus.HistogramVec // kind(trying,srd,ack,bye,invite_final), gateway, direction
	optionsRTT      *prometheus.HistogramVec // gateway
	orphanResponses *prometheus.CounterVec   // method
	ignored         *prometheus.CounterVec   // reason
	dropped         *prometheus.CounterVec   // reason
	unknownInvites  prometheus.Counter
	sourceEvents    *prometheus.CounterVec // category
	txGauge         prometheus.Gauge
	srcGauge        prometheus.Gauge
	HEPPackets      *prometheus.CounterVec // listener, result
	rtcp            *prometheus.CounterVec // kind
}

var delayBuckets = []float64{1, 2, 5, 10, 20, 50, 100, 200, 300, 500, 750, 1000, 1500, 2000, 3000, 5000, 10000, 20000, 32000}

func newMetrics(reg prometheus.Registerer) *metrics {
	m := &metrics{
		messages: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sipkpi_messages_total",
			Help: "SIP messages seen by sip-kpi (all methods, including those HOMER does not store)."}, []string{"method", "kind", "direction", "gateway", "proto"}),
		responses: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sipkpi_responses_total",
			Help: "SIP responses by CSeq method, code, producer (pbx, trunk, unknown), gateway and direction of the request."},
			[]string{"method", "code", "class", "producer", "gateway", "direction"}),
		initialInvites: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sipkpi_initial_invites_total",
			Help: "Initial INVITEs (no To-tag, first transmission)."}, []string{"gateway", "direction"}),
		retrans: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sipkpi_retransmissions_total",
			Help: "Retransmitted requests and responses (same transaction key seen again)."}, []string{"kind", "method", "gateway", "direction"}),
		dupFinal: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sipkpi_duplicate_final_responses_total",
			Help: "Final responses seen more than once in a transaction."}, []string{"method", "gateway", "direction"}),
		timeouts: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sipkpi_transaction_timeouts_total",
			Help: "Transactions without a final response within 64*T1 (timer B/F expiry indicator)."}, []string{"method", "gateway", "direction"}),
		delay: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "sipkpi_delay_ms",
			Help:    "SIP-level delays: trying (INVITE->100), srd (INVITE->first non-100 provisional), invite_final, ack (2xx->ACK), bye (BYE->final).",
			Buckets: delayBuckets}, []string{"kind", "gateway", "direction"}),
		optionsRTT: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "sipkpi_options_rtt_ms",
			Help: "OPTIONS round-trip time per trunk gateway (OPTIONS are not stored in HOMER).", Buckets: delayBuckets}, []string{"gateway"}),
		orphanResponses: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sipkpi_orphan_responses_total",
			Help: "Responses whose request was not seen."}, []string{"method"}),
		ignored: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sipkpi_ignored_packets_total",
			Help: "Packets ignored (not_sip, keepalive, malformed)."}, []string{"reason"}),
		dropped: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sipkpi_dropped_total",
			Help: "sip-kpi own drops (bounded tables full, queue full)."}, []string{"reason"}),
		unknownInvites: prometheus.NewCounter(prometheus.CounterOpts{Name: "sipkpi_unknown_source_invites_total",
			Help: "Initial INVITEs from addresses that are neither PBX, trunk peer nor a registered client."}),
		sourceEvents: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sipkpi_source_events_total",
			Help: "Per-source security events (unknown_invite, resp_401, resp_403, resp_407, discarded_method). Sources are in PostgreSQL Top-N tables, never labels."},
			[]string{"category"}),
		txGauge:  prometheus.NewGauge(prometheus.GaugeOpts{Name: "sipkpi_transactions", Help: "Open transactions tracked."}),
		srcGauge: prometheus.NewGauge(prometheus.GaugeOpts{Name: "sipkpi_sources", Help: "Sources tracked."}),
		rtcp: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sipkpi_rtcp_total",
			Help: "RTCP SR/RR report blocks received over HEP type 5."}, []string{"kind"}),
		HEPPackets: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "sipkpi_hep_packets_total",
			Help: "HEP packets received by listener and result."}, []string{"listener", "result"}),
	}
	if reg != nil {
		reg.MustRegister(m.messages, m.responses, m.initialInvites, m.retrans, m.dupFinal, m.timeouts, m.delay, m.optionsRTT,
			m.orphanResponses, m.ignored, m.dropped, m.unknownInvites, m.sourceEvents, m.txGauge, m.srcGauge, m.HEPPackets, m.rtcp)
	}
	return m
}
