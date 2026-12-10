# Runbook: SIP errors (ISA, 408/503/504)

> Read-only rule: the monitoring system never changes FreeSWITCH. Any change
> to trunks, timers or routing is a PBX operations decision.
>
> Thresholds in `alerts.yml` are **placeholders** (tune to SLA and baseline).

## Alerts

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `ISAHigh` | `gateway:pbx_isa_percent:rate15m > 5` per `gateway_out`, with > 50 production seizures in 15m. ISA = outbound INVITEs ending in 408, 500, 503 or 504 (from ESL) | 10m | warning |
| `SIP5xxOrTimeoutRateHigh` | `sum by (gateway) (rate(sipkpi_responses_total{method="INVITE",code=~"408\|503\|504"}[5m])) / sum by (gateway) (rate(sipkpi_initial_invites_total[5m])) > 0.05` (from sip-kpi) | 10m | warning |

## Meaning

Many INVITEs end in server errors or timeouts. `ISAHigh` comes from the
FreeSWITCH call model (ESL); `SIP5xxOrTimeoutRateHigh` comes from the passive
SIP capture (sip-kpi), which also sees rejections that never create a channel.
The `producer` label of `sipkpi_responses_total` tells who generated the
response: `pbx` (sent from a configured PBX address), `trunk` (from a
configured peer in `sip-kpi.yaml`), or `unknown`.

## First checks

Dashboards: **PBX Response codes** ("INVITE responses by code (sip-kpi)",
"INVITE responses by gateway (sip-kpi)", "Final responses by class and
producer"), **PBX SIP transactions** ("Retransmissions", "Timer expiry",
"481 and 408 rates"), **PBX Quality** ("ISA (408/500/503/504) %").

Prometheus (Grafana Explore):

```promql
sum by (gateway, code, producer, direction) (rate(sipkpi_responses_total{method="INVITE",code=~"408|5.."}[5m]))
sum by (gateway, direction) (rate(sipkpi_transaction_timeouts_total{method="INVITE"}[5m]))
```

Open sample calls in HOMER (`https://homer.<MONITORING_DOMAIN>`) via
**PBX Call search** (filter result class 408/503/504).

## Likely causes and actions

| Cause | Evidence | Action |
|---|---|---|
| Carrier overloaded or failing | 503/504 with producer `trunk` | escalate to carrier with Call-IDs |
| Network loss / unreachable peer | 408 and transaction timeouts, retransmissions rising | check network path; gateway OPTIONS state ([gateway.md](gateway.md)) |
| PBX rejects (503 produced by `pbx`) | producer `pbx`, direction `in` | see [capacity.md](capacity.md) (`PBXRejects503`) |
| Labels show gateway `none` | peers not configured | add trunk peers to `deployments/server/sip-kpi.yaml` (`peers`) and restart `sip-kpi` |
