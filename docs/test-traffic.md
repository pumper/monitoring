# Test traffic, test runs and capacity curves

**This project generates no traffic.** Test calls are supplied by the owner
from outside this project, for example through the PBX's gateway relay feature.
This project only tags, classifies and measures them.

## 1. How test traffic is tagged

The agent's normalizer sets `test_traffic=true` on an event when any channel
variable listed in `test_traffic_vars` (agent config, default `[relay_call]`)
has a truthy value. It reads `variable_<name>` from the ESL event and accepts
`true`, `yes`, `on`, `1`, `enabled`, `active`, `allow` (case-insensitive)
(`internal/normalize/normalize.go`). The PBX's relay feature exports
`relay_call=true` (VERIFICATION.md F4).

To use other markers, list them in `/etc/monitoring-agent/agent.yaml`:

```yaml
test_traffic_vars: [relay_call, my_test_flag]
```

A call is test traffic when any of its legs is tagged.

## 2. How it is treated

Every finalized call gets a `traffic_class` (`internal/kpi/aggregate.go`):

| Class | When | Used for |
|---|---|---|
| `production` | not tagged | production KPIs, Prometheus recording rules, alerts |
| `test_run` | tagged **and** the call start lies inside a registered test run (`start <= call start < end`) | that run's KPIs and capacity report |
| `test_excluded` | tagged but outside every registered run | kept, never mixed into production KPIs |

Recording rules and quality alerts select `traffic_class="production"` only.
Dashboards with a `traffic` variable (Traffic, Quality, Signaling delays,
Response codes, Media quality) let you choose the class. The read API excludes
`test_excluded` unless `include_test=true` is passed.

Registering a run after the traffic already happened is supported: the API
queues a re-classification of calls already finalized in that window and the
processor re-finalizes them.

## 3. Registering a run

`POST /api/v1/test-runs` (token scope `test_runs`, see [tls-auth.md](tls-auth.md)).
Body fields (`internal/server/api/api.go`, unknown fields are rejected):

| Field | Type | Required | Meaning |
|---|---|---|---|
| `label` | string (1-200 chars) | yes | run name |
| `start`, `end` | RFC 3339 | yes | `end` after `start`, at most 7 days |
| `planned_cps` | number, or array `[{"from": "<RFC3339>", "cps": n}, ...]` | no | owner's planned offered CPS (constant or step profile) |
| `planned_aht_s` | number | no | owner's planned AHT in seconds |
| `planned_erlang` | number | no | owner's planned offered Erlang; if omitted and `planned_cps` is a constant and `planned_aht_s` is given, it is computed as CPS x AHT |
| `notes` | string | no | free text |

```bash
curl -sS -X POST https://<MONITORING_DOMAIN>/api/v1/test-runs \
  -H "Authorization: Bearer $API_TOKEN" -H 'Content-Type: application/json' \
  -d '{"label":"step 10-40 CPS","start":"2026-12-11T10:00:00Z","end":"2026-12-11T10:40:00Z",
       "planned_cps":[{"from":"2026-12-11T10:00:00Z","cps":10},{"from":"2026-12-11T10:10:00Z","cps":20},
                      {"from":"2026-12-11T10:20:00Z","cps":30},{"from":"2026-12-11T10:30:00Z","cps":40}],
       "planned_aht_s":60,"notes":"via gateway relay"}'
```

Response `201` with `id`, `planned_erlang` and the note "offered values are
the owner's planned values, not measurements". The run also becomes a Grafana
annotation (tags `test_run`, `run:<id>`). List runs with
`GET /api/v1/test-runs` (scope `read`).

**Planned values are never measured.** Offered CPS, AHT and Erlang of a run
are what the owner intended to send; they are stored and shown labelled
"planned". Everything else (carried CPS, blocking, ASR, delays, loss, MOS, CPU)
is measured from the run's `test_run` traffic.

Tips: align step boundaries to the 5-minute slot grid (UTC), keep each step at
least one full slot long, and make sure the owner's traffic carries the tag.

