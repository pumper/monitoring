# Automated acceptance tests A1-A5, integration and accuracy tests

These tests need **no FreeSWITCH and no SIP traffic**. ESL events come from the
test-only synthesizer (`internal/testutil/synth`) through a mock ESL server
(`internal/testutil/mockesl`) into the real agent. The manual tests with a
real FreeSWITCH are R1-R5 (`acceptance-R1.md` .. `acceptance-R5.md`).

## Requirements

- Go (version from `go.mod`).
- Docker, for every test that calls `pipeline.Start` or `testenv.RequireIntegration`
  (a disposable `postgres:17.6-alpine` container; NATS JetStream runs embedded).
- `MONITORING_INTEGRATION=1`. Without it these tests **skip**; with it set and
  Docker unavailable they **fail** (`internal/testutil/testenv/testenv.go`), so
  CI cannot pass them silently.
- Optional: `PIPELINE_LOG=1` prints the server-side logs of the in-process
  pipeline.

The Makefile targets `integration`, `accuracy`, `throughput` and `acceptance`
set `MONITORING_INTEGRATION=1` themselves.

## Overview

| Test | Location | Needs | What it proves |
|---|---|---|---|
| A1 | `tests/acceptance/a1_test.go` `TestA1ServerUnavailable` | Docker | server unavailable (HTTP 503, blackholed TCP, long outage overflowing a small queue): agent stays up and ESL-connected, reader never blocks, memory bounded, drop and gap counters follow the priority policy, everything still queued is delivered after recovery |
| A2 | `internal/agent/agent_test.go` `TestA2QueueOverflow` | nothing (httptest) | queue overflow with the server down: queue bounded by count and bytes, heap growth bounded, ESL reader never blocks, low-priority events dropped before CHANNEL_HANGUP_COMPLETE, gap events report exactly the drops, gap records never dropped |
| A3 | `tests/acceptance/a3_test.go` `TestA3StackFailure` | a running server stack (docker compose) | stops `nats`, `postgres`, `homer-db`, `grafana`, `homer-app`, `heplify-server`, `prometheus`, `processor`, `ingestion` in turn (20 s each) while the agent streams 40 CPS of synthetic calls: agent connected, no reader drops, no drops; each service healthy again after `start`; every emitted event persisted; calls keep being finalized |
| A4 | `tests/acceptance/a4_test.go` `TestA4Throughput`, `TestA4Outage` | Docker | 4,000 events/s sustained end to end with zero drops; 60 s server outage at 2,000 events/s without losing CHANNEL_HANGUP_COMPLETE |
| A5 | `tests/acceptance/a5_test.go` `TestA5Independence` | Go only (`PBX_REPO_DIR` optional) | static independence: no PBX module in `go.mod` or the dependency graph, no `replace`, no file outside `docs/` references PBX services, networks, volumes or databases, the ESL allowlist refuses control commands; with `PBX_REPO_DIR` set it also runs `scripts/check-pbx-untouched.sh check` |
| Integration | `tests/integration/` | Docker | migrations and partitions, agent -> HTTPS -> ingestion -> JetStream -> processor -> PostgreSQL, duplicates and partial batches, HEP flow heplify -> heplify-server/sip-kpi (pulls `ghcr.io/sipcapture/heplify:2.1.2` and `ghcr.io/sipcapture/heplify-server:1.60.11`), capacity report |
| Accuracy | `tests/accuracy/accuracy_test.go` | Docker | computed KPIs equal known synthetic values within tolerance; test-traffic classification |

## Commands

From the repository root.

A2 (unit tests, part of the normal race run):

```bash
go test -race -count=1 -run TestA2 -v ./internal/agent/
```

A1 and A4:

```bash
MONITORING_INTEGRATION=1 go test -count=1 -v -run 'TestA1' ./tests/acceptance/...
MONITORING_INTEGRATION=1 make throughput     # = go test -count=1 -run 'TestA4' -v ./tests/acceptance/...
```

A4 durations can be shortened for a quick check (defaults 60s):

```bash
MONITORING_INTEGRATION=1 A4_DURATION=10s A4_OUTAGE=10s go test -count=1 -run 'TestA4' -v ./tests/acceptance/...
```

