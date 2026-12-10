# TLS and authentication

## Transport security between machines

| Path | Transport | Where configured |
|---|---|---|
| Agent -> server (`POST /api/v1/ingest/events`) | HTTPS, TLS >= 1.2 (agent `MinVersion` TLS 1.2; Caddy `protocols tls1.2 tls1.3`) | agent `server.url` must be `https` (config validation refuses `http` unless `allow_insecure_http`, tests only); `server.ca_file` for a private CA; `server.tls_server_name` when the URL uses an IP |
| heplify -> heplify-server (HOMER) | HEPv3 over TLS, port 9061, `TLSMINVERSION 1.2` | `heplify.json` transport `homer`, `skip_verify: false`, `ca_file: /etc/heplify/ca.pem`; server cert `secrets/hep_tls.crt/key` |
| heplify -> sip-kpi | HEPv3 over TLS, port 9063, TLS >= 1.2 | transport `sip-kpi`; sip-kpi `HEP_TLS_ADDR`, `TLS_CERT_FILE`, `TLS_KEY_FILE` |
| Browser -> Grafana, HOMER, read API | HTTPS via Caddy | `CADDY_TLS` (ACME e-mail or `internal`) |
| Agent -> FreeSWITCH ESL | plain TCP on loopback (`127.0.0.1:8021`) | local only |

heplify-server's plain UDP HEP listener cannot be switched off with an empty
value; compose binds it to `127.0.0.1:9060` inside the container so it is
unreachable, and the TCP listener is disabled (`HEPLIFYSERVER_HEPTCPADDR: ""`).
sip-kpi's TCP listener is disabled in compose (`HEP_TCP_ADDR: ""`).

HEP has **no authentication** (the HEP capture password is not checked by
heplify-server 1.60.11, VERIFICATION.md V7). Access control for HEP is:
host firewall restricted to PBX addresses ([firewall.md](firewall.md)), TLS,
and in sip-kpi additionally `hep_allow` in `sip-kpi.yaml`.

Inside the server host, services talk over internal docker networks without
TLS (`sslmode=disable` in the DSNs, plain NATS). These networks are
`internal: true` and not published.

## Agent tokens (ingestion)

- One token per agent, bound to its `node_id`. A batch whose `node_id` does not
  match the token is refused with 403; an unknown token gets 401.
- The server stores only the **SHA-256** of each token in
  `deployments/server/secrets/ingest_tokens.yaml`; comparison is constant-time
  over all entries (`internal/server/ingest/tokens.go`). A plaintext `token:`
  field (>= 24 characters) is accepted but discouraged.
- The file must not be group- or world-**writable** (ingestion refuses it
  otherwise, unless `MONITORING_ALLOW_LOOSE_SECRET_PERMS=1`).
- Ingestion re-reads the file every 10 s when its modification time changes:
  revocation and new tokens take effect **without restart**. If the new file is
  invalid, the previous set stays active and a "token reload" warning is logged.
- On the agent the token comes from `MONITORING_AGENT_TOKEN` (or
  `server.token_env` / `server.token_file`) and is never logged.

File format:

```yaml
agents:
  - node_id: pbx-01
    sha256: <64 hex characters>
    revoked: false
```

### Create

```bash
scripts/new-agent-token.sh <node_id>
```

Prints the token once; put it into `/etc/monitoring-agent/agent.env` as
`MONITORING_AGENT_TOKEN`.

### Rotate (no data loss)

Several entries per node are valid at the same time.

1. `scripts/new-agent-token.sh <node_id>` - adds a second entry for the node.
2. Wait at least 10 s (reload interval).
3. On the PBX host, replace `MONITORING_AGENT_TOKEN` in
   `/etc/monitoring-agent/agent.env`, then `systemctl restart monitoring-agent`.
   Queued events are kept in memory only, so restart when the queue is small
   (`curl -s 127.0.0.1:9781/healthz | jq .queue_depth`).
4. Mark the old entry `revoked: true` in `ingest_tokens.yaml` (the creation
   time is in the comment line under each entry).

### Revoke

Set `revoked: true` on the entry (or delete it). Effective within about 10 s.
The agent then gets 401, keeps queuing and eventually drops by priority; the
`MonitoringAgentDown` and `MonitoringIngestionErrors` alerts follow.

## Read API tokens

