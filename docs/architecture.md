# Architecture

## Overview

```
 PBX host (FreeSWITCH, host networking)                     Monitoring server (docker compose, deployments/server)
 ───────────────────────────────────────                    ─────────────────────────────────────────────────────────────
                                                                            ┌───────────── network: edge ─────────────┐
 FreeSWITCH ESL 127.0.0.1:8021                                              │                                         │
   │ events (CHANNEL_*, HEARTBEAT,                                          │  caddy :443/:80                         │
   │ sofia::gateway_state) + allowlisted                                    │   ├─ /api/*      -> ingestion:8080      │
   │ read-only api commands                                                 │   ├─ /grafana*   -> grafana:3000        │
   ▼                                                                        │   └─ homer.<dom> -> homer-app:80        │
 monitoring-agent (systemd)                    HTTPS POST                   │                                         │
   reader -> normalizer -> priority queue ── /api/v1/ingest/events ───────► │ ingestion ──PubAck──┐                   │
   + host metrics (procfs/sysfs, 15 s)        (gzip, bearer token)          └─────────────────────┼───────────────────┘
   + agent_status, gap                                                         network: backend   ▼ (internal)
                                                                               nats (JetStream, stream MONITORING_EVENTS)
                                                                                      │
                                                                                      ▼
                                                                               processor ──► postgres (monitoring)
                                                                                              raw_events, legs, calls,
                                                                                              kpi_slots, node_samples, ...
 NIC (SIP ports of all sofia profiles)                                                         ▲            ▲
   │ AF_PACKET + BPF                                                                           │            │ Top-N
   ▼                                                    HEP/TLS :9063                          │            │ sip_sources
 heplify 2.1.2 (systemd, CAP_NET_RAW) ──────────────────────────────────────────► sip-kpi ─────┘────────────┘
   │                                                    HEP/TLS :9061             (backend)
   └────────────────────────────────────────────────────────────────────────────► heplify-server ──► homer-db (HOMER)
                                                                                  (network: homer)      ▲    ▲
                                                                                                        │    │ hourly
                                                                                               homer-app     homer-pruner
                                                                                         network: metrics (internal)
                                                                               prometheus ◄── scrapes ingestion, processor,
                                                                                 │            sip-kpi, homer-pruner,
                                                                                 ▼            heplify-server, exporters
                                                                               alertmanager        grafana (Prometheus +
                                                                                                    PostgreSQL datasources)
```

## Components

### On the PBX host (native, no Docker)

- **monitoring-agent** (`cmd/monitoring-agent`, `internal/agent`, systemd unit
  `deployments/agent/monitoring-agent.service`).
  - Opens its own ESL connection to `esl.addr` (default `127.0.0.1:8021`).
  - Subscribes by name to `CHANNEL_CREATE`, `CHANNEL_OUTGOING`,
    `CHANNEL_PROGRESS`, `CHANNEL_PROGRESS_MEDIA`, `CHANNEL_ANSWER`,
    `CHANNEL_BRIDGE`, `CHANNEL_UNBRIDGE`, `CHANNEL_HANGUP`,
    `CHANNEL_HANGUP_COMPLETE` and `HEARTBEAT`, plus `CUSTOM
    sofia::gateway_state`. It never subscribes to `ALL`.
  - A reader goroutine hands raw events to a bounded channel
    (`esl.reader_buffer`, default 16384). Drops are counted.
  - The normalizer builds the envelope ([event-schema.md](event-schema.md)).
  - The queue is bounded by count and bytes (`queue.max_events` 200000,
    `queue.max_bytes` 256 MiB in the example). It is priority-aware: progress
    and bridge events are dropped first, `CHANNEL_HANGUP_COMPLETE` last. Every
    drop goes into a `gap` event.
  - The sender sends gzip batches (default 500 events or 1 s) with 4 in
    flight, a 5 s timeout and bounded retries with jitter. A retry keeps the
    same event ids. Delivery is at-least-once.
  - Every `commands.interval` (15 s) the agent polls only the allowlisted
    read-only commands (`internal/esl/allowlist.go`).
  - Every `host.interval` (15 s) it reads host metrics from procfs and sysfs.
  - It scrapes heplify's local metrics (`heplify.stats_url`) to read the HEP
    send drops.
  - Local health endpoint: `127.0.0.1:9781` only.
