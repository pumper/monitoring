# Runbook: disk, retention and database size

> Read-only rule: the monitoring system never changes FreeSWITCH. On the PBX
> host, do not delete FreeSWITCH files from a monitoring runbook; report the
> condition to PBX operations.
>
> Thresholds in `alerts.yml` are **placeholders** (tune to SLA and baseline).
> The 400 GB database threshold is explicitly a placeholder.

## Alerts

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `HomerPrunerStale` | `time() - homer_pruner_last_success_timestamp_seconds > 7200` | 10m | warning |
| `HostDiskFull` | `max by (node_id, mount) (host_filesystem_used_ratio) > 0.85` (PBX host mounts from `host.mounts`) | 10m | warning |
| `MonitoringDatabaseLarge` | `max by (db, datname) (pg_database_size_bytes{datname=~"monitoring\|homer_data"}) > 400e9` | 30m | warning |

## Meaning

- **HomerPrunerStale**: the `homer-pruner` service enforces the HOMER raw SIP
  retention (`HOMER_RETENTION_HOURS`, default 72) by dropping hourly partitions
  every 10 minutes. It has not succeeded for 2 hours, so HOMER grows beyond the
  retention. heplify-server's own daily rotation (`DBDROPDAYS=4`) remains as a
  safety net (whole days only).
- **HostDiskFull**: a filesystem on a PBX host (agent `host.mounts`, default
  `/` and `/var/lib/freeswitch`) is above 85 %. This is a PBX host condition
  reported by monitoring.
- **MonitoringDatabaseLarge**: the monitoring DB or the HOMER data DB is above
  the size threshold; retention may not be working or the volume grew.

## First checks

Dashboards: **PBX Host and services** ("Filesystem used (PBX host)",
"Monitoring databases size").

Server:

```bash
cd deployments/server
docker compose ps homer-pruner
docker compose logs --since 3h homer-pruner | tail -50
df -h
docker system df -v
# list HOMER partitions (oldest first)
docker compose exec homer-db psql -U homer -d homer_data -Atc \
  "SELECT relname FROM pg_class WHERE relname ~ '^hep_proto_[0-9]+_[a-z]+_[0-9]{8}_[0-9]{4}\$' ORDER BY substring(relname from '[0-9]{8}_[0-9]{4}\$') LIMIT 20;"
# database sizes
docker compose exec postgres psql -U monitoring -d monitoring -Atc "SELECT pg_size_pretty(pg_database_size('monitoring'));"
docker compose exec homer-db psql -U homer -d homer_data -Atc "SELECT pg_size_pretty(pg_database_size('homer_data'));"
```

Dry run of the pruner (lists what it would drop):

```bash
docker compose run --rm homer-pruner homer-pruner -once -dry-run
```

PBX host:

```bash
df -h
```

## Likely causes and actions

| Cause | Evidence | Action |
|---|---|---|
| homer-pruner cannot connect to `homer-db` | "connect" warnings in its log | fix `homer-db` ([pipeline.md](pipeline.md)); then `docker compose run --rm homer-pruner homer-pruner -once` |
| More SIP stored than sized for | HOMER DB growing faster than planned | check the discard list `HOMER_DISCARD_METHODS` (default `OPTIONS,REGISTER,SUBSCRIBE,NOTIFY`); lower `HOMER_RETENTION_HOURS`; size disks using the measured stored size per message (about 2.2-2.6 KB per message including indexes, research-homer.md section 5) |
| Monitoring DB retention not running | old partitions present | processor applies retention every 10 minutes (`RETENTION_RAW_EVENTS` 72h and `RETENTION_LEGS` 2160h in compose; 5-min slots 396 days by default); check processor logs |
| JetStream volume growing | `nats_data` large | limited by `JS_MAX_BYTES_GB` (20) and `max_file_store` 30GB in `nats/nats.conf` |
| Prometheus volume | `prometheus_data` large | `PROMETHEUS_RETENTION` (default 90d) |
| PBX host disk (HostDiskFull) | `df` on the PBX host | hand over to PBX operations; agent and heplify write no data files on the PBX host (heplify has a small state dir `/var/lib/heplify`) |

Changing retention: set `HOMER_RETENTION_HOURS` in `deployments/server/.env`
and `docker compose up -d homer-pruner ingestion` (ingestion uses it for the
"SIP not retained" decision in the JSON API) and `docker compose up -d grafana`
(the dashboards take the same value at container start).
