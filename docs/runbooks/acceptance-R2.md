# R2 - PBX unaffected while stack components are stopped

**Status: NOT YET EXECUTED.** No FreeSWITCH test instance with owner-supplied
traffic was available. The results table is empty on purpose.

## Purpose

Stop each component of the server stack in turn and show that the PBX keeps
processing calls normally, the agent and heplify on the PBX host are not
disturbed, and the stack recovers without manual repair.

The automated test A3 (`TestA3StackFailure`) does the same against the real
stack with a mock ESL and synthetic events; R2 adds a real FreeSWITCH and real
traffic. See [acceptance-automated.md](acceptance-automated.md).

## Preconditions

- A **test** FreeSWITCH host, never production. Record `fs_cli -x version`.
- Agent and heplify installed on it ([../install.md](../install.md)), server
  stack deployed ([../deployment.md](../deployment.md)) and healthy:
  `docker compose ps` shows every service running/healthy.
- Steady test traffic supplied by the owner (for example via the PBX gateway
  relay). This project generates no traffic. Register a test run
  ([../test-traffic.md](../test-traffic.md)).
- Shell on both hosts.

## Procedure

On the PBX test host:

```bash
HEALTH=127.0.0.1:9781        # health.listen from /etc/monitoring-agent/agent.yaml
FS_PID=$(pidof freeswitch)
AG_PID=$(systemctl show -p MainPID --value monitoring-agent)
HP_PID=$(systemctl show -p MainPID --value heplify)
pidstat -u -r -p $FS_PID,$AG_PID,$HP_PID 10 > r2-pidstat.txt &   # stop with kill %1 at the end
```

On the server host, in `deployments/server`, for each service in this order
(the service names of `docker-compose.yml`):

`nats`, `postgres`, `homer-db`, `grafana`, `homer-app`, `heplify-server`,
`sip-kpi`, `prometheus`, `alertmanager`, `processor`, `ingestion`, `caddy`

```bash
SVC=nats                       # repeat for each service
date -u +%FT%TZ; docker compose stop $SVC
sleep 120                      # traffic keeps running
date -u +%FT%TZ; docker compose start $SVC
docker compose ps $SVC         # wait for running/healthy
```

While each service is down, on the PBX host every 30 s:

```bash
fs_cli -x "show channels count"
curl -s http://$HEALTH/healthz | jq '{connected,queue_depth,dropped,reader_drops,transport_errors}'
systemctl is-active monitoring-agent heplify
```

After each restart, wait until the agent queue is drained (`queue_depth`
back near 0) before stopping the next service.

At the end:

```bash
systemctl show -p NRestarts monitoring-agent heplify
cd deployments/server && docker compose ps
```

and in Grafana check "Monitoring pipeline health" and "PBX Overview" for the
whole period (gaps in SIP data in HOMER while `heplify-server` was stopped are
expected: HEP is not buffered by this project).

## Pass criteria

- Owner-reported call success during each stop equals the baseline.
- FreeSWITCH CPU / RSS unchanged within normal variation.
- Agent: `connected` true, `reader_drops` 0, no restart. Queue grows only while
  `ingestion`, `nats` or `caddy` is down (they are on the ingest path) and drains
  afterwards.
- Every service returns to running/healthy by itself after `start`; no manual
  repair (no volume edits, no re-init).
- After recovery, dashboards show data for the stop window of services that
  are not on the HEP path.

## Results (fill in; not yet executed)

| Service stopped | Stop / start (UTC) | Calls OK/failed (owner) | FS CPU % / RSS | Agent connected / reader_drops / drops | Max queue_depth | Healthy again after (s) | Manual repair needed | Notes |
|---|---|---|---|---|---|---|---|---|
| nats | | | | | | | | |
| postgres | | | | | | | | |
| homer-db | | | | | | | | |
| grafana | | | | | | | | |
| homer-app | | | | | | | | |
| heplify-server | | | | | | | | |
| sip-kpi | | | | | | | | |
| prometheus | | | | | | | | |
| alertmanager | | | | | | | | |
| processor | | | | | | | | |
| ingestion | | | | | | | | |
| caddy | | | | | | | | |

Verdict (PASS / FAIL), operator, date, FreeSWITCH version:
