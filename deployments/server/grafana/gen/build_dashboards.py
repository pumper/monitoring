#!/usr/bin/env python3
"""Generates the provisioned Grafana dashboards (dashboards as code).

Run: python3 deployments/server/grafana/gen/build_dashboards.py
Writes deployments/server/grafana/dashboards/*.json. Do not edit the JSON by
hand; change this file and regenerate (CI checks they are in sync).
"""
import json, os, sys

OUT = os.environ.get("DASHBOARD_OUT") or os.path.join(os.path.dirname(__file__), "..", "dashboards")
PROM = {"type": "prometheus", "uid": "prometheus"}
PG = {"type": "grafana-postgresql-datasource", "uid": "monitoring-pg"}

_id = [0]
def nid():
    _id[0] += 1
    return _id[0]

def grid(x, y, w, h):
    return {"x": x, "y": y, "w": w, "h": h}

def ts(title, targets, x, y, w=12, h=8, unit="short", desc="", stack=False, minv=None, maxv=None):
    p = {"id": nid(), "type": "timeseries", "title": title, "description": desc, "datasource": PROM,
         "gridPos": grid(x, y, w, h),
         "fieldConfig": {"defaults": {"unit": unit, "custom": {"lineWidth": 1, "fillOpacity": 10,
                          "stacking": {"mode": "normal" if stack else "none"}, "spanNulls": False},
                          "noValue": "not available"}, "overrides": []},
         "options": {"legend": {"displayMode": "table", "placement": "bottom", "calcs": ["mean", "max", "lastNotNull"]},
                     "tooltip": {"mode": "multi"}},
         "targets": [{"refId": chr(65 + i), "datasource": PROM, "expr": e, "legendFormat": l} for i, (e, l) in enumerate(targets)]}
    if minv is not None:
        p["fieldConfig"]["defaults"]["min"] = minv
    if maxv is not None:
        p["fieldConfig"]["defaults"]["max"] = maxv
    return p

def stat(title, expr, x, y, w=4, h=4, unit="short", thresholds=None, desc=""):
    steps = thresholds or [{"color": "green", "value": None}]
    return {"id": nid(), "type": "stat", "title": title, "description": desc, "datasource": PROM, "gridPos": grid(x, y, w, h),
            "fieldConfig": {"defaults": {"unit": unit, "noValue": "not available",
                                         "thresholds": {"mode": "absolute", "steps": steps}}, "overrides": []},
            "options": {"reduceOptions": {"calcs": ["lastNotNull"]}, "colorMode": "background", "graphMode": "area"},
            "targets": [{"refId": "A", "datasource": PROM, "expr": expr, "instant": False}]}

def table_sql(title, sql, x, y, w=24, h=10, desc="", links=None, fmt="table"):
    p = {"id": nid(), "type": "table", "title": title, "description": desc, "datasource": PG, "gridPos": grid(x, y, w, h),
         "fieldConfig": {"defaults": {"noValue": "no rows", "custom": {"filterable": True}}, "overrides": []},
         "options": {"showHeader": True, "cellHeight": "sm"},
         "targets": [{"refId": "A", "datasource": PG, "format": fmt, "rawQuery": True, "editorMode": "code", "rawSql": sql}]}
    if links:
        p["fieldConfig"]["overrides"] = links
    return p

def ts_sql(title, sql, x, y, w=12, h=8, unit="short", desc=""):
    return {"id": nid(), "type": "timeseries", "title": title, "description": desc, "datasource": PG, "gridPos": grid(x, y, w, h),
            "fieldConfig": {"defaults": {"unit": unit, "noValue": "not available", "custom": {"lineWidth": 1, "fillOpacity": 10}}, "overrides": []},
            "options": {"legend": {"displayMode": "table", "placement": "bottom", "calcs": ["mean", "max"]}},
            "targets": [{"refId": "A", "datasource": PG, "format": "time_series", "rawQuery": True, "editorMode": "code", "rawSql": sql}]}

def text(title, md, x, y, w=24, h=3):
    return {"id": nid(), "type": "text", "title": title, "gridPos": grid(x, y, w, h), "options": {"mode": "markdown", "content": md}}

def row(title, y):
    return {"id": nid(), "type": "row", "title": title, "collapsed": False, "gridPos": grid(0, y, 24, 1), "panels": []}

def var_query(name, q, label=None, multi=True, ds=PROM, include_all=True):
    return {"name": name, "label": label or name, "type": "query", "datasource": ds, "query": q, "refresh": 2,
            "multi": multi, "includeAll": include_all, "current": {}, "sort": 1}

def dashboard(uid, title, panels, variables=None, tags=None, desc=""):
    _id[0] = 0
    return {"uid": uid, "title": title, "description": desc, "tags": ["pbx-monitoring"] + (tags or []), "timezone": "utc",
            "schemaVersion": 39, "version": 1, "editable": False, "graphTooltip": 1, "refresh": "1m",
            "time": {"from": "now-6h", "to": "now"}, "templating": {"list": variables or []},
            "annotations": {"list": [
                {"name": "Test runs", "datasource": PG, "enable": True, "iconColor": "purple",
                 "target": {"rawQuery": True, "format": "table",
                            "rawSql": "SELECT extract(epoch from at)*1000 AS time, extract(epoch from end_at)*1000 AS timeend, title AS text, array_to_string(tags, ',') AS tags FROM alert_annotations WHERE $__timeFilter(at)"}}]},
            "links": [{"title": "PBX Monitoring", "type": "dashboards", "tags": ["pbx-monitoring"], "asDropdown": True}],
            "panels": panels}

NODE = var_query("node", "label_values(monitoring_agent_esl_connected, node_id)", "Node")
GWOUT = var_query("gateway", "label_values(pbx_seizures_total, gateway_out)", "Outbound gateway")
TC = {"name": "traffic", "label": "Traffic class", "type": "custom", "query": "production,test_run,test_excluded",
      "current": {"text": "production", "value": "production"}, "multi": False, "includeAll": False,
      "options": [{"text": v, "value": v, "selected": v == "production"} for v in ["production", "test_run", "test_excluded"]]}
SEL = 'node_id=~"$node",traffic_class="$traffic"'

def sum_inc(metric, extra="", by="", rng="$__rate_interval"):
    b = f" by ({by})" if by else ""
    return f'sum{b} (increase({metric}{{{SEL}{extra}}}[{rng}]))'

boards = {}

