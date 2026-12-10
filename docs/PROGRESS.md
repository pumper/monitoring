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
