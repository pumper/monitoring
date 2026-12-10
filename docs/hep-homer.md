# HEP and HOMER setup

The SIP layer (L2) has these parts:

- **heplify 2.1.2** on each PBX host captures SIP passively.
- It sends HEPv3 over TLS to two receivers on the monitoring server:
  **heplify-server 1.60.11**, which stores raw SIP in the HOMER PostgreSQL,
  and **sip-kpi** (this repository), which computes SIP KPIs.
- **homer-app 1.5.28** serves the HOMER UI.

The pinned versions and the reasons for them are in
[research-homer.md](research-homer.md) and VERIFICATION V7/V8.

## 1. heplify on the PBX host (`deployments/heplify/`)

| File | Purpose |
|---|---|
| `install-heplify.sh` | Installs the binary after checking its SHA-256 against `heplify.sha256`. Creates the system user `heplify`. Installs `ca.pem` and `heplify.env` into `/etc/heplify`. Renders `/etc/heplify/heplify.json`. Installs the systemd unit. |
| `heplify.sha256` | pinned SHA-256 of `heplify_linux_amd64` 2.1.2 (from the upstream release `SHA256SUMS`) |
| `heplify.env.example` | inputs for rendering |
| `render-heplify-config.sh` | builds the BPF and renders `heplify.json.tmpl` with `envsubst` |
| `heplify.json.tmpl` | heplify 2.x JSON config |
| `heplify.service` | hardened unit |

Install (run as root; the heplify binary is downloaded separately from the
upstream release):

```bash
cp deployments/heplify/heplify.env.example heplify.env   # edit it
sudo deployments/heplify/install-heplify.sh ./heplify_linux_amd64 ./heplify.env ./ca.pem
sudo systemctl enable --now heplify
```

`ca.pem` is the CA that signed the server's HEP certificate. For tests,
`scripts/make-test-ca.sh <server-name>` creates it.

### Inputs (`heplify.env`)

| Variable | Default / example | Meaning |
|---|---|---|
| `NODE_ID` | `pbx-01` (required) | HEP node name. Set it explicitly: without it heplify uses the hostname (research §2). |
| `HEP_CAPTURE_ID` | `2001` | HEP capture id |
| `MONITORING_HEP_HOST` | required | server name as in its TLS certificate; used as host and as TLS `server_name` |
| `HOMER_HEP_TLS_PORT` / `SIPKPI_HEP_TLS_PORT` | `9061` / `9063` | the two HEP/TLS destinations |
| `HEPLIFY_DEVICE` | `any` | capture device |
| `SIP_PORTS` | `"5060 5080"` (required) | SIP ports of **all** sofia profiles. Read them with `fs_cli -x "sofia xmlstatus"` and `sofia xmlstatus profile <name>` (bind-url). |
| `RTP_MIN_PORT` / `RTP_MAX_PORT` | `16384` / `32768` | RTCP port range (RTCP is only present if the PBX enables it) |
| `TRUNK_PEERS` | empty | optional space-separated hosts or CIDRs; restricts the capture to these peers |
| `HEPLIFY_CAPTURE_DISCARD_METHODS` | empty | optional capture-side discard; see [discard-policy.md](discard-policy.md) |

### BPF rendering

`render-heplify-config.sh` checks every port (`^[0-9]{1,5}$`) and every peer
(an IPv4 or IPv6 address with an optional `/len`) and builds this filter:

```
((udp or tcp) and (port P1 or port P2 ...) and not port <HOMER_HEP_TLS_PORT> and not port <SIPKPI_HEP_TLS_PORT>)
```

The filter excludes the HEP traffic to the monitoring server itself. When
`TRUNK_PEERS` is set, the expression gets `and (host A or net B/len ...)`.
Last, `or (ip[6:2] & 0x1fff != 0)` is added so that non-first IP fragments of
large UDP SIP messages (which carry no ports) are kept. heplify reassembles
them (`ipfragments: true`).

The example env renders this filter (checked by running the script):

```
((udp or tcp) and (port 5060 or port 5080) and not port 9061 and not port 9063) or (ip[6:2] & 0x1fff != 0)
```

### Rendered config (main settings)

- `socket`:
  - `socket_type: afpacket`, `promisc: false`, `tcp_reasm: true`,
    `ipfragments: true`, `snap_len: 8192`.
  - `capture_mode: ["SIP", "RTCP"]`, `buffer_size_mb: 32`, `cpu_limit: 1`.
  - `bpf_filter` as above.