- **heplify 2.1.2** (`deployments/heplify`). It does passive AF_PACKET capture
  with a rendered BPF on the SIP ports of all sofia profiles, and sends HEPv3
  over TLS to two destinations: heplify-server `:9061` and sip-kpi `:9063`.
  The unit grants `CAP_NET_RAW` only and sets `CPUQuota=50%` and
  `MemoryMax=512M`. See [hep-homer.md](hep-homer.md).

### On the monitoring server (`deployments/server/docker-compose.yml`)

| Service | Image | Role | Networks |
|---|---|---|---|
| caddy | `caddy:2.10.2-alpine` | TLS termination (ACME or `internal`), security headers, routes `/api/*`, `/grafana*`, `homer.<domain>`; 8 MB limit on `/api/v1/ingest/*` | edge |
| ingestion | `monitoring/server` (`cmd/ingestion`) | per-agent hashed bearer tokens; size limits (8 MiB compressed, 64 MiB decoded, 5000 events per batch); per-agent rate limit (default 20000 events/s); per-event validation; batch_id replay window (30 min); answers only after JetStream PubAck; read API `GET /api/v1/calls`, `GET /api/v1/calls/{call_id}`, `POST`/`GET /api/v1/test-runs` | edge, backend, metrics |
| nats | `nats:2.11.8-alpine` | own JetStream; stream `MONITORING_EVENTS`, subjects `mon.events.{lifecycle,system,health,gap}`, file storage, defaults 20 GiB / 48 h, duplicate window 30 min, replicas 1 (`JS_*` env vars) | backend, metrics |
| processor | `monitoring/server` (`cmd/processor`) | runs migrations; consumes JetStream; dedups on the `raw_events` primary key; merges legs; finalizes calls; computes KPI slots (5 min base, roll-ups 15 min / 1 h / 1 day); Prometheus metrics; retention every 10 min | backend, metrics |
| postgres | `postgres:17.6-alpine` | monitoring database (`monitoring`); roles `grafana_ro` (read-only) and `mon_api` | backend, metrics |
| heplify-server | `ghcr.io/sipcapture/heplify-server:1.60.11` | HEP/TLS listener `:9061` (published); UDP bound to container loopback; `DiscardMethod`; hourly SIP partitions | homer, hep, metrics |
| homer-db | `postgres:17.6-alpine` | separate HOMER database (`homer_config`, `homer_data`) | homer, metrics |
| homer-app | `ghcr.io/sipcapture/homer-app:1.5.28` | HOMER UI/API at `https://homer.<domain>` | edge, homer, metrics |
| homer-pruner | `monitoring/server` (`cmd/homer-pruner`) | drops HOMER hourly partitions older than `HOMER_RETENTION` (default 72 h) | homer, metrics |
| sip-kpi | `monitoring/server` (`cmd/sip-kpi`) | HEP/TLS listener `:9063` (published); SIP transaction metrics; writes Top-N `sip_sources` | backend, hep, metrics |
| prometheus | `prom/prometheus:v3.5.0` | scrapes every 15 s; retention `${PROMETHEUS_RETENTION:-90d}`; recording and alert rules | metrics |
| alertmanager | `prom/alertmanager:v0.28.1` | e-mail / webhook | metrics, edge |
| grafana | `grafana/grafana:12.1.1` | 14 provisioned dashboards; PostgreSQL via `grafana_ro`; served under `/grafana/` | edge, metrics, backend |
| postgres-exporter, homer-db-exporter | `prometheuscommunity/postgres-exporter:v0.17.1` | database metrics | backend/homer, metrics |
| nats-exporter | `natsio/prometheus-nats-exporter:0.17.3` | JetStream metrics | metrics |

Networks:

- `edge` (Caddy, UIs) and `hep` (heplify-server and sip-kpi only) are the non-internal networks. `hep` exists because Docker never publishes the host ports of a container that has only internal networks; `deployments/server/compose_test.go` enforces it.
- `backend`, `homer` and `metrics` are declared `internal: true`.

Published host ports:

- `443` and `80`: Caddy.
- `9061/tcp`: HEP/TLS to heplify-server.
- `9063/tcp`: HEP/TLS to sip-kpi.

NATS, both PostgreSQL instances, Prometheus and Alertmanager are not
published. Secrets are files under `deployments/server/secrets/`, mounted as
compose secrets.

## Data flow

### L1: call events

1. FreeSWITCH emits an event. The agent's reader parses it and hands it to the
   normalizer, which applies the identity rules and the whitelist (see
   [event-schema.md](event-schema.md)). Then the event goes into the priority
   queue.
