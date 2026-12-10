# Runbook: signaling delays (D_Create, SRD)

> Read-only rule: the monitoring system never changes FreeSWITCH.
>
> Thresholds in `alerts.yml` are **placeholders** (tune to SLA and baseline).

## Alerts

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `DCreateP99High` | `node:pbx_signaling_delay_ms:p99_15m{kind="d_create"} > 500` | 10m | warning |
| `SRDP99High` | `node:pbx_signaling_delay_ms:p99_15m{kind="srd"} > 5000` | 10m | warning |

The recording rule is `histogram_quantile(0.99, ...)` over
`pbx_signaling_delay_ms_bucket{traffic_class="production"}` (fixed buckets
5 ms .. 30 s) in 15-minute windows.

## Meaning

- **D_Create**: time from A-leg creation to B-leg creation inside FreeSWITCH
  (includes SIP parsing and dialplan execution). A high P99 points at the PBX
  itself: CPU, dialplan lookups, database calls from the dialplan, or load.
- **SRD**: from the outbound INVITE sent to the first provisional response,
  measured from ESL timestamps. A high P99 points at the remote side (carrier)
  or the network.

SIP-level delays from sip-kpi (`sipkpi_delay_ms{kind="trying"|"srd"|...}`) are a
second, independent source.

## First checks

Dashboards: **PBX Signaling delays** ("D_Create ...", "SRD ...", "PDD ...",
"SIP-level delays from sip-kpi (P95)", "D_Create P99 / min / max per slot"),
**PBX Host and services** (CPU, process group CPU for `freeswitch`), **PBX
Traffic** (CPS at the same time).

```promql
node:pbx_signaling_delay_ms:p99_15m
histogram_quantile(0.95, sum by (gateway, le) (rate(sipkpi_delay_ms_bucket{kind="srd"}[15m])))
```

## Likely causes and actions

| Cause | Evidence | Action |
|---|---|---|
| PBX host CPU saturated | `HostCPUHigh`, freeswitch group CPU high | see [host.md](host.md); PBX operations |
| Load spike | CPS peak at the same time | compare with capacity runs ([../test-traffic.md](../test-traffic.md)) |
| Slow carrier (SRD) | SRD high on one gateway only | escalate to carrier |
| Clock problems | `monitoring_agent_clock_offset_ms` large | check NTP on the PBX host; D_Create/SRD use FreeSWITCH timestamps, not the agent clock |
