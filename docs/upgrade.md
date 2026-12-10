# Upgrade procedure

## Principles

- **Pinned images.** Every third-party image in `docker-compose.yml` has an exact
  tag (see the table in [deployment.md](deployment.md)). Upgrading one is an
  explicit edit of that tag, never `latest`. The HOMER components were verified
  at heplify 2.1.2, heplify-server 1.60.11, homer-app 1.5.28 (VERIFICATION.md
  V7); re-run `make integration` (HEP flow test) after changing any of them.
- **This project's image** is `monitoring/server:${MONITORING_VERSION:-dev}`,
  built with `make images` (tag `$(VERSION)` = `git describe --tags --always --dirty`).
- **Migrations are append-only and checksummed.** The monitoring schema lives in
  `internal/server/db/migrations/NNNN_name.sql` (embedded in the binary). The
  processor applies pending migrations at start, each in its own transaction,
  under an advisory lock, and records version + checksum in
  `schema_migrations`. **Never edit an applied migration**: the processor refuses
  to start with "was modified after being applied (checksum mismatch); add a new
  migration instead". Versions must be 1..n without gaps. The checksum ignores
  whitespace differences.
- Grafana dashboards are code: edit `deployments/server/grafana/gen/build_dashboards.py`,
  regenerate `grafana/dashboards/*.json`, and `go test ./deployments/server/grafana/`
  checks they are in sync.

## Before upgrading

```bash
make ci                 # fmt vet build race promtool compose-config
MONITORING_INTEGRATION=1 make integration
```

Back up the monitoring database ([backup-restore.md](backup-restore.md)).

## Server

```bash
git pull                                    # or check out the release tag
make images                                 # monitoring/server:<VERSION>
# set MONITORING_VERSION=<VERSION> in deployments/server/.env
cd deployments/server
docker compose config -q
docker compose up -d                        # recreates changed services only
docker compose logs -f processor            # migrations are applied here
```

While ingestion restarts, agents queue events and retry with the same event
ids; JetStream and the processor deduplicate, so a short restart loses nothing
(automated tests A1/A3). Keep restarts shorter than the agent queue covers
(`queue.max_events` default 200000).

Rollback: set `MONITORING_VERSION` back and `docker compose up -d`. A newer
schema stays in place (no down-migrations exist); an older processor only
checks the migrations it knows, so this works as long as the newer migrations
are backwards compatible. Otherwise restore the backup.

## Agents (rolling)

One PBX host at a time:

```bash
make dist                                    # dist/monitoring-agent-<VERSION>-linux-amd64.tar.gz
# copy to the PBX host
tar xzf monitoring-agent-<VERSION>-linux-amd64.tar.gz && cd monitoring-agent-<VERSION>-linux-amd64
curl -s 127.0.0.1:9781/healthz | jq .queue_depth        # prefer a small queue
sudo ./install.sh                            # verifies SHA256SUMS, replaces binary and unit, keeps agent.yaml/agent.env
set -a; . /etc/monitoring-agent/agent.env; set +a; /usr/local/bin/monitoring-agent -config /etc/monitoring-agent/agent.yaml -check-config
sudo systemctl restart monitoring-agent
/usr/local/bin/monitoring-agent -version
curl -s 127.0.0.1:9781/healthz | jq '{connected,version,transport_errors}'
```

On stop the agent makes a short final flush (up to 20 batches within the
request timeout); events still queued after that are lost (there is no disk
spool). The ESL connection is independent of FreeSWITCH call processing;
restarting the agent does not affect calls.

New config keys: the agent rejects unknown keys, so update `agent.yaml` only
with keys the new version knows; compare with the new `agent.yaml.example`.

## heplify

Changing the heplify version means: new binary, new pinned SHA-256 in
`deployments/heplify/heplify.sha256` (from the upstream release's
`SHA256SUMS`), review `heplify.json.tmpl` against the new version's config
format, re-run the HEP flow integration test, then per host:

```bash
cp /etc/heplify/heplify.env /etc/heplify/ca.pem /root/      # install-heplify.sh copies from the given paths to /etc/heplify
sudo ./heplify/install-heplify.sh /path/to/heplify_linux_amd64 /root/heplify.env /root/ca.pem
sudo systemctl restart heplify
```

`install-heplify.sh` re-installs `heplify.env` and `ca.pem` from the paths
given and re-renders `heplify.json`; passing copies avoids `install` being
asked to copy a file onto itself.
