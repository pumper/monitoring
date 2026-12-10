# Server deployment

The server stack is `deployments/server/docker-compose.yml` (compose project
name `monitoring`). All images are pinned:

| Service | Image | Role |
|---|---|---|
| caddy | `caddy:2.10.2-alpine` | TLS reverse proxy (443, 80) for ingestion/API, Grafana, HOMER |
| nats | `nats:2.11.8-alpine` | own JetStream instance (stream `MONITORING_EVENTS`) |
| postgres | `postgres:17.6-alpine` | monitoring database `monitoring` |
| ingestion, processor, sip-kpi, homer-pruner | `monitoring/server:${MONITORING_VERSION:-dev}` (built from `deployments/server/Dockerfile`) | this project's services |
| homer-db | `postgres:17.6-alpine` | separate PostgreSQL for HOMER (`homer_config`, `homer_data`) |
| heplify-server | `ghcr.io/sipcapture/heplify-server:1.60.11` | HEP/TLS listener 9061, writes HOMER DB |
| homer-app | `ghcr.io/sipcapture/homer-app:1.5.28` | HOMER UI at `https://homer.<MONITORING_DOMAIN>` |
| prometheus | `prom/prometheus:v3.5.0` | metrics, rules (not public) |
| alertmanager | `prom/alertmanager:v0.28.1` | e-mail and webhook notifications (not public) |
| grafana | `grafana/grafana:12.1.1` | dashboards at `https://<MONITORING_DOMAIN>/grafana/` |
| postgres-exporter, homer-db-exporter | `prometheuscommunity/postgres-exporter:v0.17.1` | DB metrics |
| nats-exporter | `natsio/prometheus-nats-exporter:0.17.3` | NATS metrics |

Networks `backend`, `homer` and `metrics` are `internal: true`; only `caddy`
(443, 80), `heplify-server` (9061/tcp) and `sip-kpi` (9063/tcp) publish ports.

## 1. Prerequisites

- Docker with the compose plugin.
- DNS: `<MONITORING_DOMAIN>` and `homer.<MONITORING_DOMAIN>` pointing at the
  server (homer-app 1.5.28 does not work under a sub-path, so HOMER has its own
  host name).
- Firewall rules from [firewall.md](firewall.md).

## 2. Environment file

```bash
cp deployments/server/.env.example deployments/server/.env
vi deployments/server/.env
```

