-- Per-window SIP retransmission and RTCP totals written by sip-kpi.
-- No row for a window = sip-kpi saw nothing (never a fake zero).
CREATE TABLE sip_kpi_windows (
    window_start     timestamptz      NOT NULL,
    window_len       integer          NOT NULL,
    node_id          text             NOT NULL,
    messages         bigint           NOT NULL DEFAULT 0,  -- all SIP messages seen, retransmissions included
    retransmissions  bigint           NOT NULL DEFAULT 0,
    dup_final        bigint           NOT NULL DEFAULT 0,
    timeouts         bigint           NOT NULL DEFAULT 0,
    rtcp_reports     bigint           NOT NULL DEFAULT 0,  -- SR/RR report blocks
    rtcp_loss_sum    double precision NOT NULL DEFAULT 0,  -- sum of fraction_lost (0..1)
    rtcp_loss_max    double precision NOT NULL DEFAULT 0,
    rtcp_jitter_sum  bigint           NOT NULL DEFAULT 0,  -- RTP timestamp units, codec clock unknown
    rtcp_jitter_max  bigint           NOT NULL DEFAULT 0,
    PRIMARY KEY (window_start, window_len, node_id)
);
CREATE INDEX idx_sip_kpi_windows_time ON sip_kpi_windows (window_start);
