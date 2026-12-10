# Runbook: server pipeline (ingestion, JetStream, processor, PostgreSQL)

> Read-only rule: the monitoring system never changes FreeSWITCH. Pipeline
> problems never affect calls; they only delay or lose monitoring data.
>
> Thresholds in `alerts.yml` are **placeholders** (tune to SLA and baseline).

## Alerts

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `MonitoringIngestionErrors` | `sum(rate(monitoring_ingest_requests_total{code=~"5..\|401\|403"}[5m])) > 0.1` | 10m | warning |
| `MonitoringPublishErrors` | `increase(monitoring_ingest_publish_errors_total[5m]) > 0` | 5m | critical |
| `MonitoringProcessorErrors` | `sum(rate(monitoring_processor_errors_total[5m])) > 0` | 10m | warning |
| `MonitoringJetStreamLag` | `max(monitoring_processor_jetstream_pending) > 50000` | 5m | warning |
| `MonitoringProcessorStale` | `max(monitoring_processor_last_message_age_seconds) > 300` | 5m | warning |
| `MonitoringPostgresDown` | `pg_up == 0` (postgres-exporter, label `db` = monitoring or homer) | 2m | critical |

## Meaning

- Ingestion acknowledges a batch only after JetStream accepted it. Publish
  errors mean JetStream (service `nats`) is down, full, or slow; ingestion then
  answers 503 and agents keep the events queued and retry.
- 401/403 on ingestion: unknown/revoked token, or a token used for another
  `node_id`.
- Processor errors / lag / stale: the processor cannot keep up or cannot write
  PostgreSQL; KPIs and call search lag behind real time.
- `pg_up == 0`: one of the two PostgreSQL instances is down (`db="monitoring"`
  is the service `postgres`, `db="homer"` is `homer-db`).

## First checks

Dashboards: **Monitoring pipeline health** ("Ingestion requests by code",
"Ingested events by result", "Processor lag and message age", "Processor
errors by stage"), **PBX Host and services** ("Monitoring databases size").

```bash
cd deployments/server
docker compose ps
docker compose logs --since 30m ingestion | tail -100
docker compose logs --since 30m processor | tail -100
docker compose logs --since 30m nats | tail -50
docker compose exec postgres pg_isready -U monitoring -d monitoring
docker compose exec homer-db pg_isready -U homer -d homer_config
df -h
docker system df -v | grep -E 'nats_data|pg_data|homer_db_data'
```

Health endpoints (inside the stack network; `wget` is used by the compose
health checks): ingestion `:9101/healthz` (fails when NATS is disconnected),
processor `:9102/healthz` (fails when PostgreSQL does not answer).

## Likely causes and actions

| Cause | Evidence | Action |
|---|---|---|
| NATS down or restarting | publish errors; ingestion `/healthz` fails | `docker compose start nats`; agents retry with the same event ids, JetStream dedups within `JS_DUPLICATE_WINDOW` (default 30m) |
| JetStream storage limits reached | NATS logs; stream at `JS_MAX_BYTES_GB` (default 20) or `max_file_store` 30GB in `nats/nats.conf`; disk full | free disk ([disk.md](disk.md)); review limits; the stream also drops messages older than `JS_MAX_AGE` (default 48h) |
| Token problems (401/403) | ingestion logs, agent logs | see [../tls-auth.md](../tls-auth.md) token rotation; 403 = token belongs to another `node_id` |
| PostgreSQL down | `pg_up == 0`, processor `/healthz` failing | `docker compose start postgres` (or `homer-db`); the processor waits and resumes; check disk and logs before restart |
| Processor slow | lag rising while errors are 0 | check PostgreSQL load and disk IO; processor `mem_limit` is 2g |
| Migration refused at processor start | log "was modified after being applied (checksum mismatch)" | an applied migration file was edited; restore it and add a new migration ([../upgrade.md](../upgrade.md)) |

Everything recovers without manual repair once the failed component is back
(automated test A3, [acceptance-automated.md](acceptance-automated.md)).
