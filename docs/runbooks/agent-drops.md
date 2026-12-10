# Runbook: agent drops / queue filling

> Read-only rule: the monitoring system never changes FreeSWITCH. Nothing here
> touches FreeSWITCH configuration or calls.
>
> Thresholds in `alerts.yml` are **placeholders** (tune to SLA and baseline).

## Alerts

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `MonitoringAgentDrops` | `sum by (node_id) (increase(monitoring_agent_gap_events_total[10m])) > 0` | 0m | warning |
| `MonitoringAgentQueueFilling` | `max by (node_id) (monitoring_agent_queue_events) > 100000` | 5m | warning |

## Meaning

- **Drops**: the agent's bounded queue overflowed and it discarded events. Every
  drop is counted per event type and reported to the server in a `gap` record
  (count, event types, time range); the processor turns those into
  `monitoring_agent_gap_events_total{node_id,event_type}`. KPIs for the gap
  window are **incomplete**. Drop order is priority-aware: CHANNEL_PROGRESS and
  bridge events first, then other lifecycle events, CHANNEL_HANGUP_COMPLETE last.
- **QueueFilling**: more than 100,000 events are waiting in the agent queue
  (default limit `queue.max_events: 200000`, `queue.max_bytes: 256 MiB`). The
  server is slow or unreachable, or the agent's send rate is limited.

Note: drops in the ESL **reader** handoff (`reader_drops` in the health
endpoint) are a different counter; they occur when the normalizer cannot keep
up and the raw-event channel (`esl.reader_buffer`, default 16384) is full. The
reader itself never blocks.

## First checks

Dashboard: **Monitoring pipeline health** ("Agent queue depth", "Agent
dropped events (gap records)", "Agent transport errors / reconnects",
"Ingestion requests by code").

PBX host:

```bash
curl -s http://127.0.0.1:9781/healthz | jq '{queue_depth,queue_bytes,queue_max_events,queue_max_bytes,dropped,reader_drops,transport_errors,retries,sent}'
journalctl -u monitoring-agent --since "-1h" -o cat | grep -iE 'reject|error' | tail
```

Server (which window was lost):

```sql
SELECT at, data FROM node_samples WHERE kind = 'gap' AND node_id = '<node_id>' ORDER BY at DESC LIMIT 20;
```

## Likely causes and actions

| Cause | Evidence | Action |
|---|---|---|
| Server outage or network loss longer than the queue covers | `transport_errors` rising, ingestion 5xx or no requests | restore the server/path ([pipeline.md](pipeline.md), [agent-down.md](agent-down.md)); the queue drains by itself |
| Ingestion rate limit | ingestion requests with code 429 | raise `INGEST_RATE_PER_AGENT` (default 20000 events/s per agent) on the ingestion service |
| Server slow (JetStream or processor lag) | `MonitoringJetStreamLag` / publish errors | see [pipeline.md](pipeline.md) |
| Queue too small for the expected outage | repeated drops during short outages | raise `queue.max_events` / `queue.max_bytes`; keep `max_bytes` well below the unit's `MemoryMax` (512M in the shipped unit) |
| Agent CPU-throttled (`CPUQuota=50%`) | high `reader_drops`; `systemctl show -p CPUUsageNSec monitoring-agent` | measure with runbook R3 before raising the quota |

After the cause is fixed, note the gap window in any report built from that
period (capacity reports, SLA figures).