# ---------------- Overview ----------------
p = [row("Health of all layers", 0),
     stat("Agents connected", "sum(monitoring_agent_esl_connected)", 0, 1, thresholds=[{"color": "red", "value": None}, {"color": "green", "value": 1}]),
     stat("Agent drops (1h)", "sum(increase(monitoring_agent_gap_events_total[1h]))", 4, 1, thresholds=[{"color": "green", "value": None}, {"color": "red", "value": 1}]),
     stat("Processor lag (msgs)", "max(monitoring_processor_jetstream_pending)", 8, 1, thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 10000}]),
     stat("HOMER SIP msgs/s", 'sum(rate(heplify_packets_total{type="sip"}[5m]))', 12, 1),
     stat("sip-kpi msgs/s", "sum(rate(sipkpi_messages_total[5m]))", 16, 1),
     stat("Firing alerts", 'count(ALERTS{alertstate="firing"}) or vector(0)', 20, 1, thresholds=[{"color": "green", "value": None}, {"color": "red", "value": 1}]),
     row("Traffic and quality (production)", 5),
     ts("CPS in/out", [('sum(node:pbx_cps_in:rate1m{node_id=~"$node"})', "CPS in"), ('sum(node:pbx_cps_out:rate1m{node_id=~"$node"})', "CPS out")], 0, 6, unit="reqps"),
     ts("Active sessions vs max", [('sum(freeswitch_sessions{node_id=~"$node"})', "sessions"), ('sum(freeswitch_max_sessions{node_id=~"$node"})', "max-sessions")], 12, 6),
     ts("ASR / ABR / NER %", [('node:pbx_asr_percent:rate15m{node_id=~"$node"}', "ASR {{node_id}}"), ('node:pbx_abr_percent:rate15m{node_id=~"$node"}', "ABR {{node_id}}"),
        ('100 * sum by (node_id) (increase(pbx_invites_total{class="ner",traffic_class="production",node_id=~"$node"}[15m])) / sum by (node_id) (increase(pbx_seizures_total{traffic_class="production",node_id=~"$node"}[15m]))', "NER {{node_id}}")], 0, 14, unit="percent", minv=0, maxv=100),
     ts("Gateways up", [('freeswitch_gateway_up{node_id=~"$node"}', "{{gateway}}")], 12, 14, minv=0, maxv=1)]
boards["overview"] = dashboard("pbx-overview", "PBX Overview", p, [NODE], ["overview"])

# ---------------- Traffic ----------------
p = [ts("CPS in / out (avg over interval)", [(f'sum(rate(pbx_bids_total{{{SEL}}}[$__rate_interval]))', "in"), (f'sum(rate(pbx_seizures_total{{{SEL}}}[$__rate_interval]))', "out")], 0, 0, unit="reqps"),
     ts_sql("CPS peak per 5-min slot (1-second buckets)", """SELECT slot_start AS time,
  (SELECT max(v::int) FROM jsonb_array_elements_text(histograms->'cps_in') v) AS "peak CPS in",
  (SELECT max(v::int) FROM jsonb_array_elements_text(histograms->'cps_out') v) AS "peak CPS out"
FROM kpi_slots WHERE slot_len=300 AND $__timeFilter(slot_start) AND node_id IN (${node:sqlstring}) AND traffic_class=${traffic:sqlstring}
  AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group='*' ORDER BY 1""", 12, 0, unit="reqps"),
     ts("Concurrent sessions (HEARTBEAT)", [('sum by (node_id) (freeswitch_sessions{node_id=~"$node"})', "{{node_id}}")], 0, 8),
     ts_sql("Erlang in / out / bridged (slot-accurate, split across slot boundaries)", """SELECT slot_start AS time,
  (counters->>'occ_in_s')::float/slot_len AS "Erlang in", (counters->>'occ_out_s')::float/slot_len AS "Erlang out",
  (counters->>'occ_bridged_s')::float/slot_len AS "Erlang bridged"
FROM kpi_slots WHERE slot_len=300 AND $__timeFilter(slot_start) AND node_id IN (${node:sqlstring}) AND traffic_class=${traffic:sqlstring}
  AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group='*' ORDER BY 1""", 12, 8),
     ts_sql("AHT / ACT (s)", """SELECT slot_start AS time,
  (counters->>'aht_sum_ms')::float/NULLIF((counters->>'aht_count')::float,0)/1000 AS "AHT",
  (counters->>'act_sum_ms')::float/NULLIF((counters->>'act_count')::float,0)/1000 AS "ACT"
FROM kpi_slots WHERE slot_len=300 AND $__timeFilter(slot_start) AND node_id IN (${node:sqlstring}) AND traffic_class=${traffic:sqlstring}
  AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group='*' ORDER BY 1""", 0, 16, unit="s"),
     ts_sql("Little's law check: concurrent vs CPS x AHT", """SELECT s.slot_start AS time,
  (s.counters->>'occ_bridged_s')::float/s.slot_len AS "measured Erlang bridged",
  (s.counters->>'seizures')::float/s.slot_len * (s.counters->>'aht_sum_ms')::float/NULLIF((s.counters->>'aht_count')::float,0)/1000 AS "CPS out x AHT"
FROM kpi_slots s WHERE slot_len=300 AND $__timeFilter(slot_start) AND node_id IN (${node:sqlstring}) AND traffic_class=${traffic:sqlstring}
  AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group='*' ORDER BY 1""", 12, 16, desc="AHT includes ringing; the bridged Erlang excludes it, so the CPS x AHT line is an upper bound.")]
boards["traffic"] = dashboard("pbx-traffic", "PBX Traffic", p, [NODE, TC], ["traffic"])

# ---------------- Quality ----------------
def ratio_ts(title, num, den, by, legend, x, y):
    return ts(title, [(f'100 * {sum_inc(num, "", by)} / {sum_inc(den, "", by)}', legend)], x, y, unit="percent", minv=0, maxv=100)
