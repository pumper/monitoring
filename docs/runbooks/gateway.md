# Runbook: gateways (down, not registered, flapping)

> Read-only rule: the monitoring system never changes FreeSWITCH. It never
> restarts profiles, kills or re-registers gateways (`killgw`, `rescan`,
> `profile restart` are not in the agent's allowlist and are refused in code).
> Any such action is a PBX operations decision.
>
> Thresholds in `alerts.yml` are **placeholders** (tune to SLA and baseline).

## Alerts

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `GatewayDown` | `max by (node_id, gateway) (freeswitch_gateway_up) == 0` (OPTIONS ping status DOWN) | 3m | critical |
| `GatewayNotRegistered` | `max by (node_id, gateway) (freeswitch_gateway_registered) == 0` (registering gateway not REGED) | 5m | critical |
| `GatewayFlapping` | `increase(freeswitch_gateway_state_changes_total[30m]) > 4` | 0m | warning |

## Meaning

Gateway state comes from two read-only sources on the agent: the
`CUSTOM sofia::gateway_state` event and the allowlisted command
`sofia xmlstatus gateway <name>` every `commands.interval` (default 15 s).

- `freeswitch_gateway_up`: 1 when sofia's OPTIONS ping status is UP.
- `freeswitch_gateway_registered`: 1 when REGED, 0 when registering but not
  REGED; **absent** for gateways with `register=false` (NOREG), so those never
  trigger `GatewayNotRegistered`.
- `freeswitch_gateway_state_changes_total`: state or ping-status changes.

## First checks

Dashboards: **PBX Gateways** ("Gateway up (OPTIONS ping)", "Registration
state", "OPTIONS RTT (sofia pingtime)", "OPTIONS RTT P95 (sip-kpi)", "Failed
calls in/out", "Gateway state and flaps"), **PBX Quality** (ASR/NER for the
gateway).

Read-only on the PBX host:

```bash
fs_cli -x "sofia xmlstatus gateway <gateway>"     # state, status, pingtime, calls-in/out, failed-calls-in/out
fs_cli -x "sofia status"
```

Monitoring DB:

```sql
SELECT * FROM gateway_states WHERE gateway = '<gateway>';
SELECT * FROM gateway_state_changes WHERE gateway = '<gateway>' ORDER BY at DESC LIMIT 20;
```

## Likely causes and actions

| Cause | Evidence | Action |
|---|---|---|
| Carrier/peer unreachable | ping DOWN, OPTIONS RTT missing | network check from the PBX host (ping/traceroute are fine); escalate to carrier |
| Registration rejected | NOT REGED, failed state | credentials or carrier account issue: PBX operations |
| Unstable link | flapping, RTT spikes | network path; carrier |
| Gateway removed or renamed | series stale for one gateway | expected after a PBX change; the agent rediscovers gateways when `commands.gateways` is empty |
