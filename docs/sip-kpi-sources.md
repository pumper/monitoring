# SIP KPI sources

Which SIP-layer KPI comes from where. Three sources exist:

1. **heplify-server** (HOMER collector) Prometheus metrics, scraped as job
   `heplify-server`.
2. **sip-kpi** (`cmd/sip-kpi`, `internal/sipkpi`): this project's collector. It
   gets its own HEP/TLS copy of every captured message from heplify (second
   transport, port 9063), so it also sees the methods HOMER does not store.
3. **ESL** (agent -> processor): call-model KPIs computed from FreeSWITCH events
   (ASR, NER, ISA, D_Create, SRD from ESL timestamps, blocking ...), see
   `pbx_*` metrics and `kpi_slots`.

## heplify-server metrics (consumed, not computed here)

From VERIFICATION.md V7 / research-homer.md section 3:

| Metric | Use |
|---|---|
| `heplify_packets_total{node_id,type}` | HOMER ingest volume ("HomerNoSIP" alert, Overview "HOMER SIP msgs/s") |
| `heplify_method_response{target_name,direction,node_id,response,method}` | method/response counts of **stored** messages (each Call-ID+CSeq+response once) |
| `heplify_kpi_srd`, `heplify_kpi_rrd` | gauges; not observed in the lab |
| `heplify_db_*` | storage health |
| `rtcp_*`, `rtcpxr_*` | empty: no RTCP from the PBX ([known-limitations.md](known-limitations.md)) |

Messages discarded by `DiscardMethod` (OPTIONS, REGISTER, SUBSCRIBE, NOTIFY by
default) are **not counted** in heplify-server metrics. That is why sip-kpi exists.

## What sip-kpi computes

Header-only SIP parser (no bodies). Transactions keyed by Call-ID, top Via
branch, CSeq number and method; bounded tables with TTL. Labels are bounded:
`method` (known methods or `UNKNOWN`), `code`, `class`, `producer`
(`pbx`, `trunk`, `unknown`), `gateway` (configured peer name or `none`),
`direction` (`in`, `out`, `unknown` relative to the PBX), `proto`. No IPs,
numbers or Call-IDs in labels.

| Metric | KPI |
|---|---|
| `sipkpi_messages_total{method,kind,direction,gateway,proto}` | total message rate (MPS), per method, including discarded methods |
| `sipkpi_initial_invites_total{gateway,direction}` | initial INVITE rate (no To-tag, first transmission) |
| `sipkpi_responses_total{method,code,class,producer,gateway,direction}` | response codes by producer, gateway and request direction; 481/408 rates; 408/503/504 share |
| `sipkpi_retransmissions_total{kind,method,gateway,direction}` | retransmitted requests and responses |
| `sipkpi_duplicate_final_responses_total` | duplicate final responses |
| `sipkpi_transaction_timeouts_total` | no final response within 64*T1 (timer B/F expiry indicator) |
| `sipkpi_delay_ms{kind}` histogram | `trying` (INVITE -> 100), `srd` (INVITE -> first non-100 provisional), `invite_final`, `ack` (2xx -> ACK), `bye` (BYE -> final) |
| `sipkpi_options_rtt_ms{gateway}` histogram | OPTIONS round-trip per trunk gateway (OPTIONS are not stored in HOMER) |
| `sipkpi_orphan_responses_total` | responses whose request was not seen |
| `sipkpi_unknown_source_invites_total` | initial INVITEs from a source that is not a PBX address, not a configured peer, not a recently registered client |
| `sipkpi_source_events_total{category}` | per-source security events summed: `unknown_invite`, `resp_401`, `resp_403`, `resp_407`, `discarded_method` |
| `sipkpi_ignored_packets_total{reason}` | `not_sip`, `keepalive` (double-CRLF), `malformed` |
| `sipkpi_dropped_total{reason}` | own drops (`transaction_table_full`, `source_table_full`, `topn_write_failed`) |
| `sipkpi_transactions`, `sipkpi_sources` | table sizes |
| `sipkpi_hep_packets_total{listener,result}` | HEP input |

Producer and direction depend on `pbx_addresses` and `peers` in
`deployments/server/sip-kpi.yaml`. Gateway OPTIONS ping state and time also
come from FreeSWITCH itself (`sofia xmlstatus`, `freeswitch_gateway_ping_ms`);
the Gateways dashboard shows both.

## Top-N sources (`sip_sources` table)

sip-kpi keeps per-source counters in memory (bounded: 100000 sources, idle
TTL 15 min) for:

| Category | Counted when |
|---|---|
| `unknown_invite` | initial INVITE from an unknown source |
| `resp_401`, `resp_403`, `resp_407` | the PBX sends that response to a client; counted for the client IP (includes REGISTER brute force) |
| `discarded_method:<METHOD>` | a request of a discarded method from a non-PBX source (scan volume) |

Every `window` (default 1 min) the Top-N (`top_n`, default 20) sources per
category are written to PostgreSQL:

```
sip_sources(window_start, window_len, node_id, source_ip, category, count)
```

Retention 7 days (processor retention job). Shown on the **PBX Security**
dashboard ("Top sources (selected range)"); never as Prometheus labels.

## Credentials are never persisted

The parser copies only the start line and the few headers it needs (Call-ID,
CSeq, top Via branch, To-tag presence, From-tag, first token of Event).
`Authorization`, `Proxy-Authorization`, `WWW-Authenticate` and
`Proxy-Authenticate` are never copied out of the packet buffer
(`internal/sipkpi/sip.go`); nothing stores or logs them. Only source IPs,
methods, response codes and counters are kept. The HEP flow integration test
checks that a fixture Authorization value appears neither in HOMER rows nor in
sip-kpi output (PROGRESS.md M4).