p = [ratio_ts("ASR by outbound gateway", "pbx_seizures_answered_total", "pbx_seizures_total", "gateway_out", "{{gateway_out}}", 0, 0),
     ratio_ts("ABR by inbound gateway", "pbx_bids_answered_total", "pbx_bids_total", "gateway_in", "{{gateway_in}}", 12, 0),
     ts("NER / SER / SEER by outbound gateway", [
         (f'100 * {sum_inc("pbx_invites_total", ",class=\"ner\"", "gateway_out")} / {sum_inc("pbx_seizures_total", "", "gateway_out")}', "NER {{gateway_out}}"),
         (f'100 * {sum_inc("pbx_invites_total", ",class=\"200\"", "gateway_out")} / ({sum_inc("pbx_invites_total", ",class=\"total\"", "gateway_out")} - {sum_inc("pbx_invites_total", ",class=\"3xx\"", "gateway_out")})', "SER {{gateway_out}}"),
         (f'100 * {sum_inc("pbx_invites_total", ",class=\"seer\"", "gateway_out")} / ({sum_inc("pbx_invites_total", ",class=\"total\"", "gateway_out")} - {sum_inc("pbx_invites_total", ",class=\"3xx\"", "gateway_out")})', "SEER {{gateway_out}}")],
        0, 8, unit="percent", minv=0, maxv=100),
     ts("ISA (408/500/503/504) %", [(f'100 * {sum_inc("pbx_invites_total", ",class=\"isa\"", "gateway_out")} / {sum_inc("pbx_invites_total", ",class=\"total\"", "gateway_out")}', "{{gateway_out}}")], 12, 8, unit="percent"),
     ts("Internal blocking % by reason", [(f'100 * {sum_inc("pbx_internal_blocked_total", "", "reason")} / scalar({sum_inc("pbx_forward_eligible_total")})', "{{reason}}")], 0, 16, unit="percent", stack=True),
     table_sql("KPIs by destination group (last range)", """SELECT destination_group AS "group",
  sum((counters->>'seizures')::float) AS seizures,
  round((100*sum((counters->>'seizures_answered')::float)/NULLIF(sum((counters->>'seizures')::float),0))::numeric,2) AS "ASR %",
  round((100*sum((counters->>'bids_answered')::float)/NULLIF(sum((counters->>'bids')::float),0))::numeric,2) AS "ABR %",
  round((100*sum((counters->>'ner_effective')::float)/NULLIF(sum((counters->>'seizures')::float),0))::numeric,2) AS "NER %",
  round((sum((counters->>'act_sum_ms')::float)/NULLIF(sum((counters->>'act_count')::float),0)/1000)::numeric,1) AS "ACD s"
FROM kpi_slots WHERE slot_len=300 AND $__timeFilter(slot_start) AND node_id IN (${node:sqlstring}) AND traffic_class=${traffic:sqlstring}
  AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group <> '*'
GROUP BY 1 ORDER BY 2 DESC""", 12, 16, w=12, h=8, desc="PDD per group: see Signaling delays. Empty when no destination groups are configured (config/kpi.yaml).")]
boards["quality"] = dashboard("pbx-quality", "PBX Quality (ASR, ABR, NER, SER, SEER, ISA, blocking)", p, [NODE, TC], ["quality"])

# ---------------- Signaling delays ----------------
def qts(kind, title, x, y):
    return ts(title, [(f'histogram_quantile({q}, sum by (le) (rate(pbx_signaling_delay_ms_bucket{{{SEL},kind="{kind}"}}[$__rate_interval])))', f"P{int(q*100)}") for q in (0.5, 0.95, 0.99)], x, y, unit="ms")
p = [qts("d_create", "D_Create (A-leg create -> B-leg create; includes SIP parsing and dialplan)", 0, 0),
     qts("srd", "SRD (INVITE sent -> first provisional, from ESL)", 12, 0),
     qts("pdd", "PDD (INVITE sent -> first provisional or answer)", 0, 8),
     qts("answer", "Answer delay (INVITE sent -> answer)", 12, 8),
     ts("SIP-level delays from sip-kpi (P95)", [(f'histogram_quantile(0.95, sum by (le, kind) (rate(sipkpi_delay_ms_bucket[$__rate_interval])))', "{{kind}}")], 0, 16, unit="ms",
        desc="trying = INVITE->100, srd = INVITE->first non-100 provisional, ack = 2xx->ACK, bye = BYE->final. Not available until the SIP layer sends data."),
     ts_sql("D_Create P99 / min / max per slot (from kpi_slots)", """SELECT slot_start AS time,
  (histograms->'h'->'d_create_ms'->>'max')::float AS "max", (histograms->'h'->'d_create_ms'->>'min')::float AS "min",
  (histograms->'h'->'d_create_ms'->>'s')::float/NULLIF((histograms->'h'->'d_create_ms'->>'n')::float,0) AS "mean"
FROM kpi_slots WHERE slot_len=300 AND $__timeFilter(slot_start) AND node_id IN (${node:sqlstring}) AND traffic_class=${traffic:sqlstring}
  AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group='*' ORDER BY 1""", 12, 16, unit="ms")]
boards["delays"] = dashboard("pbx-delays", "PBX Signaling delays", p, [NODE, TC], ["delays"])

# ---------------- Response codes ----------------
p = [ts("Final responses by class and producer", [(f'sum by (code_class, producer) (rate(pbx_final_responses_total{{{SEL}}}[$__rate_interval]))', "{{code_class}} {{producer}}")], 0, 0, w=24, unit="reqps", stack=True),
     ts("INVITE responses by code (sip-kpi)", [('sum by (code, producer) (rate(sipkpi_responses_total{method="INVITE"}[$__rate_interval]))', "{{code}} {{producer}}")], 0, 8, unit="reqps"),
     ts("INVITE responses by gateway (sip-kpi)", [('sum by (gateway, class) (rate(sipkpi_responses_total{method="INVITE",code!~"1.."}[$__rate_interval]))', "{{gateway}} {{class}}")], 12, 8, unit="reqps"),
     table_sql("Response codes, hangup causes and release party (selected range)", """SELECT final_sip_code AS code, response_class AS class, producer, release_party, hangup_cause, count(*) AS calls
FROM calls WHERE $__timeFilter(start_at) AND node_id IN (${node:sqlstring}) AND traffic_class=${traffic:sqlstring}
GROUP BY 1,2,3,4,5 ORDER BY 6 DESC LIMIT 200""", 0, 16, desc="487 alone is not classified as user or network.")]
boards["codes"] = dashboard("pbx-codes", "PBX Response codes", p, [NODE, TC], ["sip"])

# ---------------- SIP transactions ----------------
p = [text("Source", "SIP layer metrics come from **sip-kpi** (every captured message, including methods HOMER does not store). Panels show *not available* until heplify sends HEP.", 0, 0, h=2),
     ts("Messages per second by method", [("sum by (method) (rate(sipkpi_messages_total[$__rate_interval]))", "{{method}}")], 0, 2, unit="reqps", stack=True),
     ts("Transactions per second (initial requests)", [("sum by (gateway, direction) (rate(sipkpi_initial_invites_total[$__rate_interval]))", "INVITE {{gateway}} {{direction}}")], 12, 2, unit="reqps"),
     ts("Retransmissions", [("sum by (kind, method) (rate(sipkpi_retransmissions_total[$__rate_interval]))", "{{kind}} {{method}}")], 0, 10, unit="reqps"),
     ts("Timer expiry (no final response within 64*T1) and duplicate finals", [("sum by (method) (rate(sipkpi_transaction_timeouts_total[$__rate_interval]))", "timeout {{method}}"),
        ("sum by (method) (rate(sipkpi_duplicate_final_responses_total[$__rate_interval]))", "dup final {{method}}")], 12, 10, unit="reqps"),
     ts("481 and 408 rates", [('sum by (code) (rate(sipkpi_responses_total{code=~"481|408"}[$__rate_interval]))', "{{code}}")], 0, 18, unit="reqps"),
     ts("HOMER ingest (heplify-server)", [('sum by (type) (rate(heplify_packets_total[$__rate_interval]))', "{{type}}")], 12, 18, unit="pps")]
boards["sip"] = dashboard("pbx-sip", "PBX SIP transactions", p, [], ["sip"])

