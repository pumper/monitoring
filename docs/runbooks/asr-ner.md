# Runbook: ASR, ABR, NER, SER low

> Read-only rule: the monitoring system never changes FreeSWITCH. Routing,
> gateway or trunk changes are PBX operations decisions, not monitoring actions.
>
> Thresholds in `alerts.yml` are **placeholders**, none is a standards-defined
> limit. Tune them to the owner's SLA and the observed baseline per gateway.

## Alerts

All use production traffic only (`traffic_class="production"`) and require
more than 50 seizures (or bids) in 15 min so that low volume does not alert.

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `ASRLow` | `gateway:pbx_asr_percent:rate15m < 30` per `node_id, gateway_out` | 15m | warning |
| `ASRDropVsBaseline` | `node:pbx_asr_percent:baseline_1d - node:pbx_asr_percent:rate15m > 15` (points below the same time yesterday) | 15m | warning |
| `ABRLow` | `node:pbx_abr_percent:rate15m < 30` | 15m | warning |
| `NERLow` | `gateway:pbx_ner_percent:rate15m < 90` per `gateway_out` | 15m | warning |
| `SERLow` | `gateway:pbx_ser_percent:rate15m < 30` per `gateway_out` | 15m | warning |

Recording rules are in `deployments/server/prometheus/rules/recording.yml`:
ASR = answered seizures / seizures; ABR = answered bids / bids; NER = NER-class
outcomes / seizures; SER = 200 / (INVITEs - 3xx). The NER categories and the
hangup-cause-to-SIP mapping are configured in `config/kpi.yaml` (`ner`,
`cause_to_sip`) and **must be reviewed by the owner**.

These alerts are inhibited while the node's agent is down or ESL-disconnected
([agent-down.md](agent-down.md)).

## Meaning

- **ASR/SER low on one gateway**: the carrier behind `gateway_out` answers fewer
  calls than usual. Often a carrier-side issue (rejects, congestion, routing).
- **NER low**: the share of "network effective" outcomes (answer, busy, ring no
  answer, terminal reject) is low, i.e. many network-type failures (5xx,
  timeouts) - points at the network/carrier rather than at user behaviour.
- **ABR low**: inbound bids are answered less often (callee side, IVR, or
  internal blocking).
- **ASR drop vs baseline**: a relative drop that a fixed threshold would miss.

## First checks

Dashboards: **PBX Quality (ASR, ABR, NER, SER, SEER, ISA, blocking)** (by
gateway and destination group), **PBX Response codes** (which codes and which
producer - PBX or trunk), **PBX Gateways** (state, failed calls),
**PBX Call search** (filter by gateway and result class, open calls in HOMER).

Read-only command on the PBX host if needed:

```bash
fs_cli -x "sofia xmlstatus gateway <gateway>"
```

## Likely causes and actions

| Cause | Evidence | Action |
|---|---|---|
| Carrier rejects or congestion | 5xx/408 with producer `trunk` for that gateway | contact carrier with sample Call-IDs from HOMER (SIP retained 72 h) |
| Gateway down/unregistered | `GatewayDown` / `GatewayNotRegistered` firing | see [gateway.md](gateway.md) |
| Destination mix changed | one destination group dominates failures | compare by destination group (if configured in `config/kpi.yaml`) |
| Internal blocking | ABR low with `InternalBlockingHigh` | see [blocking.md](blocking.md) |
| Test traffic counted as production | traffic tagged incorrectly | check tagging ([../test-traffic.md](../test-traffic.md)); test traffic outside a registered run is `test_excluded` and not part of these rules |
| Threshold not tuned | alert on normal behaviour | adjust the placeholder threshold in `alerts.yml`, then `make promtool` |
