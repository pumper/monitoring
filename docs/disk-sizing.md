# Disk sizing

This guide sizes the two PostgreSQL instances of the monitoring server:

- **homer-db**: raw SIP from heplify-server.
- **postgres**: the monitoring database written by the processor and sip-kpi.

Only the HOMER bytes-per-message figure was **measured**
([research-homer.md](research-homer.md) §5). Messages per call, events per
call in production, and the monitoring database's bytes per row are
**assumptions or estimates**. Replace them with your own measurements (see
"Measuring" at the end). No production traffic was available for this project
(runbooks R1-R5 were not run).

## 1. HOMER (homer-db)

### Formula

```
HOMER bytes ≈ stored_msgs_per_s × bytes_per_stored_msg × retention_hours × 3600 × overhead_factor
stored_msgs_per_s = CPS × stored_SIP_messages_per_call   (after the discard policy)
```

- **bytes_per_stored_msg** was measured in a lab: heplify-server 1.60.11 on
  PostgreSQL 11, `hep_proto_1_call`, heap + TOAST + all 13 indexes, after
  `VACUUM ANALYZE`.

  | average SIP payload | stored bytes per message |
  |---|---|
  | 729 B | **2,222 B** |
  | 1,108 B | **2,554 B** |

  Rule of thumb: **stored ≈ raw SIP bytes + ~1.45 KB**. Use your own average
  SIP size if you know it. INVITE and 200 OK with SDP are larger than ACK and
  BYE.
- **retention_hours**: 72 by default. homer-pruner runs every 10 min and drops
  an hourly partition only after its upper bound is older than the retention.
  So up to about 1 h 10 min more than the retention is on disk.