# ---------------- Gateways ----------------
p = [ts("Gateway up (OPTIONS ping)", [('freeswitch_gateway_up{node_id=~"$node"}', "{{gateway}}")], 0, 0, minv=0, maxv=1),
     ts("Registration state (1 = REGED; registering gateways only)", [('freeswitch_gateway_registered{node_id=~"$node"}', "{{gateway}}")], 12, 0, minv=0, maxv=1),
     ts("OPTIONS RTT (sofia pingtime)", [('freeswitch_gateway_ping_ms{node_id=~"$node"}', "{{gateway}}")], 0, 8, unit="ms"),
     ts("OPTIONS RTT P95 (sip-kpi)", [('histogram_quantile(0.95, sum by (le, gateway) (rate(sipkpi_options_rtt_ms_bucket[$__rate_interval])))', "{{gateway}}")], 12, 8, unit="ms"),
     ts("Failed calls in/out (sofia counters, rate)", [('sum by (gateway, kind) (rate(freeswitch_gateway_calls{node_id=~"$node",kind=~"failed_.*"}[$__rate_interval]))', "{{gateway}} {{kind}}")], 0, 16, unit="reqps",
        desc="sofia counters are cumulative since gateway start; rate() handles resets."),
     table_sql("Gateway state and flaps", """SELECT node_id, gateway, state, ping_status, changed_at AS "last change", flap_count AS flaps, last_seen
FROM gateway_states WHERE node_id IN (${node:sqlstring}) ORDER BY flap_count DESC, gateway""", 12, 16, w=12, h=8)]
boards["gateways"] = dashboard("pbx-gateways", "PBX Gateways", p, [NODE], ["gateways"])

# ---------------- Media ----------------
p = [text("Limits", "RTP statistics come from FreeSWITCH per leg at hangup (no RTCP, no packet capture). **One-way delay and per-packet relay delay are not measured.** Jitter is the root of FreeSWITCH interarrival variance (ms^2, so the root is ms RMS) of the worse leg. Bypassed calls have no RTP statistics and are counted separately. System-added loss is an approximation (received on one leg vs sent on the other, minus DTMF/CNG).", 0, 0, h=3),
     ts("RTP loss % (a = from caller side, b = from callee side)", [(f'100 * {sum_inc("pbx_rtp_packets_total", ",kind=\"lost\"", "dir")} / {sum_inc("pbx_rtp_packets_total", ",kind=\"expected\"", "dir")}', "{{dir}}")], 0, 3, unit="percent"),
     ts("MOS (E-model, worst direction) P05 / P50", [(f'histogram_quantile(0.05, sum by (le) (rate(pbx_call_mos_bucket{{{SEL}}}[$__rate_interval])))', "P05"),
        (f'histogram_quantile(0.5, sum by (le) (rate(pbx_call_mos_bucket{{{SEL}}}[$__rate_interval])))', "P50")], 12, 3, minv=1, maxv=4.5),
     ts("Calls below MOS 3.5 %", [(f'100 * sum(increase(pbx_call_mos_bucket{{{SEL},le="3.5"}}[$__rate_interval])) / sum(increase(pbx_call_mos_count{{{SEL}}}[$__rate_interval]))', "below 3.5")], 0, 11, unit="percent"),
     ts("Answered calls by media handling", [(f'sum by (media) (rate(pbx_media_calls_total{{{SEL}}}[$__rate_interval]))', "{{media}}")], 12, 11, unit="reqps", stack=True),
     ts_sql("System-added loss % (per slot)", """SELECT slot_start AS time,
  (counters->>'sysloss_ab_sum')::float/NULLIF((counters->>'sysloss_ab_n')::float,0) AS "sys loss A->B %",
  (counters->>'sysloss_ba_sum')::float/NULLIF((counters->>'sysloss_ba_n')::float,0) AS "sys loss B->A %"
FROM kpi_slots WHERE slot_len=300 AND $__timeFilter(slot_start) AND node_id IN (${node:sqlstring}) AND traffic_class=${traffic:sqlstring}
  AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group='*' ORDER BY 1""", 0, 19, unit="percent"),
     ts("Jitter (RMS, worst leg) P50 / P95 / P99 per call", [(f'histogram_quantile(0.5, sum by (le) (rate(pbx_call_jitter_ms_bucket{{{SEL}}}[$__rate_interval])))', "P50"),
        (f'histogram_quantile(0.95, sum by (le) (rate(pbx_call_jitter_ms_bucket{{{SEL}}}[$__rate_interval])))', "P95"),
        (f'histogram_quantile(0.99, sum by (le) (rate(pbx_call_jitter_ms_bucket{{{SEL}}}[$__rate_interval])))', "P99")], 12, 19, unit="ms"),
     ts_sql("Jitter mean per slot (ms)", """SELECT slot_start AS time,
  (counters->>'jitter_sum_ms')::float/NULLIF((counters->>'jitter_n')::float,0) AS "jitter ms"
FROM kpi_slots WHERE slot_len=300 AND $__timeFilter(slot_start) AND node_id IN (${node:sqlstring}) AND traffic_class=${traffic:sqlstring}
  AND in_gateway='*' AND out_gateway='*' AND call_type='*' AND destination_group='*' ORDER BY 1""", 0, 25, unit="ms"),
     ts_sql("R-factor (worst direction, mean per slot)", """SELECT date_trunc('minute', start_at) AS time, avg((media->>'worst_r')::float) AS "R"
FROM calls WHERE $__timeFilter(start_at) AND node_id IN (${node:sqlstring}) AND traffic_class=${traffic:sqlstring} AND media IS NOT NULL
GROUP BY 1 ORDER BY 1""", 12, 19)]
boards["media"] = dashboard("pbx-media", "PBX Media quality", p, [NODE, TC], ["media"])

# ---------------- Host and services ----------------
p = [ts("Host CPU %", [('host_cpu_percent{node_id=~"$node"}', "{{node_id}}")], 0, 0, unit="percent"),
     ts("Host memory", [('host_memory_used_bytes{node_id=~"$node"}', "used {{node_id}}"), ('host_memory_total_bytes{node_id=~"$node"}', "total {{node_id}}")], 12, 0, unit="bytes"),
     ts("Process group CPU % (of one core)", [('host_process_group_cpu_percent{node_id=~"$node"}', "{{group}}")], 0, 8, unit="percent"),
     ts("Process group RSS", [('host_process_group_rss_bytes{node_id=~"$node"}', "{{group}}")], 12, 8, unit="bytes"),
     ts("Filesystem used (PBX host)", [('host_filesystem_used_ratio{node_id=~"$node"}', "{{node_id}} {{mount}}")], 0, 16, unit="percentunit", minv=0, maxv=1),
     ts("Network bytes/s", [('rate(host_network_bytes{node_id=~"$node"}[$__rate_interval])', "{{iface}} {{dir}}")], 12, 16, unit="Bps"),
     ts("FreeSWITCH sessions headroom %", [("node:freeswitch_sessions_headroom_percent", "sessions {{node_id}}"), ("node:freeswitch_sps_headroom_percent", "sps {{node_id}}")], 0, 24, unit="percent", minv=0, maxv=100),
     ts("Monitoring databases size", [('pg_database_size_bytes{datname=~"monitoring|homer_data|homer_config"}', "{{datname}}")], 0, 32, unit="bytes"),
     ts("FreeSWITCH SPS vs limit", [('freeswitch_sessions_per_second{node_id=~"$node"}', "sps"), ('freeswitch_sessions_per_second_limit{node_id=~"$node"}', "limit")], 12, 24)]
