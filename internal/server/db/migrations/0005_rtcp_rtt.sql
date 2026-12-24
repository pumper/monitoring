-- RTCP round-trip time between FreeSWITCH and the far end of one leg, written
-- by sip-kpi. Joined to legs by SIP Call-ID. No row = not measured.
CREATE TABLE rtcp_rtt (
    window_start timestamptz      NOT NULL,
    node_id      text             NOT NULL,
    sip_call_id  text             NOT NULL,
    samples      bigint           NOT NULL,
    sum_ms       double precision NOT NULL,
    max_ms       double precision NOT NULL,
    PRIMARY KEY (sip_call_id, window_start, node_id)
);
CREATE INDEX idx_rtcp_rtt_time ON rtcp_rtt (window_start);