- **overhead_factor**: the lab figure already includes indexes. It does not
  include table bloat, free space, WAL (`max_wal_size=4GB` on homer-db) or
  growth of index values with real, more varied headers (research §5: "may
  index slightly larger"). This guide uses **1.25** as an **assumed** margin.
  It is not measured.
- Empty hourly partitions cost about 112 KB each (measured), which is
  negligible: 72 × 3 tables ≈ 25 MB.
- With the default discard list, REGISTER (registration table) and OPTIONS,
  SUBSCRIBE and NOTIFY are not stored. The `registration` and `default` tables
  then hold only low-volume methods such as MESSAGE and PUBLISH. They are left
  out of the examples.

### Messages per call (ASSUMPTION; replace with your measured number)

Assumption for a bridged trunk-to-trunk call through FreeSWITCH:

- FreeSWITCH is a B2BUA, so the capture on the PBX host sees **two** SIP
  dialogs: the inbound leg and the outbound leg.
- Each dialog of an answered call, after the discard, carries INVITE, 100
  Trying, 18x, 200 OK, ACK, BYE, 200 OK = **7 messages**.
- So **N = 14 stored messages per bridged call**.

Caveats:

- Retransmissions, extra 18x responses, re-INVITEs, UPDATE/PRACK, CANCEL+487
  and REFER add messages.
- Failed calls have fewer messages.
- Bypassed calls have the same signaling.

This matches the brief's own estimate of about 14 SIP messages per call. The
estimate was **not verifiable**: no packet capture was possible on the dev
host (VERIFICATION F6, V7(d)). The lab measurement used 7-message,
single-dialog calls.

Each stored message per call costs, at 100 CPS, 72 h and 2,222 B:
100 × 3600 × 72 × 2,222 B ≈ **57.6 GB** before the overhead factor.

### Worked examples (72 h, N = 14 assumed, sustained rate)

| | 100 CPS | 200 CPS |
|---|---|---|
| stored msgs/s (CPS × 14) | 1,400 | 2,800 |
| rows in 72 h (× 259,200 s) | 362.9 M | 725.8 M |
| at 2,222 B/msg (729 B SIP) | 806 GB | 1,613 GB |
| at 2,554 B/msg (1,108 B SIP) | 927 GB | 1,854 GB |
| **× 1.25 assumed overhead** | **≈ 1.0 – 1.16 TB** | **≈ 2.0 – 2.3 TB** |

(GB = 10⁹ bytes.)

These figures assume the rate is **sustained for the whole 72 h**. For a real
daily profile, use the average CPS over the retention window, not the busy
hour. Size for the peak only if peaks can last for days. If your measured N is
different, scale the result linearly: N = 7 halves it, and N = 20 multiplies
it by 1.43.

### Changing the inputs

- Retention: set `HOMER_RETENTION_HOURS` in `deployments/server/.env`. Disk
  scales linearly with it. Also check `HEPLIFYSERVER_DBDROPDAYS`. See
  [discard-policy.md](discard-policy.md#how-to-change-the-retention).
- Discard list: set `HOMER_DISCARD_METHODS`. Removing a method from the list
  adds its volume to HOMER. Phone REGISTER, SUBSCRIBE and NOTIFY volume
  depends on the number of phones, the registration expiry and BLF watchers.
  VERIFICATION V7(d) gives these estimates: REGISTER ≈ 2N/expires refreshes,
  each about 4 messages with a 401 challenge; NOTIFY volume is about state
  changes × watchers. Measure with sip-kpi before you change the list
  ([discard-policy.md](discard-policy.md#how-to-change-the-discard-list)).

## 2. Monitoring database (postgres)

### Tables and retention defaults

Defaults come from `internal/server/db/migrate.go` (`DefaultRetention`).

| Table | Rows | Retention default | How it is enforced | Env override (processor) |
|---|---|---|---|---|
| `raw_events` | one per accepted event (envelope as JSONB) | **72 h** | daily partitions; a partition is dropped when its whole day is older than the retention, so up to **96 h** can be on disk | `RETENTION_RAW_EVENTS` (compose: `72h`) |
| `legs` | one per FreeSWITCH channel | **90 days** | daily partitions (up to about 91 days on disk) | `RETENTION_LEGS` (compose: `2160h`) |
| `calls` | one per call | 90 days (same as legs) | daily partitions | `RETENTION_LEGS` |
| `kpi_slots` 5 min and 15 min | per slot × key combination | **13 months** (396 days) | `DELETE` | `RETENTION_SLOTS_5M` |
| `kpi_slots` 1 h | | **25 months** (762 days) | `DELETE` | none (code default) |
| `kpi_slots` 1 day | | **5 years** (5 × 366 days) | `DELETE` | none |
| `sip_sources` (Top-N) | ≤ `top_n` (20) per category per node per 1 min window | **7 days** | `DELETE` | none |
| `node_samples`, `agent_status` | heartbeat (20 s), host and fs_status (15 s), agent_status (at most one per batch) | **30 days** | `DELETE` | none |
| `gateway_state_changes` | per change | as legs (90 days) | `DELETE` | (follows `RETENTION_LEGS`) |

The processor runs retention every 10 minutes. It creates partitions 3 days
ahead.

### Formula

```
raw_events bytes ≈ events_per_s × bytes_per_raw_event × (retention_h + 24) × 3600
legs bytes       ≈ CPS_avg × legs_per_call × bytes_per_leg  × (retention_days + 1) × 86400
calls bytes      ≈ CPS_avg ×                 bytes_per_call × (retention_days + 1) × 86400
events_per_s     ≈ CPS × lifecycle_events_per_call  (+ a few system events per node, negligible)
```

Inputs:

- **lifecycle_events_per_call** (measured on the live dev FreeSWITCH,
  VERIFICATION, wrong claim 4): about 11 per bridged call without ringing, and
  up to about 15 with progress/early media.
- **legs_per_call**: 2 for a bridged call. Forked or failover calls have more.
- **bytes_per_raw_event**: **not measured.** VERIFICATION says the whitelist
  reduces an event to "about 1 KB per forwarded event". The PostgreSQL row adds
  JSONB storage, tuple overhead and three indexes (PK, `leg_id`, `call_id`).
  This guide uses **1.5 KB per row as an estimate**.
- **bytes_per_leg / bytes_per_call**: **not measured.** A leg row holds about
  40 summary columns plus the `rtp` JSONB (up to about 50 numeric keys for
  relayed calls) and 5 indexes. A call row holds about 50 columns plus the
  `media` JSONB and 7 indexes. This guide uses **1 KB per leg and 1.5 KB per
  call as estimates**.

### Worked examples (ESTIMATES; sustained rate, default retention)

| | 100 CPS | 200 CPS |
|---|---|---|
| events/s (11–15 per call) | 1,100 – 1,500 | 2,200 – 3,000 |
| `raw_events` rows on disk (96 h worst case) | 380 – 518 M | 760 – 1,037 M |
| `raw_events` at 1.5 KB/row (estimate) | **≈ 570 – 780 GB** | **≈ 1.1 – 1.6 TB** |
| `legs` rows (2/call, 91 days) | 1.57 G | 3.15 G |
| `legs` at 1 KB/row (estimate) | **≈ 1.6 TB** | **≈ 3.1 TB** |
| `calls` rows (91 days) | 786 M | 1.57 G |
| `calls` at 1.5 KB/row (estimate) | **≈ 1.2 TB** | **≈ 2.4 TB** |

Notes:

- The legs and calls figures assume the CPS is sustained **24/7 for 90
  days**, which is an extreme upper bound. Use the 24-hour average CPS: a
  PBX whose daily average is 20 % of its peak needs about 20 % of these
  figures.
- `kpi_slots` is small in comparison. Rows per base slot equal the number of
  distinct key tuples. Each call touches up to 16 tuples ({value, `*`} for
  in-gateway, out-gateway, call type and destination group) per node and
  traffic class. Rows per day ≈ 288 × distinct tuples, plus roll-ups.
  Cardinality is bounded by `trunks.max_gateways` (200) and
  `destination_groups.max_groups` (50). Measure it rather than estimate it.
- `node_samples`: about 3 rows per minute per node for heartbeat (every 20 s)
  plus 4 per minute each for `host` and `fs_status` (every 15 s). That is
  small.

### Bounded buffers (fixed caps, not retention)

- NATS JetStream stream `MONITORING_EVENTS`: `JS_MAX_BYTES_GB` (default 20
  GiB) and `JS_MAX_AGE` (default 48 h). `nats.conf` caps the file store at
  `max_file_store: 30GB`.
- Prometheus TSDB: `PROMETHEUS_RETENTION` (default `90d`). Its size depends on
  series cardinality and was not measured.

### Changing the monitoring retention

Edit the `processor` environment in `deployments/server/docker-compose.yml`
(`RETENTION_RAW_EVENTS`, `RETENTION_LEGS`, `RETENTION_SLOTS_5M`; Go duration
syntax, e.g. `48h`, `720h`). Then run:

```bash
cd deployments/server
docker compose up -d processor
```

The other retentions (hourly and daily slots, `sip_sources`, `node_samples`,
`agent_status`) are code defaults in `DefaultRetention` and have no env
override. Reducing `RETENTION_RAW_EVENTS` is the cheapest lever: `raw_events`
is only needed for reprocessing and dedup, and the late window is 10 min.

## 3. Measuring (replace the assumptions)

The queries below are standard PostgreSQL catalog queries. They were **not
run** against a production database.

Stored SIP messages per call in HOMER (compare with CPS over the same hour):

```sql
-- homer-db, database homer_data
SELECT count(*) / 3600.0 AS stored_msgs_per_s
FROM hep_proto_1_call WHERE create_date > now() - interval '1 hour';
```

Actual bytes per row of the partitioned tables:

```sql
-- homer_data: parent LIKE 'hep_proto_%'; monitoring: parent IN ('raw_events','legs','calls')
SELECT p.relname AS parent,
       sum(c.reltuples)::bigint AS rows,
       pg_size_pretty(sum(pg_total_relation_size(c.oid))) AS size,
       (sum(pg_total_relation_size(c.oid)) / nullif(sum(c.reltuples), 0))::int AS bytes_per_row
FROM pg_inherits i
JOIN pg_class c ON c.oid = i.inhrelid
JOIN pg_class p ON p.oid = i.inhparent
WHERE p.relname IN ('raw_events', 'legs', 'calls')
GROUP BY p.relname;
```

(`reltuples` is maintained by `ANALYZE` and autovacuum.)

Lifecycle events per call (monitoring database, last hour):

```sql
SELECT count(*)::numeric / nullif(count(DISTINCT call_id), 0) AS events_per_call
FROM raw_events WHERE occurred_at > now() - interval '1 hour' AND call_id IS NOT NULL;
```

The `postgres-exporter` and `homer-db-exporter` services export database
metrics to Prometheus (jobs `postgres-monitoring` and `postgres-homer`).