boards["host"] = dashboard("pbx-host", "PBX Host and services", p, [NODE], ["host"])

# ---------------- Security ----------------
p = [ts("401/403/407 sent by PBX, unknown-source INVITEs, discarded-method volume", [("sum by (category) (rate(sipkpi_source_events_total[$__rate_interval]))", "{{category}}")], 0, 0, w=24, unit="reqps"),
     table_sql("Top sources (selected range)", """SELECT host(source_ip) AS source, category, sum(count) AS events, min(window_start) AS first, max(window_start) AS last
FROM sip_sources WHERE $__timeFilter(window_start) AND category ~ ${category:sqlstring}
GROUP BY 1,2 ORDER BY 3 DESC LIMIT 50""", 0, 8, h=14, desc="From sip-kpi Top-N tables (short retention). Credentials are never stored.")]
CAT = {"name": "category", "type": "custom", "label": "Category", "query": ".*,resp_401,resp_403,resp_407,unknown_invite,discarded_method:.*",
       "current": {"text": ".*", "value": ".*"}, "multi": False, "includeAll": False,
       "options": [{"text": v, "value": v, "selected": v == ".*"} for v in [".*", "resp_401", "resp_403", "resp_407", "unknown_invite", "discarded_method:.*"]]}
boards["security"] = dashboard("pbx-security", "PBX Security (scans, auth failures)", p, [CAT], ["security"])

# ---------------- Pipeline health ----------------
p = [ts("Agent queue depth", [("monitoring_agent_queue_events", "{{node_id}}")], 0, 0),
     ts("Agent dropped events (gap records)", [("sum by (node_id, event_type) (increase(monitoring_agent_gap_events_total[$__rate_interval]))", "{{node_id}} {{event_type}}")], 12, 0),
     ts("Ingestion requests by code", [("sum by (code) (rate(monitoring_ingest_requests_total[$__rate_interval]))", "{{code}}")], 0, 8, unit="reqps"),
     ts("Ingested events by result", [("sum by (result) (rate(monitoring_ingest_events_total[$__rate_interval]))", "{{result}}")], 12, 8, unit="reqps"),
     ts("Processor lag and message age", [("monitoring_processor_jetstream_pending", "pending"), ("monitoring_processor_last_message_age_seconds", "age s")], 0, 16),
     ts("Processor errors by stage", [("sum by (stage) (rate(monitoring_processor_errors_total[$__rate_interval]))", "{{stage}}")], 12, 16),
     ts("Agent transport errors / reconnects", [('monitoring_agent_events{kind=~"transport_errors|reconnects"}', "{{node_id}} {{kind}}")], 0, 24),
     ts("heplify HEP drops / sip-kpi drops", [("monitoring_heplify_hep_dropped", "heplify {{node_id}}"), ("sum by (reason) (sipkpi_dropped_total)", "sip-kpi {{reason}}")], 12, 24)]
boards["pipeline"] = dashboard("pbx-pipeline", "Monitoring pipeline health", p, [], ["pipeline"])

# ---------------- Call search ----------------
HOMER_LINK = [{"matcher": {"id": "byName", "options": "SIP (HOMER)"},
               "properties": [{"id": "links", "value": [{"title": "Open in HOMER", "url": "${__value.raw}", "targetBlank": True}]}]},
              {"matcher": {"id": "byName", "options": "call_id"},
               "properties": [{"id": "links", "value": [{"title": "Call detail", "url": "/grafana/d/pbx-call-detail/pbx-call-detail?var-call_id=${__value.raw}&from=${__from}&to=${__to}"}]}]}]
HOMER_SQL = """CASE WHEN COALESCE(end_at,start_at) < now() - (${homer_retention:sqlstring})::interval THEN 'SIP not retained'
  ELSE ${homer_url:sqlstring} || '/search/result?' || replace(replace(replace(replace(replace(replace(replace(replace(replace(
    '{"timestamp":{"from":' || (extract(epoch from start_at - interval '5 min')*1000)::bigint || ',"to":' || (extract(epoch from COALESCE(end_at,start_at) + interval '5 min')*1000)::bigint ||
    '},"param":{"search":{"1_call":{"callid":' || array_to_json(sip_call_ids)::text || '}},"location":{},"transaction":{},"id":{},"timezone":{}}}',
    '%', '%25'), '"', '%22'), '{', '%7B'), '}', '%7D'), ' ', '%20'), '#', '%23'), '&', '%26'), '+', '%2B'), '?', '%3F') || '=' END"""
SEARCH_SQL = f"""SELECT call_id, start_at AS start, end_at AS "end", call_type, in_gateway, out_gateway, caller_number AS caller,
  destination_number AS destination, answered, final_sip_code AS code, response_class, hangup_cause,
  round((act_ms/1000)::numeric,1) AS "duration s", round(pdd_ms::numeric) AS "PDD ms", round(mos_worst::numeric,2) AS mos,
  {HOMER_SQL} AS "SIP (HOMER)"
FROM calls
WHERE $__timeFilter(start_at)
  AND (${{gateway:sqlstring}} = '' OR in_gateway = ${{gateway:sqlstring}} OR out_gateway = ${{gateway:sqlstring}})
  AND (${{result:sqlstring}} = '' OR response_class = ${{result:sqlstring}})
  AND (${{cause:sqlstring}} = '' OR hangup_cause = ${{cause:sqlstring}})
  AND (${{number:sqlstring}} = '' OR caller_number = ${{number:sqlstring}} OR destination_number = ${{number:sqlstring}})
  AND (${{sip_call_id:sqlstring}} = '' OR ${{sip_call_id:sqlstring}} = ANY(sip_call_ids) OR call_id = ${{sip_call_id:sqlstring}})
  AND COALESCE(act_ms,0) >= COALESCE(NULLIF(${{min_duration_s:sqlstring}},'')::float,0)*1000
  AND traffic_class <> 'test_excluded'
ORDER BY start_at DESC LIMIT 500"""
def tvar(name, label, default=""):
    return {"name": name, "label": label, "type": "textbox", "query": default, "current": {"text": default, "value": default}}
def cvar(name, value, hide=2):
    return {"name": name, "type": "constant", "query": value, "hide": hide, "current": {"text": value, "value": value}}