- `transport`: two entries, `homer` and `sip-kpi`. Both use `protocol: HEPv3`,
  `transport: tls`, `skip_verify: false`, `ca_file: /etc/heplify/ca.pem`,
  `server_name: <MONITORING_HEP_HOST>`, `keepalive: 30`, `payload_zip: false`
  and `failover_only: false`. So **every packet goes to both**.
- `sip_settings.deduplicate: false`, `hep_settings.deduplicate: false`.
- `prometheus_settings`: heplify serves its own metrics on `127.0.0.1:9096`.
  The agent scrapes this endpoint (`heplify.stats_url` in `agent.yaml`) and
  reports `heplify_hep_dropped_count` + `heplify_hep_error_count` as
  `monitoring_heplify_hep_dropped{node_id}`. heplify 2.1.2 has no kernel
  capture-drop counter.

### Unit hardening (`heplify.service`)

- Runs as `User=heplify`.
- `AmbientCapabilities=CAP_NET_RAW` only (V8: enough for capture; promiscuous
  mode would need `CAP_NET_ADMIN`, which is not granted).
- `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`, and
  a system-call filter.
- Resource limits: `CPUQuota=50%`, `MemoryMax=512M`, `Nice=10`,
  `LimitNOFILE=65536`. The comment in the unit says to tune them after runbook
  R3, which has **not** been run.

## 2. Server side (`deployments/server/docker-compose.yml`)

### TLS material

`deployments/server/secrets/hep_tls.crt` and `hep_tls.key`, mounted into both
heplify-server and sip-kpi. The certificate must match
`MONITORING_HEP_HOST`. For tests, `scripts/make-test-ca.sh <name>` writes
`ca.pem`, `ca.key`, `hep_tls.crt` and `hep_tls.key`.

### heplify-server settings (environment)

| Variable | Value | Why |
|---|---|---|
| `HEPLIFYSERVER_HEPADDR` | `127.0.0.1:9060` | An empty value does not disable the UDP listener (verified), so it is bound to container loopback. |
| `HEPLIFYSERVER_HEPTCPADDR` | `""` | no plain TCP |
| `HEPLIFYSERVER_HEPTLSADDR` | `0.0.0.0:9061` | HEP over TLS; published as `9061/tcp` |
| `HEPLIFYSERVER_TLSCERTFILE` / `TLSKEYFILE` | `/run/secrets/hep_tls_cert` / `hep_tls_key` | |
| `HEPLIFYSERVER_TLSMINVERSION` | `1.2` | |
| `HEPLIFYSERVER_DBSHEMA` | `homer7` | (sic, upstream spelling) |
| `HEPLIFYSERVER_DBDRIVER` / `DBADDR` / `DBUSER` | `postgres` / `homer-db:5432` / `homer` | The password is read from the secret by `homer/heplify-server-entrypoint.sh`. |
| `HEPLIFYSERVER_DBDATATABLE` / `DBCONFTABLE` | `homer_data` / `homer_config` | |
| `HEPLIFYSERVER_DBROTATE` | `true` | |
| `HEPLIFYSERVER_DBPARTSIP` | `1h` | hourly SIP partitions, so that homer-pruner can enforce an hour-exact retention |
| `HEPLIFYSERVER_DBDROPDAYS` | `4` | safety net only; it guarantees at least 72 h (research §3) |
| `HEPLIFYSERVER_DISCARDMETHOD` | `${HOMER_DISCARD_METHODS:-OPTIONS,REGISTER,SUBSCRIBE,NOTIFY}` | storage discard by CSeq method ([discard-policy.md](discard-policy.md)) |
| `HEPLIFYSERVER_PROMADDR` | `0.0.0.0:9096` | scraped by Prometheus on the internal `metrics` network |
| `HEPLIFYSERVER_DEDUP` | `false` | |
| `HEPLIFYSERVER_SCRIPTENABLE` | `${HOMER_LUA_NOTIFY_FILTER:-false}` | optional Lua NOTIFY filter (`homer/lua/notify-filter.lua`); OFF by default |

**There is no HEP authentication.** heplify-server stores the capture password
chunk but never checks it (research §3). sip-kpi also accepts HEP without
authentication. Access control:

- the host firewall on 9061 and 9063 (allow the PBX addresses only; this is
  the primary control);
- TLS;
- in sip-kpi, the `hep_allow` source allowlist in `sip-kpi.yaml`.

heplify-server has no comparable allowlist setting in this compose file.
Mutual TLS (`TLSClientCAFile`, `TLSRequireClientCert` exist in heplify-server)
is not configured.

### sip-kpi