`GET /api/v1/calls`, `GET /api/v1/calls/{call_id}`, `GET /api/v1/test-runs`
need scope `read`; `POST /api/v1/test-runs` needs scope `test_runs`. Tokens are
SHA-256 hashes in `secrets/api_tokens.yaml` (`tokens: [{name, sha256, scopes}]`),
sent as `Authorization: Bearer <token>`, compared in constant time. The file is
read at ingestion start; restart `ingestion` after changes. Responses carry
`Cache-Control: no-store`.

## Grafana

- Admin password from `secrets/grafana_admin_password`
  (`GF_SECURITY_ADMIN_PASSWORD__FILE`).
- `GF_AUTH_ANONYMOUS_ENABLED=false`, `GF_USERS_ALLOW_SIGN_UP=false`,
  `GF_SECURITY_COOKIE_SECURE=true`, Gravatar and analytics disabled.
- Grafana reads the monitoring DB as role `grafana_ro` (`default_transaction_read_only = on`,
  `statement_timeout = 30s`), created on first start of the `postgres` volume.
- Create further users and roles (Viewer/Editor) in Grafana itself; that is
  not provisioned by this repository.

## HOMER (homer-app)

- The historic default password is disallowed by homer-app 1.5.28; compose sets
  `HOMER_FORCE_PASSWORD` and `PROVISIONED_USERS_PASS` from
  `secrets/homer_admin_password`.
- homer-app supports internal users, LDAP and OAuth2 (research-homer.md
  section 4); only internal users are configured here.
- Restrict HOMER access: it contains raw SIP with phone numbers. Raw SIP is kept
  72 h by default. REGISTER (with digest credentials), SUBSCRIBE, NOTIFY and
  OPTIONS are not stored, but they still travel over HEP/TLS and are in memory of
  heplify-server and sip-kpi; sip-kpi never stores or logs `Authorization` /
  `Proxy-Authorization`.
- Residual risk: homer-app logs its database connection string including the
  password at start ("CONNECT to DB ROOT STRING"); see
  [known-limitations.md](known-limitations.md). Restrict access to
  `docker compose logs homer-app`.

## Reverse proxy (Caddy) security headers

From `deployments/server/caddy/Caddyfile`, on both host names:

- `Strict-Transport-Security "max-age=31536000; includeSubDomains"`
- `X-Content-Type-Options nosniff`
- `X-Frame-Options SAMEORIGIN`
- `Referrer-Policy no-referrer`
- `Permissions-Policy "camera=(), microphone=(), geolocation=()"`
- `Server` header removed
- access log in JSON with `Authorization` and `Cookie` request headers deleted
- ingest request body limited to 8MB (`/api/v1/ingest/*`)
- Caddy admin API bound to `127.0.0.1:2019` inside the container

## Secrets handling

- Server secrets are files under `deployments/server/secrets/` (0700 directory),
  mounted as compose secrets; services read `*_FILE` variables
  (`common.Secret`: `K_FILE` wins over `K`).
- Agent secrets: `/etc/monitoring-agent/agent.env` (0600 root, systemd
  `EnvironmentFile`) or 0600 files referenced by `esl.password_file` /
  `server.token_file`.
- Alertmanager SMTP password and webhook URL are read from files
  (`smtp_auth_password_file`, `url_file`).

## Mutual TLS (optional hardening - documented, NOT implemented)

Not configured or tested in this repository. Options for an owner who wants it:

- **HEP to heplify-server**: heplify-server 1.60.11 has `TLSClientCAFile` and
  `TLSRequireClientCert` (research-homer.md section 3), i.e.
  `HEPLIFYSERVER_TLSCLIENTCAFILE` / `HEPLIFYSERVER_TLSREQUIRECLIENTCERT` in the
  env form. heplify would need a client certificate; whether heplify 2.1.2's
  transport config supports client certificates was not verified.
- **HEP to sip-kpi**: the sip-kpi TLS listener has no client-certificate option
  (`cmd/sip-kpi/main.go` sets only server certificates); code change needed.
- **Agent to server**: the agent's HTTP client has no client-certificate option
  (`internal/agent/sender/sender.go`); Caddy can require client certificates,
  but the agent would need a code change.

Until then, protection is TLS server authentication + per-agent tokens (HTTPS)
and firewall allowlists (HEP).
