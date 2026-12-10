-- Core schema of the monitoring database (NOT the HOMER database).
-- Append-only: never edit an applied migration; add a new file.

CREATE TABLE nodes (
    node_id       text PRIMARY KEY,
    first_seen    timestamptz NOT NULL DEFAULT now(),
    last_seen     timestamptz NOT NULL DEFAULT now(),
    agent_version text,
    core_uuid     text,
    fs_version    text,
    hostname      text
);

CREATE TABLE agent_status (
    node_id     text        NOT NULL,
    reported_at timestamptz NOT NULL,
    status      jsonb       NOT NULL,
    PRIMARY KEY (node_id, reported_at)
);
CREATE INDEX idx_agent_status_time ON agent_status (reported_at);

-- Heartbeat, host metrics, read-only command results, gap records.
CREATE TABLE node_samples (
    node_id    text        NOT NULL,
    at         timestamptz NOT NULL,
    kind       text        NOT NULL,   -- heartbeat | host | fs_status | gap
    event_id   text        NOT NULL,
    data       jsonb       NOT NULL,
    PRIMARY KEY (node_id, kind, at, event_id)
);
CREATE INDEX idx_node_samples_time ON node_samples (at);

-- Short-retention raw events (default 72 h), one partition per UTC day.
CREATE TABLE raw_events (
    event_id    text        NOT NULL,
    occurred_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    node_id     text        NOT NULL,
    event_type  text        NOT NULL,
    call_id     text,
    leg_id      text,
    envelope    jsonb       NOT NULL,
    PRIMARY KEY (event_id, occurred_at)
) PARTITION BY RANGE (occurred_at);
CREATE INDEX idx_raw_events_leg ON raw_events (leg_id);
CREATE INDEX idx_raw_events_call ON raw_events (call_id);

-- One row per FreeSWITCH channel (leg). Partitioned by the leg's creation day.
CREATE TABLE legs (
    leg_id                       text        NOT NULL,
    created_at                   timestamptz NOT NULL,
    call_id                      text        NOT NULL,
    node_id                      text        NOT NULL,
    core_uuid                    text,
    leg_role                     text        NOT NULL,   -- a_leg | b_leg | unknown
    parent_leg_id                text,
    direction                    text,                   -- FreeSWITCH Call-Direction of the channel
    test_traffic                 boolean     NOT NULL DEFAULT false,
    sip_call_id                  text,
    sip_from_tag                 text,
    sip_to_tag                   text,
    sofia_profile                text,
    gateway                      text,
    egress_gateway               text,
    caller_number                text,
    destination_number           text,
    callee_number                text,
    remote_ip                    text,
    read_codec                   text,
    write_codec                  text,
    media_bypassed               boolean,
    outgoing_at                  timestamptz,
    progress_at                  timestamptz,
    progress_media_at            timestamptz,
    answered_at                  timestamptz,
    bridged_at                   timestamptz,
    hangup_at                    timestamptz,
    hangup_complete_at           timestamptz,
    hangup_cause                 text,
    hangup_cause_q850            integer,
    sip_term_status              integer,
    sip_invite_failure_status    integer,
    sip_hangup_disposition       text,
    originate_disposition        text,
    proto_specific_hangup_cause  text,
    billmsec                     bigint,
    rtp                          jsonb,
    first_event_at               timestamptz NOT NULL,
    last_event_at                timestamptz NOT NULL,
    event_count                  integer     NOT NULL DEFAULT 0,
    updated_at                   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (leg_id, created_at)
) PARTITION BY RANGE (created_at);
CREATE INDEX idx_legs_leg ON legs (leg_id);
CREATE INDEX idx_legs_call ON legs (call_id);
CREATE INDEX idx_legs_sip_call_id ON legs (sip_call_id);
CREATE INDEX idx_legs_open ON legs (last_event_at) WHERE hangup_complete_at IS NULL;

