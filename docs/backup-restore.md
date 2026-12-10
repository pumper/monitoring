# Backup and restore

Not exercised in this repository: the procedures below use standard
PostgreSQL / Docker commands against the services and volumes defined in
`deployments/server/docker-compose.yml`. Test a restore before relying on it.

Commands run in `deployments/server`.

## What to back up

| Item | Where | Priority | Notes |
|---|---|---|---|
| Monitoring database `monitoring` | service `postgres`, volume `pg_data` | **high** | calls, legs, KPI slots (13 months of 5-min slots by default), test runs, annotations, gateway history |
| Secrets | `deployments/server/secrets/` | **high** | DB passwords, DSNs, agent token hashes, API token hashes, HEP TLS cert/key, CA key if you use the test CA. Store encrypted, offline |
| `.env` and local config | `deployments/server/.env`, `deployments/server/sip-kpi.yaml`, `config/kpi.yaml` | high | small; keep in your config management |
| HOMER database `homer_data` / `homer_config` | service `homer-db`, volume `homer_db_data` | optional | raw SIP is kept only 72 h (`HOMER_RETENTION_HOURS`); a backup is rarely useful. `homer_config` holds HOMER users/settings |
| Grafana | volume `grafana_data` | low | dashboards and datasources are provisioned from the repository (code); back up only if users/teams/preferences were created in the UI |
| Prometheus | volume `prometheus_data` | low | 90 days of metrics; long-term KPIs are in PostgreSQL `kpi_slots` |
| JetStream | volume `nats_data` | none | transient buffer (`JS_MAX_AGE` 48h); events are acknowledged into PostgreSQL. Do not restore an old JetStream volume over a newer database |
| Agent hosts | `/etc/monitoring-agent/`, `/etc/heplify/` | medium | config and secrets on each PBX host |

## Monitoring database

Backup (logical, consistent, compressed custom format):

```bash
docker compose exec -T postgres pg_dump -U monitoring -d monitoring -Fc > monitoring-$(date -u +%Y%m%dT%H%MZ).dump
```

The database is partitioned by day; `pg_dump` includes all partitions. Size can
be large; consider excluding the 72 h `raw_events` data if space matters:

```bash
docker compose exec -T postgres pg_dump -U monitoring -d monitoring -Fc --exclude-table-data='raw_events*' > monitoring-noraw.dump
```

Roles `grafana_ro` and `mon_api` are cluster-level objects and are **not** in
`pg_dump`. They are created by `postgres/init-roles.sh` on an empty volume.

Restore into a fresh stack:

```bash
docker compose up -d postgres                       # empty volume: init creates roles grafana_ro, mon_api
docker compose exec -T postgres pg_restore -U monitoring -d monitoring --clean --if-exists --no-owner < monitoring-<ts>.dump
docker compose up -d                                # processor checks migrations (checksums) at start
```

Restore with the **same secrets** directory (passwords in the DSN files must
match the roles). The processor refuses to start if an applied migration in the
dump has a different checksum than the binary (see [upgrade.md](upgrade.md));
restore with the version that wrote the dump or newer.

## HOMER database (optional)

```bash
docker compose exec -T homer-db pg_dump -U homer -d homer_config -Fc > homer_config.dump
docker compose exec -T homer-db pg_dump -U homer -d homer_data   -Fc > homer_data.dump     # usually skipped
```

After restoring `homer_data`, `homer-pruner` drops partitions older than the
retention on its next run.

## Volumes (alternative: cold copy)

With the stack stopped, any named volume can be archived:

```bash
docker compose stop
docker run --rm -v monitoring_pg_data:/v -v "$PWD":/b alpine tar czf /b/pg_data.tgz -C /v .
docker compose start
```

Volume names carry the compose project prefix (`monitoring_` by default; check
with `docker volume ls`).

## Secrets

```bash
tar czf - -C deployments/server secrets | gpg -c > secrets-$(date -u +%F).tgz.gpg
```

Losing `ingest_tokens.yaml` means re-issuing every agent token
(`scripts/new-agent-token.sh`). Losing the HEP CA key (test CA only) means
re-issuing `ca.pem` to every PBX host.
