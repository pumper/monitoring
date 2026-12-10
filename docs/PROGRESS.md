# Progress and gate results

Each milestone ends with a gate. Results below are copied from commands that
were actually executed; nothing is reported as passed without having run.

## Phase 0 - baseline (2026-12-10)

- Go 1.26.4, Docker 29.9.1, Compose v5.6.0, Debian 13, kernel 6.12.111.
- Available: docker, docker compose, go, promtool (via `prom/prometheus:v3.5.0` image), live dev FreeSWITCH 1.11.4 (read-only ESL).
- Not available: native promtool/golangci-lint (run through docker / `go run`), tcpreplay, sipp, root/sudo (no host packet capture), a dedicated FreeSWITCH test instance with owner-provided load (needed for R1-R5).
- `PBX_REPO_DIR=/home/mohsen/hosted-pbx-saas scripts/check-pbx-untouched.sh baseline` → HEAD `f1f53b6846a078cc78ad467525c855de2e552ca0`, status with 4 deleted + 5 untracked `.MD` files (pre-existing, owner's working tree).

## M0 - verification, fixtures, skeleton

Gate: `docs/VERIFICATION.md` exists and every V item (V1-V9) and F item (F1-F8) has a verdict.

Result (executed 2026-12-10):
```
$ grep '^### V' docs/VERIFICATION.md   -> 9 headings V1..V9, each with a verdict
$ grep -c '^| F[1-8] ' docs/VERIFICATION.md   -> 8
$ gofmt -l . ; go vet ./... ; go build ./...   -> clean
```
Gate: **PASSED**. Core assumptions were corrected (see "Wrong or imprecise claims") but none makes the design unsafe or impossible: the second HEP destination comes from heplify (not heplify-server), 72 h retention needs an hourly pruning job, discarded methods are counted by sip-kpi. No license problem (AGPL components used unmodified over the network). No STOP condition.

## M1 - agent

Built: `internal/esl` (purpose-built ESL client with read deadlines and a
read-only command allowlist), `internal/normalize` (envelope, deterministic
event_id, identity rules, whitelist, size cap, test_traffic), `internal/agent/queue`
(byte+count bounded priority queue, gap records that are never dropped),
`internal/agent/sender` (gzip batches, in-flight limit, retry with jittered
backoff, same ids on retry), `internal/agent/hostmetrics` (procfs/sysfs),
`internal/agent/fsstatus` (status / sofia xmlstatus parsers),
`internal/agent` (wiring, agent_status, fs_status, heplify drop probe,
127.0.0.1 health endpoint), systemd unit, install/uninstall/package scripts.

Gate (executed 2026-12-10):
```
$ gofmt -l .                       -> (empty)
$ go vet ./...                     -> ok
$ go build ./...                   -> ok
$ go test -race -count=1 ./...     -> ok for all 9 packages with tests
$ systemd-analyze verify deployments/agent/monitoring-agent.service -> only "binary not installed"
```
A2 (queue overflow on mock ESL, server down, 1,500 synthetic calls = 25.3 MB of ESL frames written in 0.67 s):
```
queue max 2000 events; reader drops 0;
drops CHANNEL_PROGRESS 3000, PROGRESS_MEDIA 1500, BRIDGE 1500, UNBRIDGE 1500, CREATE 3000, ANSWER 3000,
      HANGUP 3000, OUTGOING 1500, HANGUP_COMPLETE 200 (dropped last, only after all lower classes were evicted)
gap events delivered after recovery: total 18200 = sum of per-type drops; gap records dropped: 0
```
Gate: **PASSED**.

## M2 - server: ingestion, JetStream, processor, PostgreSQL

Built: `internal/server/ingest` (per-agent hashed bearer tokens, constant-time
compare, size limits, per-agent token-bucket rate limit, per-event validation,
batch_id replay window, partial-success response, ack only after JetStream
PubAck), `internal/server/bus` (own JetStream stream MONITORING_EVENTS, file
storage, size/age limits, 30 min duplicate window, configurable replicas),
`internal/server/db` (embedded checksummed append-only migrations, daily
partitions, retention jobs), `internal/server/processor` (dedup by raw_events
PK, leg merge, call finalization, slot recomputation, system events -> node
samples and Prometheus gauges), `internal/server/api`, `cmd/ingestion`,
`cmd/processor`. The KPI engine package (`internal/kpi`) landed in the same
commit because the processor depends on it; its gate is M3.

Gate (executed 2026-12-10):
```
$ go vet ./... && go build ./...                                  -> ok
$ go test -race -count=1 ./internal/...                           -> ok (11 packages)
$ MONITORING_INTEGRATION=1 go test -race -count=1 ./tests/integration/
  TestMigrationsAndPartitions (migrate twice, checksum tamper refused, 104 daily partitions, retention drops) PASS
  TestPipelineEndToEnd (agent -> HTTPS -> ingestion -> JetStream -> processor -> PostgreSQL, 50 calls) PASS
  TestDuplicatesAndPartialBatches (replayed batch, duplicate events, 3 invalid + 1 valid = 207, foreign node 403, bad token 401, processor replay no-op) PASS
  ok  github.com/pumper/monitoring/tests/integration 20.092s
```
A4 (synthesizer -> mock ESL -> real agent -> HTTPS -> ingestion -> embedded JetStream -> processor -> PostgreSQL 17.6 in docker, same host):
```
A4 sustained: 240000 events (34284 HANGUP_COMPLETE) in 1m0.001s = 4000 events/s offered;
              persisted all after 1m0.996s; agent drops 0, reader drops 0, retries 0          PASS
A4 outage:    1m0s at 2000/s: 120000 events (17142 HANGUP_COMPLETE) queued; queue peak depth 117500 (104 MiB);
              recovered in 22.599s; drops map[]; transport errors 880                          PASS
```
Caveat: everything ran on one 16-core host; the network between agent and
server was loopback. Gate: **PASSED**.

## M3 - KPI engine and call model

Built: `internal/kpi` (call model from legs, bid/seizure/answer, ABR, ASR,
SER, SEER, ISA, NER, forwarding/blocking by reason, AHT/ACT, D_Create, SRD,
PDD, answer delay, response codes by class/producer/release party, Erlang
in/out/bridged with occupancy split across slot boundaries, per-second peak
CPS, fixed-bucket mergeable histograms with P50/P95/P99, roll-ups, destination
groups, test-traffic classes, media: loss, system-added loss, E-model R/MOS),
`config/kpi.yaml`, accuracy tests `tests/accuracy`.

Gate (executed 2026-12-10): `MONITORING_INTEGRATION=1 go test -count=1 -v ./tests/accuracy/`
```
--- PASS: TestAccuracy (30.11s)          58 checks, all exact or within tolerance (full output: docs/accuracy-run.txt)
    bids 3600/3600, seizures 3343/3343, answered 1801/1801, ASR 53.8738/53.8738, ABR 50.0278/50.0278,
    SER 53.8738, NER 84.6246, every SIP code count exact, AHT 111747.6938 ms exact, ACT 200000.3 ms,
    D_Create P99 25.05 ms, SRD P50 900 ms, Erlang in/out/bridged per 5-min slot within 1 ms of occupancy per call,
    total in-occupancy 373660.7433 s exact, per-second peak CPS = 2 in every full slot, worst MOS 4.3281 (E-model, 1% loss),
    hourly roll-up = sum of 5-min slots, re-finalization of every call did not double count.
--- PASS: TestAccuracyTestTraffic (8.81s)  production 15 / test_run 5 / test_excluded 10
```
Bug found and fixed by this gate: the "call ready" query filtered legs by
event time (last 3 days), so replayed historic traffic never finalized; it now
uses arrival time (`updated_at`, new index in migration 0003). A4 was re-run
after the fix (numbers above). Gate: **PASSED**.

## M4 - SIP layer: HOMER, heplify, HEP over TLS, sip-kpi, gateway health

Built: `deployments/heplify` (heplify 2.1.2 pinned by sha256, systemd unit
with CAP_NET_RAW only, rendered BPF that excludes HEP ports, two HEP/TLS
transports: HOMER :9061 and sip-kpi :9063), `internal/sipkpi` + `cmd/sip-kpi`
(HEP3 decoder, header-only SIP parser that never keeps Authorization or
Proxy-Authorization, transactions, retransmissions, timers, OPTIONS RTT,
Top-N sources), `internal/homer` + `cmd/homer-pruner` (hourly partition
pruner for exact 72 h retention, because heplify-server only drops whole
days), the full server stack in `deployments/server` (Caddy, NATS JetStream,
PostgreSQL 17.6, heplify-server 1.60.11 with DiscardMethod = OPTIONS,
REGISTER, SUBSCRIBE, NOTIFY, homer-app 1.5.28, Prometheus, Alertmanager,
Grafana, exporters; internal networks; secrets as files), gateway health from
`sofia xmlstatus` through the agent's read-only allowlist, and Prometheus
recording/alerting rules with rule unit tests.

Note: the M2 commit already contained some in-progress M4 files (agent
command loop, gateway parsing); they are covered by this gate.

Gate (executed 2026-12-10):
```
$ go vet ./... && go build ./... && go test -race -count=1 ./...         -> ok (all packages)
$ MONITORING_INTEGRATION=1 go test -count=1 -run TestHEPFlow ./tests/integration/
  heplify 2.1.2 live capture on loopback -> HEP/TLS -> heplify-server (HOMER PostgreSQL) and sip-kpi
  HOMER stored: ACK 20, BYE 40, INVITE 80, REFER 2; OPTIONS/REGISTER/SUBSCRIBE/NOTIFY: 0 rows
  sip-kpi counted every method incl. the four discarded ones, and 20 keepalives
  heplify-server metrics count INVITE, not the discarded methods (V7(b): DiscardMethod drops before metrics)
  no "FIXTURESECRET" (Authorization header value) in HOMER rows or sip-kpi output        PASS (3 of 3 runs, again in the M5 run)
$ make promtool          -> config OK, 21 recording + 41 alerting rules OK, rule unit tests SUCCESS
$ amtool check-config    -> OK
$ make compose-config    -> OK
```
Full-stack smoke test (`docker compose -p montest -f docker-compose.yml -f docker-compose.test.yml`, CADDY_TLS=internal, all 16 services):
```
all services up/healthy; every Prometheus target up; Grafana datasources (PostgreSQL, Prometheus) healthy
via Caddy: grafana /api/health 200, homer.<domain> 200, ingest without token 401, root 404, HSTS present
homer-app login via /api/v3/auth OK
real agent (this repo, read-only ESL on the live dev FreeSWITCH) -> https://127.0.0.1:18443 (tls_server_name monitor.test):
  22 min: sent HEARTBEAT 67, fs_status 89, host_metrics 89, gateway_state 18, agent_status 127, and the
  lifecycle events of 2 real dev calls (4 CREATE, 4 ANSWER, 2 BRIDGE, 4 HANGUP_COMPLETE, ...);
  dropped {}, reader drops 0, transport errors 0, retries 0, reconnects 0
  PostgreSQL: raw_events 412, gateway_states 3, 2 calls finalized (transit, 2xx, caller masked "3622**00")
```
Bugs found and fixed by this gate: empty heplify `protocol` list sent
nothing; heplify-server ignores an empty HEPADDR (now bound to 127.0.0.1);
compose secrets unreadable by non-root containers (0644 files in a 0700
directory); homer-app under a sub-path returned 502 (moved to
`homer.<domain>`); the agent sent the IP as Host/SNI when the URL used an IP
(new `tls_server_name`).
Known residual risk: homer-app logs its database connection string at start
("CONNECT to DB ROOT STRING"), including the password; documented in
docs/known-limitations.md. Gate: **PASSED**.

## M5 - dashboards, call search and detail, test runs, capacity report

Built: 14 Grafana dashboards as code (`deployments/server/grafana/gen/build_dashboards.py`
generates `grafana/dashboards/*.json`): Overview, Traffic, Quality, Signaling
delays, Response codes, SIP transactions, Gateways, Media, Host and services,
Security, Pipeline health, Call search, Call detail (HOMER deep links, "SIP not
retained" after 72 h), Capacity. Every SQL variable is quoted with
`${var:sqlstring}`; Grafana reads with the `grafana_ro` role. The HOMER URL is
substituted at container start (Grafana does not expand env vars in dashboard
JSON). `internal/report` + `cmd/monitoring-report capacity --run <id>`
(text, CSV, JSON, SVG; configurable thresholds; knee detection; separate
signaling and media capacity; planned values labelled as planned).

Gate (executed 2026-12-10):
```
$ make promtool                                                    -> SUCCESS (rules + rule unit tests)
$ go test -count=1 ./deployments/server/grafana/                   (dashboard provisioning check)
  TestDashboardsStructure (14 uids, unique panel ids, only provisioned datasources)        PASS
  TestDashboardMetricsExist (every PromQL metric is produced by this repo or a pinned exporter;
    mutation check: renaming host_cpu_percent makes it fail)                              PASS
  TestDashboardsInSync (generator output == committed JSON)                               PASS
  TestDashboardSQLExecutes (34 SQL targets + variable queries as grafana_ro against a migrated,
    seeded DB, with benign and hostile variables `x'; DROP TABLE calls; --`; calls table intact;
    search panel returns the seeded call with a well-formed HOMER link)                    PASS
Live: Grafana 12.1.1 in the smoke stack provisioned all 14 dashboards, HOMER URL substituted,
  panel queries returned the live agent's data (node_samples for pbx-dev, freeswitch_sessions).
$ MONITORING_INTEGRATION=1 go test -count=1 -v -run TestCapacityReport ./tests/integration/
  stepped run 1/2/3/4 CPS (planned), last step degraded on purpose (only 3 CPS offered,
  25% 503, D_Create 400 ms, 4% loss), replayed through agent -> ingestion -> JetStream -> processor:
  carried CPS in 1.000 / 2.000 / 3.000 / 3.000 (exact)
  knee: point 3 - carried 3.00 < 95% of planned 4.00; 5xx/timeout 25%; D_Create P99 400 ms > 2x 20 ms;
        ASR -25 pts; RTP loss 4% > 1%
  signaling capacity 3.00 CPS, media capacity 88.2 concurrent; text/csv/json/svg outputs written  PASS
$ go test ./internal/report/   (knee, separate signaling/media limits, profile parsing, renderers,
                                unknown threshold keys refused)                                   PASS
Regression: TestAccuracy, TestAccuracyTestTraffic, TestMigrationsAndPartitions, TestHEPFlow,
  TestPipelineEndToEnd, TestDuplicatesAndPartialBatches all PASS in the same run.
```
Limits stated in the report itself: jitter is not aggregated per slot in Phase 1
(media capacity uses loss and MOS P05); retransmission rate lives in sip-kpi's
Prometheus metrics, not kpi_slots. Gate: **PASSED**.

## M6 - isolation tests A1, A3, A5; runbooks; documentation

Built: `tests/acceptance/a1_test.go`, `a3_test.go`, `a5_test.go`; pipeline
harness "blackhole" mode (TCP accepted, never answered); manual runbooks
`docs/runbooks/acceptance-R1..R5.md` (procedures, measurement commands, EMPTY
result templates) and `acceptance-automated.md`; 14 alert runbooks matching
every `runbook_url`; README and the full docs set; `.golangci.yml`;
`config/capacity-thresholds.yaml`.

Gate (executed 2026-12-10):
```
A1 (MONITORING_INTEGRATION=1 go test -run TestA1 ./tests/acceptance/)                         PASS (73.7s)
  503 for 10s, 5000 events (714 HANGUP_COMPLETE): queue 2500, errors 142, retries 109, drops none
  blackhole for 12s, 6000 events (856 HANGUP_COMPLETE): queue 8500; after recovery all 11000 persisted
  503 for 40s at 1000/s into a 20,000-event / 16 MiB queue: depth 15420, bytes 16610401 (<= limits),
    dropped 22080 (PROGRESS 5664, BRIDGE/UNBRIDGE/PROGRESS_MEDIA 2831-2832 each, ...; HANGUP_COMPLETE 0),
    reader drops 0, feeder never slowed, heap growth 5.3 MiB;
    recovery: persisted 17920 + dropped 22080 = emitted 40000, gap records total 22080 (= drops)
A3 (real compose stack, project montest; agent in-process on mock ESL at ~440 events/s)       PASS (354.7s)
  stopped 20s each, then started: nats, postgres, homer-db, grafana, homer-app, heplify-server,
  prometheus, processor, ingestion. Every phase: agent connected, reader drops 0, drops 0;
  service healthy 0.2-15.6s after start; all emitted events persisted 0.3-1.7s after that
  (119392 events in total); 8972 of 9184 calls finalized at the end (the rest inside the settle window);
  agent never restarted; no manual repair.
A5 (go test -run TestA5 ./tests/acceptance/, PBX_REPO_DIR set)                                PASS
  go.mod/dep graph: no PBX module, no replace; 141 files scanned, no reference to PBX services,
  networks, volumes or databases; ESL allowlist refuses reloadxml/originate/uuid_kill/fsctl/bgapi/...
  scripts/check-pbx-untouched.sh check:
  OK: PBX repository unchanged (/home/mohsen/hosted-pbx-saas, HEAD f1f53b6846a078cc78ad467525c855de2e552ca0)
make fmt vet build lint                -> clean; golangci-lint v2.6.2: 0 issues
go test -race -count=1 ./...           -> ok (all packages)
make promtool                          -> SUCCESS; make compose-config -> OK
grafana provisioning check, capacity report test, accuracy, HEP flow -> PASS (M5 run, re-run after the M6 fixes)
```
Bugs found and fixed by this gate:
- the agent counted an HTTP 200 without a valid ingest response as delivered
  (a misbehaving proxy could silently lose a batch); it now retries with the
  same batch_id (unit test `TestEmpty200IsRetried`);
- `heplify.stats_url` "must be local" was a prefix check (`127.0.0.1.evil.example`
  passed); now an exact loopback host;
- A2 heap check measured garbage, not retained memory (failed ~1 in 4 runs);
- `media.mos_threshold`, `cause_to_sip` defaults, the `capacity_knee` section and
  the HOMER retention in Grafana were inconsistent between config and code
  (found while writing the docs); all aligned, with tests where possible.

Flake found and fixed: `TestAgentEndToEndWithMockESL` failed once in the full
race run; a stress run (`-race -count=40 -cpu 1,2,8`) reproduced it 8 of 120
times. Cause was the MOCK ESL, not the agent: it broadcast events to a client
before that client had subscribed (real FreeSWITCH sends events only after
`event plain ...`), and wrote event frames without the per-connection lock used
for command replies, so a frame could interleave with a reply. Fixed in
`internal/testutil/mockesl`; the same stress run then gave 0 of 120 failures.
After the fix: unit race suite ok, integration/accuracy/grafana ok, A1 PASS
(the phase-3 accounting now waits for asynchronous persistence; it had raced
once), A5 PASS, A4 re-run at 30 s/30 s: 4000 events/s with 0 drops; 30 s outage
at 2000/s, 60000 events queued, 0 drops, recovered in 11.08 s.

Manual tests R1-R5 were NOT run: they need a FreeSWITCH test instance with
owner-provided traffic, which was not available (only the live dev
FreeSWITCH, used read-only). Gate: **PASSED** for everything automated.