search_vars = [tvar("gateway", "Gateway"), tvar("result", "Result class (2xx, 486, 6xx, ...)"), tvar("cause", "Hangup cause"),
               tvar("number", "Number (as stored: masked/hashed per privacy mode)"), tvar("sip_call_id", "SIP Call-ID or call_id"),
               tvar("min_duration_s", "Min duration s", "0"), cvar("homer_url", "__HOMER_PUBLIC_URL__"), cvar("homer_retention", "__HOMER_RETENTION_HOURS__ hours")]
p = [text("How to search", "Numbers are stored according to the privacy mode (full, masked or keyed hash). In *masked* mode type the masked form shown in results; the JSON API `GET /api/v1/calls?number=` applies the transformation for you. SIP is retained in HOMER for 72 h: older calls show *SIP not retained*.", 0, 0, h=3),
     table_sql("Calls", SEARCH_SQL, 0, 3, h=20, links=HOMER_LINK)]
boards["search"] = dashboard("pbx-call-search", "PBX Call search", p, search_vars, ["calls"])

DETAIL_CALL = f"""SELECT call_id, start_at, end_at, call_type, traffic_class, in_gateway, out_gateway, caller_number, destination_number, answered,
  final_sip_code, response_class, ner_category, producer, release_party, hangup_cause, a_hangup_cause, block_reason,
  d_create_ms, srd_ms, pdd_ms, answer_delay_ms, aht_ms, act_ms, media_bypassed, mos_worst, {HOMER_SQL} AS "SIP (HOMER)"
FROM calls WHERE call_id = ${{call_id:sqlstring}} ORDER BY start_at DESC LIMIT 1"""
DETAIL_LEGS = """SELECT leg_id, leg_role, parent_leg_id, direction, sip_call_id, sofia_profile, gateway, created_at, outgoing_at, progress_at,
  progress_media_at, answered_at, hangup_at, hangup_cause, sip_term_status, sip_invite_failure_status, sip_hangup_disposition, media_bypassed,
  rtp->>'rtp_in_media_packet_count' AS rtp_in_pkts, rtp->>'rtp_in_flaw_total' AS rtp_in_lost, rtp->>'rtp_out_media_packet_count' AS rtp_out_pkts,
  rtp->>'rtp_in_jitter_max_variance' AS jitter_max_var, rtp->>'rtp_in_mos' AS fs_mos
FROM legs WHERE call_id = ${call_id:sqlstring} ORDER BY created_at"""
DETAIL_MEDIA = """SELECT media->'a'->>'loss_pct' AS "loss % A", media->'b'->>'loss_pct' AS "loss % B", media->'a'->>'mos' AS "MOS A", media->'b'->>'mos' AS "MOS B",
  media->'a'->>'r_factor' AS "R A", media->'b'->>'r_factor' AS "R B", media->>'sys_loss_a_to_b_pct' AS "sys loss A->B %",
  media->>'sys_loss_b_to_a_pct' AS "sys loss B->A %", 'not measured' AS "one-way delay"
FROM calls WHERE call_id = ${call_id:sqlstring} AND media IS NOT NULL LIMIT 1"""
DETAIL_RECENT = """SELECT call_id, start_at AS start, call_type, in_gateway, out_gateway, caller_number AS caller, destination_number AS destination, answered, final_sip_code AS code
FROM calls WHERE $__timeFilter(start_at) ORDER BY start_at DESC LIMIT 20"""
HINT = "Enter a call_id in the box above, or click a call_id in Recent calls. Nothing is shown until a call_id is set."
p = [table_sql("Recent calls (click call_id to open it here)", DETAIL_RECENT, 0, 0, h=7, links=[HOMER_LINK[1]],
               desc="Latest 20 calls in the dashboard time range."),
     table_sql("Call", DETAIL_CALL, 0, 7, h=5, links=HOMER_LINK, desc=HINT),
     table_sql("Legs", DETAIL_LEGS, 0, 12, h=8, desc=HINT),
     table_sql("Media (E-model per direction; bypassed calls have no row)", DETAIL_MEDIA, 0, 20, h=4, desc=HINT)]
boards["detail"] = dashboard("pbx-call-detail", "PBX Call detail", p, [tvar("call_id", "call_id"), cvar("homer_url", "__HOMER_PUBLIC_URL__"), cvar("homer_retention", "__HOMER_RETENTION_HOURS__ hours")], ["calls"])

# ---------------- Gateway / trunk report ----------------
# One gateway or trunk, one row per time bucket, all figures from the calls table.
# A call counts for the gateway when it was a bid (INVITE received from it) or a
# seizure (INVITE sent on it). Media is the audio RECEIVED FROM that trunk:
# A-leg media for bids, B-leg media for seizures.
GWR_BASE = """WITH g AS (
  SELECT date_bin(${bucket:sqlstring}::interval, start_at, timestamptz '2000-01-01') AS time,
    (is_seizure AND out_gateway = ${gateway:sqlstring}) AS is_out,
    (is_bid AND in_gateway = ${gateway:sqlstring}) AS is_in,
    answered, final_sip_code AS code, pdd_ms, srd_ms, d_create_ms, answer_delay_ms, aht_ms, act_ms,
    CASE WHEN is_seizure AND out_gateway = ${gateway:sqlstring} THEN media->'b' ELSE media->'a' END AS m,
    CASE WHEN is_seizure AND out_gateway = ${gateway:sqlstring} THEN media->'a' ELSE media->'b' END AS o,
    CASE WHEN is_seizure AND out_gateway = ${gateway:sqlstring} THEN b_leg_id ELSE a_leg_id END AS trunk_leg,
    CASE WHEN is_seizure AND out_gateway = ${gateway:sqlstring} THEN a_leg_id ELSE b_leg_id END AS other_leg
  FROM calls
  WHERE $__timeFilter(start_at) AND traffic_class = ${traffic:sqlstring}
    AND ((is_bid AND in_gateway = ${gateway:sqlstring}) OR (is_seizure AND out_gateway = ${gateway:sqlstring}))
), x AS (
  SELECT *, CASE WHEN m IS NOT NULL AND COALESCE((m->>'rated')::boolean, true) THEN (m->>'mos')::float8 END AS mos,
    CASE WHEN m IS NOT NULL THEN (m->>'jitter_rms_ms')::float8 END AS jitter,
    CASE WHEN m IS NOT NULL THEN (m->>'loss_pct')::float8 END AS loss,
    (o->>'jitter_rms_ms')::float8 AS other_jitter,
    (SELECT sum(r.sum_ms) / NULLIF(sum(r.samples), 0) FROM legs l JOIN rtcp_rtt r ON r.sip_call_id = l.sip_call_id WHERE l.leg_id = g.trunk_leg) AS rtt,
    (SELECT sum(r.sum_ms) / NULLIF(sum(r.samples), 0) FROM legs l JOIN rtcp_rtt r ON r.sip_call_id = l.sip_call_id WHERE l.leg_id = g.other_leg) AS other_rtt
  FROM g
)
"""
def gwr(select_cols, order=True):
    return GWR_BASE + "SELECT time, " + select_cols + " FROM x GROUP BY time" + (" ORDER BY time" if order else "")
