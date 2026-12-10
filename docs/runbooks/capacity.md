# Runbook: capacity (headroom, PBX 503 rejects)

> Read-only rule: the monitoring system never changes FreeSWITCH.
> `max-sessions` and `sessions-per-second` are PBX settings; raising them is a
> PBX operations decision and is never done by monitoring.
>
> Thresholds in `alerts.yml` are **placeholders** (tune to SLA and baseline).

## Alerts

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `SessionHeadroomLow` | `node:freeswitch_sessions_headroom_percent < 20` = `100 * (1 - freeswitch_sessions / freeswitch_max_sessions)` | 5m | critical |
| `SPSHeadroomLow` | `node:freeswitch_sps_headroom_percent < 20` = `100 * (1 - max_over_time(freeswitch_sessions_per_second[5m]) / freeswitch_sessions_per_second_limit)` | 2m | critical |
| `PBXRejects503` | `sum by (gateway) (rate(sipkpi_responses_total{method="INVITE",code="503",producer="pbx",direction="in"}[5m])) > 0.2` | 5m | critical |

## Meaning

- Session values come from FreeSWITCH HEARTBEAT (every 20 s):
  `freeswitch_sessions` = `Session-Count`, `freeswitch_max_sessions` =
  `Max-Sessions`, `freeswitch_sessions_per_second` = `Session-Per-Sec-Last`,
  `freeswitch_sessions_per_second_limit` = `Session-Per-Sec` (the configured
  limit, VERIFICATION.md V2).
- When either limit is reached, FreeSWITCH rejects new calls with
  `503 Maximum Calls In Progress` **before a channel exists**, so no ESL event is
  emitted (VERIFICATION.md V5). Those rejections are only visible in the SIP
  layer: `PBXRejects503` counts 503 responses produced by the PBX to inbound
  INVITEs.

## First checks

Dashboards: **PBX Host and services** ("FreeSWITCH sessions headroom %",
"FreeSWITCH SPS vs limit"), **PBX Traffic** (CPS, concurrent sessions),
**PBX Response codes** ("INVITE responses by code (sip-kpi)").

Read-only:

```bash
fs_cli -x "status"
fs_cli -x "show channels count"
```

## Likely causes and actions

| Cause | Evidence | Action |
|---|---|---|
| Real traffic growth | concurrent / CPS trend rising | capacity planning; use registered test runs and `monitoring-report capacity --run <id>` ([../test-traffic.md](../test-traffic.md)) |
| Burst / call storm | short CPS spike, many calls from few sources | check [security.md](security.md) (scan or fraud) |
| Calls not released (stuck channels) | sessions high while CPS normal | PBX operations investigation |
| 503 from PBX without headroom alarms | other limits (gateway concurrency, dialplan) | sample calls in HOMER; PBX operations |