2. The sender POSTs a gzip JSON `Batch` to `https://<domain>/api/v1/ingest/events`
   with `Authorization: Bearer <token>`. Caddy proxies the request to
   `ingestion:8080`.
3. Ingestion checks the token against the SHA-256 hashes in
   `ingest_tokens.yaml`. The token must belong to the batch `node_id`. The
   file is re-read every 10 s, so you can revoke a token without a restart.
   Ingestion then validates each event and publishes each valid event to
   `mon.events.<kind>` with `Nats-Msg-Id = event_id`, so JetStream dedups
   within its duplicate window.
4. Ingestion replies after the PubAcks:
   - `200`: all events accepted or duplicates.
   - `207`: partial.
   - `200` with status `rejected`: nothing valid. Retrying would not help.
   - `503` (`unavailable`): JetStream is unavailable. The agent retries.
5. The processor fetches from the durable consumer `processor`:
   - It stages raw events and inserts them into `raw_events`. The primary key
     `(event_id, occurred_at)` is the dedup gate, so replays never change
     legs, calls or slots.
   - It merges lifecycle events into `legs`.
   - After a settle time (default 5 s after the last leg event) it builds the
     `calls` row (`internal/kpi.BuildCall`).
   - It recomputes the affected `kpi_slots`.
   - It updates the Prometheus counters, histograms and gauges.
   - System events go to `node_samples`, `gateway_states`,
     `gateway_state_changes` and `agent_status`.
6. Prometheus scrapes the processor (`:9102`). Grafana reads Prometheus and
   PostgreSQL.

### L2: SIP

1. heplify captures SIP on the configured ports and sends HEP over TLS to both
   heplify-server (`:9061`) and sip-kpi (`:9063`). heplify-server cannot
   forward HEP (VERIFICATION, wrong claim 7), so the second copy must come from
   heplify.
2. heplify-server drops the methods in `DiscardMethod` before metrics and
   storage. It stores the rest in hourly partitions of `homer_data`.
   homer-pruner drops partitions older than 72 h.
3. sip-kpi parses headers only and counts every message, including the
   discarded methods. It exposes Prometheus metrics on `:9103` and writes Top-N
   sources to `sip_sources` in the monitoring database.
4. The Grafana call search and call detail dashboards, and the read API, build
   HOMER deep links from `calls.sip_call_ids`.

### L3: host

The agent sends `host_metrics` (from procfs and sysfs), `fs_status` (parsed
read-only command output) and `agent_status` as normal events in the same
batches. The processor turns them into `host_*`, `freeswitch_*` and
`monitoring_agent_*` gauges labelled by `node_id`. Prometheus never scrapes
the PBX host.

## Independence from the PBX

- The monitoring server has its own NATS, PostgreSQL, HOMER PostgreSQL,
  Prometheus and Grafana (`nats.conf`: "never the PBX's NATS"). It does not
  connect to any PBX service (API, realtime, billing, CDR pipeline, NATS,
  Redis or PostgreSQL).
- On the PBX host the agent makes exactly one ESL connection and reads from it.
  The only commands it can send are the read-only allowlist. It does not use
  the docker socket. It needs outbound HTTPS and read access to `/proc` and
  `/sys`.
- heplify captures passively and does not use promiscuous mode
  (`promisc: false`, no `CAP_NET_ADMIN`).
- Anything that needs a PBX-side change (RTCP, for example) is not implemented
  in this repository. The KPIs that depend on it stay null.
- `scripts/check-pbx-untouched.sh check` compares the PBX repository with the
  baseline recorded at the start.

## Measured capacity (from docs/PROGRESS.md)

All runs were on one 16-core host with loopback networking, synthetic events
and a mock ESL. No real FreeSWITCH load was used.

- **A4 sustained**: 240000 events in 60 s (4000 events/s offered); everything
  persisted after 1m0.996s; 0 drops, 0 retries.
- **A4 outage**: 60 s of server outage at 2000 events/s. Queue peak 117500
  events (104 MiB). Recovered in 22.599 s. No drops.
- **A2 overflow**: 1,500 calls against a server that was down. HANGUP_COMPLETE
  was dropped only after all lower classes were evicted. 18200 gap events were
  delivered. 0 gap records were dropped.

Live ESL per-call volume (VERIFICATION, wrong claim 4): about 11 lifecycle
events per bridged call without ringing, up to about 15 with
progress/early media. HANGUP_COMPLETE averages 10.6 KB raw. The whitelist
reduces this to about 1 KB per forwarded event.