R2 = lambda e: f"round(({e})::numeric, 2)"
Q = lambda p, c: f"percentile_cont({p}) WITHIN GROUP (ORDER BY {c})"
NER_SET = '(200,403,404,408,410,480,484,485,486,600,603,604)'
SQL_MOS = gwr(f'{R2("avg(mos)")} AS "MOS avg", {R2(Q(0.05, "mos"))} AS "MOS P05", {R2("min(mos)")} AS "MOS min"')
SQL_JIT = gwr(f'{R2("avg(jitter)")} AS "trunk side avg", {R2(Q(0.95, "jitter"))} AS "trunk side P95", '
              f'{R2("avg(other_jitter)")} AS "other side avg", {R2(Q(0.95, "other_jitter"))} AS "other side P95"')
SQL_RTT = gwr(f'{R2("avg(rtt)")} AS "trunk side avg", {R2(Q(0.95, "rtt"))} AS "trunk side P95", '
              f'{R2("avg(other_rtt)")} AS "other side avg", {R2(Q(0.95, "other_rtt"))} AS "other side P95"')
SQL_LOSS = gwr(f'{R2("avg(loss)")} AS "loss avg", {R2("max(loss)")} AS "loss max"')
SQL_DELAY = gwr(f'{R2("avg(pdd_ms) FILTER (WHERE is_out)")} AS "PDD avg", {R2(Q(0.95, "pdd_ms") + " FILTER (WHERE is_out)")} AS "PDD P95", '
                f'{R2("avg(srd_ms) FILTER (WHERE is_out)")} AS "SRD avg", {R2(Q(0.95, "srd_ms") + " FILTER (WHERE is_out)")} AS "SRD P95", '
                f'{R2("avg(d_create_ms) FILTER (WHERE is_out)")} AS "D_create avg"')
SQL_NER = gwr(f'round(100.0 * count(*) FILTER (WHERE is_out AND code IN {NER_SET}) / nullif(count(*) FILTER (WHERE is_out), 0), 1) AS "NER %", '
              'round(100.0 * count(*) FILTER (WHERE is_out AND answered) / nullif(count(*) FILTER (WHERE is_out), 0), 1) AS "ASR %", '
              f'count(*) FILTER (WHERE is_out AND code IN {NER_SET}) AS "NER calls", count(*) FILTER (WHERE is_out) AS "out INVITEs"')
SQL_AHT = gwr(f'{R2("avg(aht_ms)")} AS "AHT avg ms", {R2("avg(act_ms)")} AS "ACT avg ms", count(aht_ms) AS calls')
SQL_COUNTS = gwr('count(*) AS "attempts", count(*) FILTER (WHERE is_out) AS "INVITEs sent", count(*) FILTER (WHERE is_in) AS "INVITEs received", count(*) FILTER (WHERE answered) AS "answered"')
SQL_CLASSES = gwr(", ".join(f'count(*) FILTER (WHERE is_out AND code BETWEEN {n}00 AND {n}99) AS "{n}xx"' for n in (2, 3, 4, 5, 6)) +
                  ', count(*) FILTER (WHERE is_out AND code IS NULL) AS "no final"')
GWR_COLS = (
    'count(*) AS attempts, count(*) FILTER (WHERE is_out) AS invites_sent, count(*) FILTER (WHERE is_in) AS invites_received, '
    'count(*) FILTER (WHERE answered) AS answered, ' +
    ", ".join(f'count(*) FILTER (WHERE is_out AND code BETWEEN {n}00 AND {n}99) AS "responses_{n}xx"' for n in (2, 3, 4, 5, 6)) +
    ', count(*) FILTER (WHERE is_out AND code IS NULL) AS responses_none, ' +
    f'{R2("avg(mos)")} AS mos_avg, {R2(Q(0.05, "mos"))} AS mos_p05, {R2("min(mos)")} AS mos_min, '
    f'{R2("avg(jitter)")} AS jitter_avg_ms, {R2(Q(0.95, "jitter"))} AS jitter_p95_ms, {R2("max(jitter)")} AS jitter_max_ms, '
    f'{R2("avg(loss)")} AS loss_avg_pct, {R2("max(loss)")} AS loss_max_pct, '
    f'{R2("avg(pdd_ms) FILTER (WHERE is_out)")} AS pdd_avg_ms, {R2(Q(0.95, "pdd_ms") + " FILTER (WHERE is_out)")} AS pdd_p95_ms, '
    f'{R2("avg(srd_ms) FILTER (WHERE is_out)")} AS srd_avg_ms, {R2(Q(0.95, "srd_ms") + " FILTER (WHERE is_out)")} AS srd_p95_ms, '
    f'{R2("avg(d_create_ms) FILTER (WHERE is_out)")} AS d_create_avg_ms, {R2("avg(answer_delay_ms) FILTER (WHERE is_out AND answered)")} AS answer_delay_avg_ms, '
    f'round(100.0 * count(*) FILTER (WHERE is_out AND code IN {NER_SET}) / nullif(count(*) FILTER (WHERE is_out), 0), 1) AS ner_pct, '
    'round(100.0 * count(*) FILTER (WHERE is_out AND answered) / nullif(count(*) FILTER (WHERE is_out), 0), 1) AS asr_pct, '
    f'{R2("avg(aht_ms)")} AS aht_avg_ms, {R2("avg(act_ms)")} AS act_avg_ms, '
    f'{R2("avg(other_jitter)")} AS other_side_jitter_avg_ms, {R2(Q(0.95, "other_jitter"))} AS other_side_jitter_p95_ms, '
    f'{R2("avg(rtt)")} AS trunk_side_rtt_avg_ms, {R2(Q(0.95, "rtt"))} AS trunk_side_rtt_p95_ms, '
    f'{R2("avg(other_rtt)")} AS other_side_rtt_avg_ms, {R2(Q(0.95, "other_rtt"))} AS other_side_rtt_p95_ms, '
    'count(rtt) AS calls_with_trunk_rtt, count(mos) AS calls_with_media')