-- One row per call (shared call id), derived from its legs at finalization.
CREATE TABLE calls (
    call_id              text        NOT NULL,
    start_at             timestamptz NOT NULL,
    end_at               timestamptz,
    node_id              text        NOT NULL,
    call_type            text        NOT NULL,   -- inbound | outbound | transit | internal | unknown
    traffic_class        text        NOT NULL,   -- production | test_run | test_excluded
    test_run_id          bigint,
    a_leg_id             text,
    b_leg_id             text,
    b_leg_count          integer     NOT NULL DEFAULT 0,
    in_gateway           text        NOT NULL DEFAULT '',
    out_gateway          text        NOT NULL DEFAULT '',
    destination_group    text        NOT NULL DEFAULT '',
    caller_number        text,
    destination_number   text,
    is_bid               boolean     NOT NULL DEFAULT false,
    is_seizure           boolean     NOT NULL DEFAULT false,
    answered             boolean     NOT NULL DEFAULT false,
    a_answered           boolean     NOT NULL DEFAULT false,
    b_created_at         timestamptz,
    b_progress_at        timestamptz,
    a_progress_at        timestamptz,
    answer_at            timestamptz,
    d_create_ms          double precision,
    srd_ms               double precision,
    pdd_ms               double precision,
    answer_delay_ms      double precision,
    aht_ms               double precision,
    act_ms               double precision,
    final_sip_code       integer,
    response_class       text,
    ner_category         text,
    producer             text,
    release_party        text,
    hangup_cause         text,
    a_hangup_cause       text,
    eligible             boolean     NOT NULL DEFAULT false,
    blocked              boolean     NOT NULL DEFAULT false,
    block_reason         text,
    media_bypassed       boolean,
    mos_worst            double precision,
    media                jsonb,
    sip_call_ids         text[]      NOT NULL DEFAULT '{}',
    legs_complete        boolean     NOT NULL DEFAULT false,
    finalized_at         timestamptz NOT NULL DEFAULT now(),
    finalize_count       integer     NOT NULL DEFAULT 1,
    PRIMARY KEY (call_id, start_at)
) PARTITION BY RANGE (start_at);
CREATE INDEX idx_calls_call ON calls (call_id);
CREATE INDEX idx_calls_end ON calls (end_at);
CREATE INDEX idx_calls_gw ON calls (in_gateway, out_gateway, start_at);
CREATE INDEX idx_calls_dest ON calls (destination_number);
CREATE INDEX idx_calls_caller ON calls (caller_number);
CREATE INDEX idx_calls_sip_ids ON calls USING gin (sip_call_ids);

-- KPI slots: 5 min base, 15 min / 1 h / 1 day roll-ups. '*' = all values of a dimension.
CREATE TABLE kpi_slots (
    slot_start        timestamptz NOT NULL,
    slot_len          integer     NOT NULL,          -- seconds
    node_id           text        NOT NULL,
    in_gateway        text        NOT NULL,
    out_gateway       text        NOT NULL,
    call_type         text        NOT NULL,
    destination_group text        NOT NULL,
    traffic_class     text        NOT NULL,
    counters          jsonb       NOT NULL,          -- see docs/kpi-catalog.md
    histograms        jsonb       NOT NULL,          -- fixed-bucket arrays, mergeable
    maps              jsonb       NOT NULL,          -- response codes, classes, producers, ...
    resources         jsonb,                         -- node total rows only
    finalized         boolean     NOT NULL DEFAULT false,
    computed_at       timestamptz NOT NULL DEFAULT now(),
    compute_count     integer     NOT NULL DEFAULT 1,
    PRIMARY KEY (slot_len, slot_start, node_id, in_gateway, out_gateway, call_type, destination_group, traffic_class)
);
CREATE INDEX idx_kpi_slots_time ON kpi_slots (slot_start);
CREATE INDEX idx_kpi_slots_gw ON kpi_slots (in_gateway, out_gateway, slot_start);

-- Top-N SIP sources written by sip-kpi (short retention).
CREATE TABLE sip_sources (
    window_start   timestamptz NOT NULL,
    window_len     integer     NOT NULL,
    node_id        text        NOT NULL,
    source_ip      inet        NOT NULL,
    category       text        NOT NULL,  -- unknown_invite | resp_401 | resp_403 | resp_407 | discarded_method:<M>
    count          bigint      NOT NULL,
    PRIMARY KEY (window_start, window_len, node_id, category, source_ip)
);
CREATE INDEX idx_sip_sources_time ON sip_sources (window_start);

CREATE TABLE test_runs (
    id               bigserial PRIMARY KEY,
    label            text        NOT NULL,
    start_at         timestamptz NOT NULL,
    end_at           timestamptz NOT NULL,
    planned_cps      jsonb,      -- owner's PLANNED profile, never measured
    planned_aht_s    double precision,
    planned_erlang   double precision,
    notes            text,
    created_at       timestamptz NOT NULL DEFAULT now(),
    CHECK (end_at > start_at)
);
CREATE INDEX idx_test_runs_time ON test_runs (start_at, end_at);

CREATE TABLE alert_annotations (
    id        bigserial PRIMARY KEY,
    at        timestamptz NOT NULL,
    end_at    timestamptz,
    source    text        NOT NULL,
    title     text        NOT NULL,
    text      text,
    tags      text[]      NOT NULL DEFAULT '{}'
);
CREATE INDEX idx_alert_annotations_time ON alert_annotations (at);

CREATE TABLE gateway_states (
    node_id      text        NOT NULL,
    gateway      text        NOT NULL,
    state        text,
    ping_status  text,
    status_code  integer,
    changed_at   timestamptz NOT NULL,
    last_seen    timestamptz NOT NULL,
    flap_count   bigint      NOT NULL DEFAULT 0,
    PRIMARY KEY (node_id, gateway)
);
CREATE TABLE gateway_state_changes (
    node_id     text        NOT NULL,
    gateway     text        NOT NULL,
    at          timestamptz NOT NULL,
    state       text,
    ping_status text,
    PRIMARY KEY (node_id, gateway, at)
);

CREATE TABLE processing_status (
    component  text        NOT NULL,
    key        text        NOT NULL,
    value      jsonb       NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (component, key)
);