A shortened run does not prove the requirement; only the 60 s defaults do.

A5:

```bash
go test -count=1 -run TestA5 -v ./tests/acceptance/...
PBX_REPO_DIR=/path/to/pbx-repo go test -count=1 -run TestA5 -v ./tests/acceptance/...   # also checks the PBX tree is unchanged
scripts/check-pbx-untouched.sh check                                                  # same check alone
```

Integration and accuracy:

```bash
make integration                                    # sets MONITORING_INTEGRATION=1 itself
MONITORING_INTEGRATION=1 go test -count=1 -v ./tests/accuracy/...
```

### A3 setup

A3 drives a real stack with `docker compose` and reads the monitoring
database with `docker compose exec -T postgres psql`. It skips unless
`MONITORING_INTEGRATION=1` and `A3_PROJECT`, `A3_URL`, `A3_NODE` and
`A3_TOKEN` are set. Environment variables (from the header of
`tests/acceptance/a3_test.go`):

| Variable | Meaning | Example |
|---|---|---|
| `A3_PROJECT` | compose project name | `montest` |
| `A3_COMPOSE_ARGS` | extra compose args, space separated | `-f docker-compose.yml -f docker-compose.test.yml --env-file /tmp/montest.env` |
| `A3_URL` | ingest URL reachable from the test | `https://127.0.0.1:18443/api/v1/ingest/events` |
| `A3_SERVER_NAME` | TLS server name of the reverse proxy certificate | `monitor.test` |
| `A3_CA_FILE` | CA of the reverse proxy certificate | path to Caddy's internal root CA |
| `A3_NODE`, `A3_TOKEN` | a registered agent token | from `scripts/new-agent-token.sh` |

Compose commands run in `deployments/server`. A test stack on loopback ports
(see [../deployment.md](../deployment.md), "Local smoke test"):

```bash
cp deployments/server/.env.example /tmp/montest.env      # set MONITORING_DOMAIN=monitor.test and CADDY_TLS=internal in it
scripts/init-secrets.sh
scripts/make-test-ca.sh monitor.test
scripts/new-agent-token.sh a3-node     # prints the token once
cd deployments/server
docker compose -p montest -f docker-compose.yml -f docker-compose.test.yml --env-file /tmp/montest.env up -d --build
```

With `CADDY_TLS=internal` the reverse proxy uses Caddy's private CA. Extract
its root certificate for `A3_CA_FILE`; Caddy stores it in the `caddy_data`
volume (path inside the container: `/data/caddy/pki/authorities/local/root.crt`
in Caddy 2 - not verified in this repository):

```bash
docker compose -p montest cp caddy:/data/caddy/pki/authorities/local/root.crt /tmp/montest-ca.pem
```

Run:

```bash
cd ../..
MONITORING_INTEGRATION=1 A3_PROJECT=montest \
A3_COMPOSE_ARGS="-f docker-compose.yml -f docker-compose.test.yml --env-file /tmp/montest.env" \
A3_URL=https://127.0.0.1:18443/api/v1/ingest/events A3_SERVER_NAME=monitor.test \
A3_CA_FILE=/tmp/montest-ca.pem A3_NODE=a3-node A3_TOKEN='<token>' \
go test -count=1 -v -run TestA3 ./tests/acceptance/...
```

A3 stops and starts services of that project; never point it at a stack that
serves production.

## Recorded results

Results that were actually executed are recorded in
[../PROGRESS.md](../PROGRESS.md) (A2 in M1, A4 in M2/M3, integration, accuracy
and HEP flow in M2-M5). A4 figures there come from a single 16-core host with
loopback networking between agent and server (see
[../known-limitations.md](../known-limitations.md)). A1, A3 and A5 are recorded
in the M6 gate.

## CI

`.github/workflows/ci.yml` runs: gofmt, vet, build, race tests (includes A2),
`make accuracy`, golangci-lint and A5 in job `go`; `make integration` and
`MONITORING_INTEGRATION=1 go test -count=1 -v ./tests/acceptance/...` in job
`integration` (A3 skips there because no `A3_*` stack variables are set);
promtool, compose config, dashboards check and image build in job `config`.
`make accuracy` in job `go` runs without `MONITORING_INTEGRATION`, so the
accuracy tests skip in that job.