SQL_EXPORT = GWR_BASE + "SELECT time AT TIME ZONE 'UTC' AS \"time_utc\", " + GWR_COLS + " FROM x GROUP BY time ORDER BY time"
GW_NOTE = ("**Attempts** = INVITEs received from the trunk (bids) plus INVITEs sent on it (seizures). "
           "**INVITEs sent** are the PBX's outbound INVITEs on the trunk; **2xx-6xx** are their final SIP responses (a call with no final response is *no final*). "
           "**NER** is outbound INVITEs the network effectively delivered (answered, busy, no answer, refusal), **ASR** is the answered share. **AHT** is outgoing INVITE to hangup, **ACT** answer to hangup. **MOS and loss** describe the audio received *from the trunk*; jitter and round-trip time are split into *trunk side* and *other side* (E-model per call, bypassed calls and codecs without parameters are left out). "
           "**Delay** is SIP signalling delay (PDD, SRD, D_create), in ms. One-way media delay is not measured. "
           "The gateway list shows trunks with calls in the last 90 days, whatever the time range; a range with no calls for the chosen trunk shows no data. A bucket with no calls has no row, and a metric with no data stays empty, never 0. "
           "**Export:** panel *Export (all data)* menu > Inspect > Data > tick *Download for Excel* > Download CSV (one file, opens in Excel).")
GW_LIST_SQL = ("SELECT g FROM (SELECT in_gateway AS g FROM calls WHERE in_gateway <> '' AND is_bid AND start_at > now() - interval '90 days' "
               "UNION SELECT out_gateway FROM calls WHERE out_gateway <> '' AND is_seizure AND start_at > now() - interval '90 days') t "
               "WHERE g NOT LIKE 'profile:%' ORDER BY 1")
GW_VARS = [
    {"name": "gateway", "label": "Gateway / trunk", "type": "query", "datasource": PG, "refresh": 1, "multi": False, "includeAll": False,
     "sort": 1, "current": {}, "definition": GW_LIST_SQL, "query": GW_LIST_SQL},
    TC,
    {"name": "bucket", "label": "Group by", "type": "custom", "query": "1 minute : 1 minute,5 minutes : 5 minutes,15 minutes : 15 minutes,1 hour : 1 hour,1 day : 1 day",
     "current": {"text": "5 minutes", "value": "5 minutes"}, "multi": False, "includeAll": False,
     "options": [{"text": v, "value": v, "selected": v == "5 minutes"} for v in ["1 minute", "5 minutes", "15 minutes", "1 hour", "1 day"]]}]
p = [text("What the numbers mean", GW_NOTE, 0, 0, h=5),
     ts_sql("MOS (audio from the trunk)", SQL_MOS, 0, 5, unit="none", desc="E-model MOS of the audio received from the trunk, per call, then avg / 5th percentile / min per bucket. Empty when no relayed call had media stats."),
     ts_sql("Jitter by side (RMS)", SQL_JIT, 12, 5, unit="ms", desc="Audio arriving at FreeSWITCH from each side. Trunk side = the selected gateway; other side = the other leg (usually the phone). Root of FreeSWITCH's interarrival variance, not RFC 3550 jitter."),
     ts_sql("Packet loss", SQL_LOSS, 0, 13, unit="percent"),
     ts_sql("SIP delay (PDD, SRD, D_create)", SQL_DELAY, 12, 13, unit="ms", desc="Outbound INVITEs only. PDD = post-dial delay, SRD = session request delay, D_create = INVITE creation delay."),
     ts_sql("NER / ASR (outbound INVITEs)", SQL_NER, 0, 21, unit="percent", desc="NER: outbound INVITEs the network effectively delivered (final 200, 480, 484, 485, 486, 600, 603, 604, 403, 404, 410, 408). ASR: answered share. Empty when no outbound INVITE in the bucket."),
     ts_sql("AHT / ACT", SQL_AHT, 12, 21, unit="ms", desc="AHT: outgoing INVITE to hangup, all calls with a B-leg. ACT: answer to hangup, answered calls."),
     ts_sql("Attempts and INVITEs", SQL_COUNTS, 0, 29),
     ts_sql("Final responses to INVITEs sent (2xx-6xx)", SQL_CLASSES, 12, 29, desc="Final SIP code of the decisive outbound INVITE, by class."),
     ts_sql("Media round-trip time by side (RTCP)", SQL_RTT, 0, 37, w=24, unit="ms", desc="FreeSWITCH to the far end and back, per leg, from RTCP. Needs the far end to echo FreeSWITCH's sender reports; empty when it does not. Half of it only estimates one-way delay."),
     table_sql("Export (all data)", SQL_EXPORT, 0, 45, h=12, desc="One row per time bucket with every figure above. Menu > Inspect > Data > Download for Excel > Download CSV.")]
boards["gateway_report"] = dashboard("pbx-gateway-report", "PBX Gateway report", p, GW_VARS, ["gateways", "calls"])
boards["gateway_report"]["time"] = {"from": "now-7d", "to": "now"}  # reports look back; the 6h default is usually empty on a quiet PBX

# ---------------- Capacity ----------------
CAP_SQL = """WITH run AS (SELECT * FROM test_runs WHERE id = (${run:sqlstring})::bigint)
SELECT s.slot_start AS time,
  (s.counters->>'seizures')::float/s.slot_len AS "carried CPS out",
  (s.counters->>'bids')::float/s.slot_len AS "CPS in",
  (s.counters->>'occ_bridged_s')::float/s.slot_len AS "carried Erlang",
  100*(s.counters->>'blocked')::float/NULLIF((s.counters->>'eligible')::float,0) AS "blocking %",
  100*(s.counters->>'seizures_answered')::float/NULLIF((s.counters->>'seizures')::float,0) AS "ASR %"
FROM kpi_slots s, run
WHERE s.slot_len=300 AND s.traffic_class='test_run' AND s.slot_start >= run.start_at AND s.slot_start < run.end_at
  AND s.in_gateway='*' AND s.out_gateway='*' AND s.call_type='*' AND s.destination_group='*' ORDER BY 1"""
p = [text("Method", "Register a run with `POST /api/v1/test-runs` (planned CPS profile, planned AHT). Offered CPS/AHT/Erlang are the **owner's planned values**, never measured. Use `monitoring-report capacity --run <id>` for the knee analysis. This project generates no traffic.", 0, 0, h=3),
     table_sql("Test runs", "SELECT id, label, start_at, end_at, planned_cps, planned_aht_s, planned_erlang, notes FROM test_runs ORDER BY start_at DESC LIMIT 50", 0, 3, h=6),
     ts_sql("Carried vs time in run", CAP_SQL, 0, 9, w=24, h=10)]
RUN = {"name": "run", "label": "Test run", "type": "query", "datasource": PG, "query": "SELECT id AS __value, label || ' (#' || id || ')' AS __text FROM test_runs ORDER BY start_at DESC", "refresh": 1, "current": {}}
boards["capacity"] = dashboard("pbx-capacity", "PBX Capacity (test runs)", p, [RUN], ["capacity"])

os.makedirs(OUT, exist_ok=True)
for name, d in boards.items():
    with open(os.path.join(OUT, f"{name}.json"), "w") as f:
        json.dump(d, f, indent=1, sort_keys=True)
        f.write("\n")
print(f"wrote {len(boards)} dashboards to {os.path.normpath(OUT)}")
