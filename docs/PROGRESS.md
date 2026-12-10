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
