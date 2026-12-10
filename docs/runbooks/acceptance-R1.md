# R1 - Calls continue while the monitoring server is down

**Status: NOT YET EXECUTED.** No FreeSWITCH test instance with owner-supplied
traffic was available during implementation. The results table below is empty
on purpose. Do not report R1 as passed until it has been run and filled in.

## Purpose

Prove that a complete outage of the monitoring server (all containers of
`deployments/server/docker-compose.yml`, or the network path to it) has no
effect on call processing on the PBX host, and that the agent and heplify stay
within their resource limits while the server is unreachable.

Related automated tests (synthetic, no FreeSWITCH): A1 and A4 outage, see
[acceptance-automated.md](acceptance-automated.md). R1 confirms the same
behaviour against a real FreeSWITCH.

## Preconditions

- A **test** FreeSWITCH host, never the production PBX. Record its
  `fs_cli -x version` output.
- `monitoring-agent` and `heplify` installed on that host per
  [../install.md](../install.md), both `active (running)`.
- The server stack running and receiving data from this agent (Grafana
  dashboard "Monitoring pipeline health" shows the node).
- Test traffic supplied by the owner from outside this project (for example
  through the PBX's gateway relay feature). **This project generates no
  traffic.** Use a steady load the owner can keep constant for at least
  15 minutes.
- Register the window as a test run (see [../test-traffic.md](../test-traffic.md))
  so the traffic is visible in the KPIs afterwards.
- `sysstat` (`pidstat`) available on the PBX host, or use the `/proc` commands below.

## Procedure

Set variables used below (adjust the port if `health.listen` was changed in
`/etc/monitoring-agent/agent.yaml`; the shipped default is `127.0.0.1:9781`):

```bash
HEALTH=127.0.0.1:9781
FS_PID=$(pidof freeswitch)
AG_PID=$(systemctl show -p MainPID --value monitoring-agent)
HP_PID=$(systemctl show -p MainPID --value heplify)
```

1. Baseline (5 min) with the server up and the owner's traffic running:

   ```bash
   fs_cli -x "show channels count"
   fs_cli -x "status"
   curl -s http://$HEALTH/healthz | jq '{connected,queue_depth,queue_bytes,dropped,reader_drops,transport_errors}'
   pidstat -u -r -p $FS_PID,$AG_PID,$HP_PID 10 30 > r1-baseline-pidstat.txt
   ```

2. Take the server down. Either on the server host:

   ```bash
   cd deployments/server && docker compose stop
   ```

   or, to simulate a network loss, block the agent's outbound HTTPS and the HEP
   TLS ports on the **PBX test host** firewall (document the exact rule you used).

3. Keep the owner's traffic running for at least 10 minutes. Every 60 s record:

   ```bash
   date -u +%FT%TZ
   fs_cli -x "show channels count"
   curl -s http://$HEALTH/healthz | jq '{connected,queue_depth,queue_bytes,queue_max_events,queue_max_bytes,dropped,reader_drops,transport_errors,retries}'
   grep -E 'VmRSS|Threads' /proc/$AG_PID/status
   grep -E 'VmRSS|Threads' /proc/$HP_PID/status
   systemctl show -p MemoryCurrent,CPUUsageNSec monitoring-agent heplify
   ```

   In parallel:

   ```bash
   pidstat -u -r -p $FS_PID,$AG_PID,$HP_PID 10 60 > r1-outage-pidstat.txt
   ```

4. Ask the owner to report, from his traffic source, call success and failure
   counts for the baseline window and for the outage window (this project does
   not measure them independently while the server is down).

5. Bring the server back (`docker compose start` or remove the firewall rule).
   Record the time. Then watch the queue drain:

   ```bash
   watch -n 5 "curl -s http://$HEALTH/healthz | jq '{queue_depth,dropped,transport_errors,retries}'"
   ```

6. After the queue is empty, check on the server that the outage window has
   data: Grafana "Monitoring pipeline health" (agent queue depth, dropped
   events) and "PBX Traffic" for the outage minutes. If events were dropped,
   the alert `MonitoringAgentDrops` fires and `monitoring_agent_gap_events_total`
   increases (see [agent-drops.md](agent-drops.md)).

7. Confirm that neither service restarted:

   ```bash
   systemctl show -p NRestarts monitoring-agent heplify
   journalctl -u monitoring-agent -u heplify --since "<outage start>" | grep -iE 'oom|killed|panic' || echo none
   ```

## Pass criteria

- Owner-reported call success rate during the outage is not lower than in the
  baseline (within the owner's normal variation).
- FreeSWITCH CPU and RSS during the outage are within the baseline variation.
- `connected` stays `true` (ESL connection unaffected), `reader_drops` stays `0`.
- Agent and heplify memory stay below their systemd `MemoryMax` (512M each in the
  shipped units); `NRestarts` unchanged; no OOM.
- If the queue limit (`queue.max_events` / `queue.max_bytes`) was reached, drops
  follow the priority order (CHANNEL_PROGRESS and bridge events first,
  CHANNEL_HANGUP_COMPLETE last) and a gap is reported after recovery.

## Results (fill in; not yet executed)

| Item | Value |
|---|---|
| Date / operator | |
| FreeSWITCH version | |
| Agent version (`monitoring-agent -version`) | |
| Owner traffic profile (CPS, AHT, source) | |
| Outage method (compose stop / firewall) and duration | |
| Calls OK / failed, baseline (owner) | |
| Calls OK / failed, outage (owner) | |
| FreeSWITCH CPU % / RSS, baseline | |
| FreeSWITCH CPU % / RSS, outage | |
| Agent RSS max during outage | |
| heplify RSS max during outage | |
| Agent `queue_depth` / `queue_bytes` max | |
| Agent `dropped` (by type) | |
| `reader_drops` | |
| ESL `connected` throughout (yes/no) | |
| Queue drained after recovery (seconds) | |
| `NRestarts` agent / heplify before and after | |
| Verdict (PASS / FAIL) and notes | |
