# Runbook: internal blocking high

> Read-only rule: the monitoring system never changes FreeSWITCH. Dialplan,
> limits and routing changes are PBX operations decisions.
>
> Thresholds in `alerts.yml` are **placeholders** (tune to SLA and baseline).

## Alert

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `InternalBlockingHigh` | `node:pbx_internal_blocking_percent:rate15m > 2` with > 50 eligible production calls in 15m | 10m | critical |

Recording rule: `100 * increase(pbx_internal_blocked_total) /
increase(pbx_forward_eligible_total)` (production). Inhibited while the node's
agent is down.

## Meaning

Internal blocking = eligible A-leg calls that never got a B-leg. Eligibility and
the reason split come from `config/kpi.yaml` (`blocking`):

- not eligible (caller left or call served locally): `ORIGINATOR_CANCEL`,
  `NORMAL_CLEARING` by default;
- reasons: `capacity` (e.g. `SWITCH_CONGESTION`, `NORMAL_CIRCUIT_CONGESTION`,
  `RESOURCE_UNAVAILABLE`, `OUTGOING_CALL_BARRED`), `routing_failure`
  (`NO_ROUTE_DESTINATION`, `UNALLOCATED_NUMBER`, ...), `pbx_rejection`
  (`CALL_REJECTED`, `FACILITY_REJECTED`, ...); unlisted causes are `other`.

The mapping is a placeholder for the owner to review.

Calls rejected **before a channel exists** (max-sessions / sessions-per-second
limits answer `503 Maximum Calls In Progress`) are not in this KPI; they are only
visible in SIP ([capacity.md](capacity.md), `PBXRejects503`).

## First checks

Dashboards: **PBX Quality** ("Internal blocking % by reason"), **PBX Response
codes** ("Response codes, hangup causes and release party"), **PBX Call
search** (filter by hangup cause), **PBX Host and services** (sessions
headroom).

```sql
-- monitoring DB, last hour, blocked calls by reason and cause
SELECT block_reason, a_hangup_cause, count(*) FROM calls
 WHERE blocked AND start_at > now() - interval '1 hour' AND traffic_class = 'production'
 GROUP BY 1,2 ORDER BY 3 DESC;
```

## Likely causes and actions

| Reason | Typical cause | Action |
|---|---|---|
| `routing_failure` | missing route/DID, wrong number format from a carrier | PBX operations: check routing for the affected destinations |
| `capacity` | limits reached, gateway concurrency limits | check headroom ([capacity.md](capacity.md)) |
| `pbx_rejection` | barring, rejections by dialplan | confirm with PBX operations whether intended; if so, review `not_eligible_causes` / reasons in `config/kpi.yaml` |
| `other` | causes not in the mapping | add the cause to the right reason in `config/kpi.yaml` and restart `processor` |