- Settings: `HEP_TLS_ADDR=0.0.0.0:9063` (published), `HEP_TCP_ADDR=""`, and
  `HEP_UDP_ADDR` unset (no UDP).
- Configuration file: `deployments/server/sip-kpi.yaml` (`node_id`,
  `pbx_addresses`, `hep_allow`, `peers`, `discard_methods`, `top_n`,
  `window`). The `HOMER_DISCARD_METHODS` environment variable overrides
  `discard_methods`.
- Prometheus metrics on `:9103`.

### HOMER databases and UI

- **homer-db** is a separate `postgres:17.6-alpine` instance with user
  `homer`. `homer/init-homer-db.sql` creates `homer_data`; `homer_config` is
  the default database.
  - Upstream tests only PostgreSQL 11. PostgreSQL 17.6 is verified only by
    the M4 HEP flow test and the full-stack smoke test (PROGRESS M4).
- **homer-app** is served at `https://homer.<MONITORING_DOMAIN>`. Caddy proxies
  it to `homer-app:80`. homer-app 1.5.28 does not work under a sub-path.
  - The admin password comes from `secrets/homer_admin_password` through
    `HOMER_FORCE_PASSWORD`.
  - The historical default `sipcapture` is refused by homer-app.
- Known residual risk (PROGRESS M4): homer-app logs its database connection
  string, including the password, at start.

### Table layout (research §4)

- Tables are `hep_proto_1_call`, `hep_proto_1_registration` and
  `hep_proto_1_default`. They are partitioned by `create_date`. Partitions are
  named `<table>_YYYYMMDD_HHMM`, and each has 13 indexes.
- Routing by CSeq method:
  - `call`: INVITE, ACK, BYE, CANCEL, UPDATE, PRACK, REFER, INFO, NOTIFY;
  - `registration`: REGISTER;
  - `default`: everything else.
- `sid` is the Call-ID.

## 3. Retention (homer-pruner)

heplify-server drops whole days once a day at 03:45 (`DBDropDays`). That alone
cannot give 72 h. `cmd/homer-pruner` (`internal/homer/prune.go`) does it
instead:

- It runs at start and then every 10 minutes.
- It drops each `hep_proto_<n>_<table>_YYYYMMDD_HHMM` partition whose upper
  bound (the start of the next partition of the same parent) is older than
  `now − HOMER_RETENTION`.
- It never drops the newest partition of a table.
- It touches only the HOMER database.

Settings:

- `HOMER_RETENTION` = `${HOMER_RETENTION_HOURS:-72}h`. The minimum is 1 h.
- Flags: `-once` (run once and exit), `-dry-run` (list only).
- Metrics on `:9104`: `homer_pruner_partitions_dropped_total`,
  `homer_pruner_last_success_timestamp_seconds`, `homer_retention_hours`.

## 4. HOMER deep links

`calls.sip_call_ids` holds the SIP Call-IDs of all legs of a call. The read
API (`internal/server/api/homer.go`, `HomerLink`) and the Grafana call search
and detail dashboards build this link:

```
https://homer.<domain>/search/result?<urlencoded JSON>=
JSON = {"timestamp":{"from":<start-5min ms>,"to":<end+5min ms>},
        "param":{"search":{"1_call":{"callid":["<id>", ...]}},
                 "location":{},"transaction":{},"id":{},"timezone":{}}}
```

- The trailing `=` is required: homer-ui strips the last character before it
  parses the query string (research §4).
- When the call ended before `now − HOMER_RETENTION`, there is no link: the
  API returns an empty link and Grafana shows **"SIP not retained"**.
- The ingestion service gets the base URL from `HOMER_PUBLIC_URL`
  (`https://homer.${MONITORING_DOMAIN}`). The Grafana entrypoint substitutes
  the URL into the dashboards at start.
- Status: the format was confirmed from the homer-ui source, and the Grafana
  test checks that the link is well-formed. It was **not** opened in a browser
  against a running homer-app (VERIFICATION V7).

## 5. Verification status

- **Verified in M4 (PROGRESS).** heplify 2.1.2 captured on loopback and sent
  HEP/TLS to both receivers:
  - HOMER stored INVITE, ACK, BYE and REFER rows and 0 rows of the four
    discarded methods.
  - sip-kpi counted every method and 20 keepalives.
  - Authorization header values did not appear in HOMER rows or in sip-kpi
    output.
  - The test passed in 3 of 3 runs.
- **Not verified:**
  - multi-NIC behaviour (runbook R5);
  - heplify CPU and bandwidth on a loaded PBX (runbook R3);
  - SIP over TLS (not capturable).