| Variable | Meaning (default in `.env.example` / compose) |
|---|---|
| `MONITORING_DOMAIN` | server host name; required. Example default `monitor.internal` works without a real domain (map it to the server IP in `/etc/hosts` on the PBX host and admin machines) |
| `CADDY_TLS` | `internal` (Caddy's private CA; example default, needed without a public domain) or an ACME contact e-mail (public certificates); required |
| `PBX_HEP_ALLOWLIST` | PBX public addresses allowed to send HEP. **Not read by compose**; apply it in the host firewall ([firewall.md](firewall.md)) and in `hep_allow` of `deployments/server/sip-kpi.yaml` |
| `HOMER_RETENTION_HOURS` | raw SIP retention in HOMER (72) |
| `HOMER_DISCARD_METHODS` | methods not stored in HOMER (`OPTIONS,REGISTER,SUBSCRIBE,NOTIFY`); also given to sip-kpi |
| `HOMER_LUA_NOTIFY_FILTER` | optional selective NOTIFY storage (`false`) |
| `PROMETHEUS_RETENTION` | `90d` |
| `ALERT_EMAIL_TO`, `ALERT_EMAIL_FROM`, `ALERT_SMTP_HOST`, `ALERT_SMTP_USER` | Alertmanager e-mail |
| `PRIVACY_MODE` | `masked` (`full`, `masked`, `hash`); must match `privacy.mode` in `config/kpi.yaml` |
| `MONITORING_VERSION` | tag of `monitoring/server` (compose default `dev`) |

Never commit the real `.env` (it is in `.gitignore`).

## 3. Secrets

```bash
scripts/init-secrets.sh
```

Creates `deployments/server/secrets/` (mode 0700) with random values for
`postgres_password`, `grafana_ro_password`, `mon_api_password`,
`homer_db_password`, `homer_admin_password`, `grafana_admin_password`, the DSN
files `monitoring_dsn`, `api_dsn`, `homer_dsn`, empty `ingest_tokens.yaml`
(`agents: []`) and `api_tokens.yaml` (`tokens: []`), plus placeholders
`alert_smtp_password` (`change-me`) and `alert_webhook_url`
(`http://127.0.0.1:9/disabled`). It never overwrites an existing file. The
files are 0644 inside the 0700 directory because compose bind-mounts file
secrets with their host mode and the containers run as different uids; the
directory permission is the host protection.

Set the real SMTP password and webhook URL:

```bash
printf '%s' '<smtp password>' > deployments/server/secrets/alert_smtp_password
printf '%s' 'https://<webhook>'  > deployments/server/secrets/alert_webhook_url
```

HEP TLS certificate for `<MONITORING_DOMAIN>`: put it in
`deployments/server/secrets/hep_tls.crt` and `hep_tls.key`. For tests only:

```bash
scripts/make-test-ca.sh <MONITORING_DOMAIN>     # creates ca.pem, ca.key, hep_tls.crt, hep_tls.key
```

Copy `ca.pem` (never `ca.key`) to `/etc/heplify/ca.pem` on PBX hosts. Caddy
obtains its own certificate (ACME or `internal`); the HEP certificate is
separate.

Privacy `hash` mode needs a key file of at least 16 bytes at
`privacy.hash_key_file` (`/run/secrets/number_hash_key` in `config/kpi.yaml`).
`init-secrets.sh` creates `secrets/number_hash_key` (random, 80 characters)
and compose mounts it into the `processor`. Ingestion reads
`NUMBER_HASH_KEY_FILE` for searching in hash mode; add the same secret to the
`ingestion` service when you enable `hash` mode. Hash mode was not exercised
end to end.

## 4. Agent tokens and API tokens

```bash
scripts/new-agent-token.sh <node_id>
```

Appends `{node_id, sha256, revoked: false}` to `secrets/ingest_tokens.yaml` and
prints the token once. Ingestion reloads the file every 10 s (no restart).
Rotation and revocation: [tls-auth.md](tls-auth.md).

Read API / test-run tokens (`secrets/api_tokens.yaml`, scopes `read` and
`test_runs`) have no generator script; create one by hand:

```bash
TOK=$(head -c 32 /dev/urandom | base64 | tr -d '/+=' | head -c 43)
printf '%s' "$TOK" | sha256sum      # put the hash in api_tokens.yaml
```

```yaml
tokens:
  - name: owner
    sha256: <64 hex>
    scopes: [read, test_runs]
```

The API token file is read at ingestion start only; restart `ingestion` after
editing it.

## 5. Configure sip-kpi

Edit `deployments/server/sip-kpi.yaml`: `node_id`, `pbx_addresses` (every IP
FreeSWITCH binds; required), `hep_allow` (PBX hosts), `peers` (trunk peers ->
gateway label). See [config-reference.md](config-reference.md).

## 6. Start

```bash
cd deployments/server
docker compose config -q                 # validate
docker compose up -d --build             # builds monitoring/server:${MONITORING_VERSION:-dev}
docker compose ps
```

Or build the image first with `make images` (tag `monitoring/server:$(VERSION)`)
and set `MONITORING_VERSION` in `.env` to that tag.

The processor applies database migrations at start. URLs:

- Grafana: `https://<MONITORING_DOMAIN>/grafana/` (Grafana's default admin
  user, password from `secrets/grafana_admin_password`; anonymous access and
  sign-up disabled).
- HOMER: `https://homer.<MONITORING_DOMAIN>` (compose passes
  `secrets/homer_admin_password` to homer-app as `HOMER_FORCE_PASSWORD` and
  `PROVISIONED_USERS_PASS`; the M4 smoke test logged in via `/api/v3/auth`).
- Agent ingest: `https://<MONITORING_DOMAIN>/api/v1/ingest/events`.
- Read API: `https://<MONITORING_DOMAIN>/api/v1/calls`, `/api/v1/test-runs`.

Anything else on the main host name returns 404. Prometheus and Alertmanager
are not exposed.

## 7. Local smoke test

`deployments/server/docker-compose.test.yml` overrides the published ports to
loopback high ports (caddy `127.0.0.1:18443`, heplify-server `127.0.0.1:19061`,
sip-kpi `127.0.0.1:19063`, prometheus `127.0.0.1:19090`, grafana
`127.0.0.1:13000`, ingestion `127.0.0.1:18080`). Use `CADDY_TLS=internal`.

```bash
cd deployments/server
docker compose -p montest -f docker-compose.yml -f docker-compose.test.yml --env-file .env.example up -d
```

For the smoke test recorded in [PROGRESS.md](PROGRESS.md) (M4), the agent used
`server.url: https://127.0.0.1:18443/...` with `tls_server_name: monitor.test`.
Repository-level validation:

```bash
make compose-config      # docker compose --env-file .env.example config -q
make promtool            # Prometheus config, rules and rule unit tests
```

## 8. Operations

- Logs: `docker compose logs -f <service>`.
- Alerts and their runbooks: `deployments/server/prometheus/rules/alerts.yml`,
  `docs/runbooks/`.
- Backup: [backup-restore.md](backup-restore.md). Upgrade: [upgrade.md](upgrade.md).