## 4. Capacity report

```bash
monitoring-report capacity --run <id> [--format text|json|csv|svg] [--out file]
                           [--slot 300] [--node <node_id>] [--thresholds file.yaml]
```

Database: `MONITORING_DSN` or `MONITORING_DSN_FILE` (read-only role
recommended). `--slot` accepts 300, 900 or 3600; without `--node` all nodes are
summed. Thresholds: [config-reference.md](config-reference.md) section 5.

The binary is in the server image and in `bin/` after `make build`. The
database is not published outside the compose network; one way to run it is a
one-off container of the processor service, which already has the
`monitoring_dsn` secret (not verified in this repository):

```bash
cd deployments/server
docker compose run --rm -e MONITORING_DSN_FILE=/run/secrets/monitoring_dsn processor \
  monitoring-report capacity --run <id> --format text
```

What it does (`internal/report/capacity.go`):

- one point per slot of the run (traffic class `test_run`, totals rows);
- points are ordered by **planned offered CPS** when every point has one,
  otherwise by carried CPS in (the report says which);
- per point: planned CPS / Erlang, carried CPS in/out (and per-second peak),
  concurrent (bridged Erlang), blocking, ABR, ASR, NER, D_Create and SRD P95/P99,
  4xx / 5xx / 408 shares, failure share (ISA), RTP loss, MOS P05, host CPU and
  memory, max FreeSWITCH sessions;
- the **knee** = first point by load that violates a threshold (carried below
  `follow_ratio` x planned, blocking, failures absolute or rising, P99 jump vs
  baseline, ASR drop, loss, MOS);
- **signaling capacity** (max carried CPS before the first signaling
  violation) and **media capacity** (max concurrent bridged calls before the
  first media violation) are reported separately;
- not available per slot in Phase 1: jitter (`jitter_ms` null) and
  retransmission rate (`retransmission_pct` null; see the "PBX SIP
  transactions" dashboard for retransmissions from sip-kpi).

## 5. Capacity dashboard

Grafana **PBX Capacity (test runs)**: method text, the "Test runs" table, and
"Carried vs time in run" (variable `run`: carried CPS out, CPS in, carried
Erlang, blocking %, ASR % per 5-minute slot). Use the `traffic` variable
`test_run` on Traffic, Quality, Signaling delays, Response codes and Media
quality for the other curves during the run. Run windows appear as annotations.

## 6. Reading CPS-versus-Erlang pairs

Offered load in Erlang = arrival rate x holding time (Little's law).
Two runs with the same Erlang but different CPS stress different limits:

| Run | Planned CPS | Planned AHT | Planned Erlang | What it stresses |
|---|---|---|---|---|
| A | 100 | 10 s | 1000 | signaling: call setup rate, `sessions-per-second`, D_Create/SRD, SIP transactions |
| B | 10 | 100 s | 1000 | concurrency and media: concurrent sessions vs `max-sessions`, RTP relay, loss and MOS |

How to compare them:

- If A degrades (carried CPS stops following planned CPS, D_Create/SRD P99 jump,
  503/timeouts rise, `PBXRejects503`) while B at the same Erlang is clean, the
  limit is **signaling capacity** (CPS).
- If B degrades (RTP loss up, MOS P05 down, sessions headroom low) while A is
  clean, the limit is **media / concurrency capacity**.
- The report's signaling capacity comes mainly from CPS-heavy runs, media
  capacity from Erlang-heavy runs; report them separately.
- Check "Little's law check: concurrent vs CPS x AHT" on the Traffic dashboard:
  measured concurrency should approach planned CPS x AHT once the run has lasted
  longer than one AHT. A short CPS-heavy step (10 s AHT) reaches steady state
  quickly; a 100 s AHT step needs several minutes before its slots are
  representative - make steps long enough (several slots) for B-type runs.
- Measured carried values (not the planned ones) are what count as results.
