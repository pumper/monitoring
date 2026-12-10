# Runbook: agent down / no events

> Read-only rule: the monitoring system never changes FreeSWITCH. Nothing in
> this runbook restarts, reloads or reconfigures FreeSWITCH. If FreeSWITCH
> itself needs action, that is a PBX operations decision outside monitoring.
>
> Thresholds in `deployments/server/prometheus/rules/alerts.yml` are
> **placeholders** to be tuned to the owner's SLA and observed baseline.

## Alerts

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `MonitoringAgentDown` | `time() - max by (node_id) (monitoring_agent_last_status_timestamp_seconds) > 120` | 2m | critical |
| `MonitoringAgentStatusAbsent` | `absent(monitoring_agent_last_status_timestamp_seconds)` (no node reported at all) | 10m | critical |
| `MonitoringAgentESLDisconnected` | `max by (node_id) (monitoring_agent_esl_connected) == 0` | 2m | critical |
| `MonitoringNoEvents` | `time() - max by (node_id) (monitoring_agent_last_event_timestamp_seconds) > 90` (not even HEARTBEAT) | 2m | warning |

Alertmanager inhibits the quality alerts (`ASR.*`, `ABR.*`, `NER.*`, `SER.*`,
`ISA.*`, `InternalBlocking.*`) and `MonitoringNoEvents` for the same `node_id`
while `MonitoringAgentDown` or `MonitoringAgentESLDisconnected` fires.

## Meaning

- **AgentDown**: the server has not received an `agent_status` message from
  this node for more than 2 minutes. The agent sends one at least every 10 s
  inside its batches. Either the agent is not running, or it cannot reach the
  server, or the server pipeline (ingestion -> JetStream -> processor) is not
  processing.
- **StatusAbsent**: no node has ever reported, or the metric vanished
  (processor restarted with no agent data yet, or no agent installed).
- **ESLDisconnected**: the agent reports it is not connected to the FreeSWITCH
  event socket. FreeSWITCH may be down/restarting, the ESL password or
  address is wrong, or the ESL ACL rejects the connection.
- **NoEvents**: connected but no event, not even HEARTBEAT (every 20 s by
  default, VERIFICATION.md V2), for 90 s.

Monitoring data for this node is incomplete while these fire. Calls on the PBX
are not affected by the agent being down.

## First checks

Dashboards: **Monitoring pipeline health**, **PBX Overview** ("Health of all
layers", "Agents connected").

On the PBX host:

```bash
systemctl status monitoring-agent
journalctl -u monitoring-agent --since "-30 min" -o cat | tail -50   # look for "esl connect failed", "esl disconnected", "batch permanently rejected"
curl -s http://127.0.0.1:9781/healthz | jq '{connected,reconnects,last_event_at,queue_depth,transport_errors,retries,dropped}'
```

(`9781` is the default `health.listen`; use the value in
`/etc/monitoring-agent/agent.yaml`.)

Read-only FreeSWITCH checks (allowed: they do not change anything):

```bash
fs_cli -x "status"
ss -ltn | grep 8021
```

From the PBX host, the server reachability:

```bash
curl -sS -o /dev/null -w '%{http_code}\n' https://<MONITORING_DOMAIN>/api/v1/ingest/events   # 401 without token = reachable
```

On the server:

```bash
cd deployments/server
docker compose ps ingestion nats processor
docker compose logs --since 30m ingestion processor | tail -100
```

## Likely causes and actions

| Cause | Evidence | Action |
|---|---|---|
| Agent stopped / crash loop | `systemctl status` not active; `NRestarts` growing | `journalctl`; fix config, then `systemctl restart monitoring-agent`. Validate first: `set -a; . /etc/monitoring-agent/agent.env; set +a; /usr/local/bin/monitoring-agent -config /etc/monitoring-agent/agent.yaml -check-config` |
| Token revoked or wrong | agent log shows rejected batches; ingestion requests with code 401/403 on the pipeline dashboard | issue a new token (`scripts/new-agent-token.sh <node_id>`), see [../tls-auth.md](../tls-auth.md) |
| Server unreachable (network, firewall, TLS) | `transport_errors` growing, `queue_depth` growing | fix the path; the agent buffers up to `queue.max_events` / `queue.max_bytes` (defaults 200000 / 256 MiB) and then drops by priority ([agent-drops.md](agent-drops.md)) |
| Pipeline stalled on the server | agents healthy and sending, but processor lag/age high | see [pipeline.md](pipeline.md) |
| FreeSWITCH down or restarting | `connected:false`, `fs_cli` fails | PBX operations issue; the agent reconnects by itself with backoff (`esl.backoff_min` 1s .. `esl.backoff_max` 30s) |
| Wrong ESL password / address / ACL | "esl connect failed" with an auth or connection error | correct `ESL_PASSWORD` in `/etc/monitoring-agent/agent.env` or `esl.addr`; restart the agent only |
| No agent installed (StatusAbsent only) | no node in `SELECT node_id, last_seen FROM nodes;` | install per [../install.md](../install.md) |
