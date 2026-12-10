# Licenses

This is a factual summary, not legal advice.

## This project

`LICENSE` in the repository root: **proprietary** - "Copyright (c) 2026 The
pumper monitoring authors. All rights reserved." Use, copying, modification and
distribution require the written permission of the copyright holder.
Third-party components keep their own licenses.

## HOMER and heplify (AGPL-3.0)

| Component | Version used | How it is used | License |
|---|---|---|---|
| heplify | 2.1.2 (binary `heplify_linux_amd64`, SHA-256 pinned in `deployments/heplify/heplify.sha256`) | separate process on the PBX host, unmodified | AGPL-3.0 |
| heplify-server | `ghcr.io/sipcapture/heplify-server:1.60.11` | separate container, unmodified | AGPL-3.0 |
| homer-app (serves homer-ui) | `ghcr.io/sipcapture/homer-app:1.5.28` | separate container, unmodified | AGPL-3.0 |

Source of the license finding: the LICENSE files of heplify, heplify-server,
homer-app and homer-ui at the pinned commits are GNU AGPL v3
(docs/research-homer.md section 4, docs/VERIFICATION.md V7).

How this project relates to them:

- They are run as **unmodified** upstream binaries/images. This repository adds
  only configuration (environment variables, a rendered heplify JSON config, an
  optional Lua script `deployments/server/homer/lua/notify-filter.lua` loaded by
  heplify-server's script engine, and entrypoint wrappers that read secrets).
- This project's own binaries do **not** link, import or embed any AGPL code.
  They communicate with these components only over network protocols: HEP
  (heplify -> sip-kpi), HTTP (Prometheus scrape of heplify-server, homer-app
  behind the reverse proxy, the agent scraping heplify's local metrics) and
  PostgreSQL (homer-pruner drops HOMER partitions).
- **AGPL network-use clause (section 13):** if a covered program is *modified*
  and users interact with it remotely over a network, the modified source must
  be offered to those users. Because homer-app/homer-ui are served to users
  over HTTPS, any future **modification** of HOMER components would trigger that
  obligation. Running them unmodified does not. Keep them unmodified, or publish
  the modified source to their users.
- The release tarball built by `scripts/package-agent.sh` contains heplify
  **configuration** and install scripts, not the heplify binary; the binary is
  downloaded from the upstream release by the operator. If you redistribute the
  heplify binary yourself, the AGPL's conveyance terms (provide corresponding
  source) apply to that distribution.

## Other container images

Pinned in `docker-compose.yml`: `caddy:2.10.2-alpine`, `nats:2.11.8-alpine`,
`postgres:17.6-alpine`, `prom/prometheus:v3.5.0`, `prom/alertmanager:v0.28.1`,
`grafana/grafana:12.1.1`, `prometheuscommunity/postgres-exporter:v0.17.1`,
`natsio/prometheus-nats-exporter:0.17.3`; build images `golang:1.26-alpine`,
`alpine:3.22`. Their licenses were **not verified** in this repository (check
each upstream; NATS is listed as Apache-2.0 in VERIFICATION.md V9). Grafana is
used unmodified as a separate container.

## Go module dependencies

Verified from the LICENSE files in the local module cache (`go env GOMODCACHE`)
at the versions in `go.mod` / `go.sum`. "Linked" = compiled into the shipped
binaries (`go list -deps ./cmd/...`); "test" = tests only.

| Module | Version | License (from LICENSE file) | Use |
|---|---|---|---|
| github.com/jackc/pgx/v5 | v5.13.0 | MIT | linked |
| github.com/jackc/pgpassfile | v1.0.0 | MIT | linked |
| github.com/jackc/pgservicefile | v0.0.0-20240606120523-5a60cdf6a761 | MIT | linked |
| github.com/jackc/puddle/v2 | v2.2.3 | MIT | linked |
| github.com/nats-io/nats.go | v1.56.0 | Apache-2.0 | linked |
| github.com/nats-io/nkeys | v0.4.17 | Apache-2.0 | linked |
| github.com/nats-io/nuid | v1.0.1 | Apache-2.0 | linked |
| github.com/prometheus/client_golang | v1.25.0 | Apache-2.0 | linked |
| github.com/prometheus/client_model | v0.6.3 | Apache-2.0 | linked |
| github.com/prometheus/common | v0.72.0 | Apache-2.0 | linked |
| github.com/prometheus/procfs | v0.22.0 | Apache-2.0 | linked |
| github.com/beorn7/perks | v1.0.1 | MIT | linked |
| github.com/cespare/xxhash/v2 | v2.3.0 | MIT | linked |
| github.com/klauspost/compress | v1.20.4 | BSD-3-Clause (main), with Apache-2.0 (`gzhttp/*`) and MIT (`s2/cmd/internal/filepathx/*`) sections | linked |
| github.com/munnerz/goautoneg | v0.0.0-20191010083416-a7dc8b61c822 | BSD-3-Clause | linked |
| golang.org/x/crypto | v0.58.0 | BSD-3-Clause | linked |
| golang.org/x/sync | v0.24.0 | BSD-3-Clause | linked |
| golang.org/x/sys | v0.50.0 | BSD-3-Clause | linked |
| golang.org/x/text | v0.43.0 | BSD-3-Clause | linked |
| google.golang.org/protobuf | v1.36.12 | BSD-3-Clause | linked |
| gopkg.in/yaml.v3 | v3.0.1 | MIT and Apache-2.0 (dual, per file) | linked |
| github.com/nats-io/nats-server/v2 | v2.15.3 | Apache-2.0 | test (embedded JetStream) |
| github.com/nats-io/jwt/v2 | v2.8.3 | Apache-2.0 | test |
| github.com/minio/highwayhash | v1.0.4 | Apache-2.0 | test |
| github.com/google/go-tpm | v0.9.8 | Apache-2.0 | indirect (go.mod) |
| github.com/kylelemons/godebug | v1.1.0 | Apache-2.0 | test |
| github.com/antithesishq/antithesis-sdk-go | v0.9.0-default-no-op | MIT | test |
| golang.org/x/time | v0.16.0 | BSD-3-Clause | test |
| go.uber.org/goleak | v1.3.0 | MIT | test |

"BSD-3-Clause" above means the LICENSE text is the 3-clause BSD form (contains
the "Neither the name ..." clause). No dependency in this list is copyleft.

Modules that appear only in `go list -m all` (the full module graph) but are
not built into anything in this repository were not in the module cache and
are not listed; check them if they ever become direct dependencies.
