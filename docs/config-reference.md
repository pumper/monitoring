# Configuration reference

Sources: `internal/agent/config/config.go`, `cmd/*/main.go`,
`internal/server/common/env.go`, `config/kpi.yaml` / `internal/kpi/config.go`,
`deployments/server/sip-kpi.yaml`, `deployments/heplify/heplify.env.example`,
`internal/report/capacity.go`.

## 1. Agent: `/etc/monitoring-agent/agent.yaml`

Unknown keys are rejected (strict YAML decoding). Validate with
`monitoring-agent -config <file> -check-config`. Durations use Go syntax (`15s`, `1m`).

| Key | Default | Notes / validation |
|---|---|---|
| `node_id` | - (required) | <= 64 chars, no spaces or `/`; unique per PBX host; Prometheus label |
| `esl.addr` | `127.0.0.1:8021` | host:port |
| `esl.password_env` | `ESL_PASSWORD` | env var holding the ESL password |
| `esl.password_file` | - | alternative; file must not be group/world accessible |
| `esl.read_timeout` | `60s` | HEARTBEAT every 20 s keeps it alive |
| `esl.subclasses` | `[sofia::gateway_state]` | CUSTOM subclasses subscribed in addition to the fixed event list |
| `esl.backoff_min` / `esl.backoff_max` | `1s` / `30s` | reconnect backoff with jitter |
| `esl.reader_buffer` | `16384` | raw events between reader and normalizer |
| `server.url` | - (required) | absolute `https://.../api/v1/ingest/events` |
| `server.token_env` | `MONITORING_AGENT_TOKEN` | env var holding the agent token |
| `server.token_file` | - | alternative; not group/world accessible |
| `server.ca_file` | - | CA bundle for a private server CA |
| `server.tls_server_name` | - | TLS name when `url` uses an IP address |
| `server.batch_size` | `500` | events per batch |
| `server.flush_interval` | `1s` | |
| `server.in_flight` | `4` | concurrent batches |
| `server.timeout` | `5s` | per request |
| `server.max_retries` | `8` | per attempt cycle (backoff 200 ms .. 10 s); afterwards the batch is requeued |
| `server.allow_insecure_http` | `false` | tests only |
| `queue.max_events` | `200000` | >= 1000 |
| `queue.max_bytes` | `268435456` (256 MiB) | >= 1 MiB |
| `commands.enabled` | `true` | read-only allowlisted commands |
| `commands.interval` | `15s` | >= 5s |
| `commands.profiles` / `commands.gateways` | `[]` | empty = discovered from `sofia xmlstatus` |
| `host.interval` | `15s` | >= 5s; also the heplify stats scrape interval |
| `host.mounts` | none in code; example file: `[/, /var/lib/freeswitch]` | filesystems to report |
| `host.groups` | `freeswitch` (`comm: ^freeswitch$`), `heplify` (`^heplify$`), `monitoring-agent` (`^monitoring-agen`) | each `{name, comm, cmdline, cgroup}` regexps |
| `test_traffic_vars` | `[relay_call]` | channel variables marking test traffic |
| `health.listen` | `127.0.0.1:9781` | must bind 127.0.0.1 / ::1 / localhost |
| `heplify.stats_url` | - (example: `http://127.0.0.1:9096/metrics`) | must be a local URL |
| `log_level` | `info` | |

Agent environment (`/etc/monitoring-agent/agent.env`, 0600): `ESL_PASSWORD`,
`MONITORING_AGENT_TOKEN` (names configurable above).

Agent flags: `-config` (default `/etc/monitoring-agent/agent.yaml`),
`-check-config`, `-version`.

Fixed in code (not configurable): subscribed ESL events (CHANNEL_CREATE,
CHANNEL_OUTGOING, CHANNEL_PROGRESS, CHANNEL_PROGRESS_MEDIA, CHANNEL_ANSWER,
CHANNEL_BRIDGE, CHANNEL_UNBRIDGE, CHANNEL_HANGUP, CHANNEL_HANGUP_COMPLETE,
HEARTBEAT) and the read-only command allowlist (`internal/esl/allowlist.go`).

## 2. Server services: environment variables

`common.Secret(K)` reads `K_FILE` (file wins) or `K`. Values in the "compose"
column are what `deployments/server/docker-compose.yml` sets.

### ingestion (`cmd/ingestion`)

| Variable | Code default | compose |
|---|---|---|
| `INGEST_TOKENS_FILE` | `/run/secrets/ingest_tokens.yaml` | `/run/secrets/ingest_tokens` |
| `NATS_URL` | `nats://nats:4222` | same |
| `JS_MAX_BYTES_GB` | `20` | - |
| `JS_MAX_AGE` | `48h` | - |
| `JS_DUPLICATE_WINDOW` | `30m` | - |
| `JS_REPLICAS` | `1` | - |
| `INGEST_RATE_PER_AGENT` | `20000` (events/s) | - |
| `API_DATABASE_URL` / `_FILE` | - (read API disabled when unset) | `_FILE=/run/secrets/api_dsn` |
| `API_TOKENS_FILE` | `/run/secrets/api_tokens.yaml` | `/run/secrets/api_tokens` |
| `HOMER_PUBLIC_URL` | `""` | `https://homer.${MONITORING_DOMAIN}` |
| `HOMER_RETENTION` | `72h` | `${HOMER_RETENTION_HOURS:-72}h` |
| `PRIVACY_MODE` | `masked` | `${PRIVACY_MODE:-masked}` |
| `NUMBER_HASH_KEY_FILE` | `""` | - |
| `METRICS_ADDR` | `:9101` | same |
| `LISTEN_ADDR` | `:8080` | same |
| `TLS_CERT_FILE` / `TLS_KEY_FILE` | - (TLS terminated by Caddy) | - |
| `LOG_LEVEL` | `info` | - |
| `MONITORING_ALLOW_LOOSE_SECRET_PERMS` | unset | accept group/world-writable token files when `1` |

Fixed ingest limits (code defaults in `internal/server/ingest/handler.go`):
8 MiB compressed body, 64 MiB decoded, 5000 events per batch, burst 2x rate,
30 min batch-id replay window, 5 s JetStream publish timeout. Caddy additionally
limits the ingest body to 8MB.

### processor (`cmd/processor`)

| Variable | Code default | compose |
|---|---|---|
| `DATABASE_URL` / `_FILE` | required | `_FILE=/run/secrets/monitoring_dsn` |
| `KPI_CONFIG` | `/etc/monitoring/kpi.yaml` | same (bind mount of `config/kpi.yaml`) |
| `NATS_URL`, `JS_MAX_BYTES_GB`, `JS_MAX_AGE`, `JS_DUPLICATE_WINDOW`, `JS_REPLICAS` | as ingestion | `NATS_URL` only |
| `RETENTION_RAW_EVENTS` | `72h` | `72h` |
| `RETENTION_LEGS` | `2160h` (90 days) | `2160h` |
| `RETENTION_SLOTS_5M` | 396 days | - |
| `METRICS_ADDR` | `:9102` | same |
| `LOG_LEVEL` | `info` | - |

Other retention defaults (code only, `db.DefaultRetention`): hourly slots 762
days, daily slots 5 x 366 days, `sip_sources` 7 days, node samples and agent
status 30 days. The 15-minute roll-ups follow the 5-minute retention.

### sip-kpi (`cmd/sip-kpi`)

| Variable | Code default | compose |
|---|---|---|
| `SIPKPI_CONFIG` | `/etc/monitoring/sip-kpi.yaml` | same |
| `HOMER_DISCARD_METHODS` | - (overrides `discard_methods` when set) | `${HOMER_DISCARD_METHODS:-OPTIONS,REGISTER,SUBSCRIBE,NOTIFY}` |
| `DATABASE_URL` / `_FILE` | - (Top-N not written when unset) | `_FILE=/run/secrets/monitoring_dsn` |
| `HEP_UDP_ADDR` | `""` (off) | - |
| `HEP_TCP_ADDR` | `:9062` | `""` (off) |
| `HEP_TLS_ADDR` | - | `0.0.0.0:9063` |
| `TLS_CERT_FILE` / `TLS_KEY_FILE` | - | HEP TLS cert/key secrets |
| `METRICS_ADDR` | `:9103` | same |

### homer-pruner (`cmd/homer-pruner`)

| Variable / flag | Default | compose |
|---|---|---|
| `HOMER_DATABASE_URL` / `_FILE` | required | `_FILE=/run/secrets/homer_dsn` |
| `HOMER_RETENTION` | `72h` | `${HOMER_RETENTION_HOURS:-72}h` |
| `METRICS_ADDR` | `:9104` | same |
| `-once` | false | run once and exit |
| `-dry-run` | false | list only |

Runs every 10 minutes.

### monitoring-report (`cmd/monitoring-report`)

`MONITORING_DSN` or `MONITORING_DSN_FILE` (read-only role recommended). Flags:
see [test-traffic.md](test-traffic.md).

### Compose-level variables (`deployments/server/.env`)

See [deployment.md](deployment.md): `MONITORING_DOMAIN`, `CADDY_TLS`,
`PBX_HEP_ALLOWLIST` (documentation/firewall only), `HOMER_RETENTION_HOURS`,
`HOMER_DISCARD_METHODS`, `HOMER_LUA_NOTIFY_FILTER`, `PROMETHEUS_RETENTION`,
`ALERT_*`, `PRIVACY_MODE`, `MONITORING_VERSION`.

## 3. `deployments/server/sip-kpi.yaml`

Strict decoding (unknown keys rejected).

| Key | Default | Notes |
|---|---|---|
| `node_id` | - | written into `sip_sources.node_id` |
| `pbx_addresses` | - (required) | every IP FreeSWITCH binds; producer (`pbx`/`trunk`/`unknown`) and direction depend on it |
| `hep_allow` | `[]` = accept all | HEP sender IPs/CIDRs; firewall stays the primary control |
| `peers` | `[]` | `{name, cidr}` trunk peers -> `gateway` label; others are `none` |
| `discard_methods` | `[OPTIONS, REGISTER, SUBSCRIBE, NOTIFY]` | methods HOMER does not store; counted per source |
| `top_n` | `20` | per category and window |
| `window` | `1m` | Top-N window |

Code defaults not in the file: 200000 open transactions, transaction TTL 64 s
(64*T1), 100000 tracked sources, source TTL 15 min, registered-client memory 2 h.

## 4. `config/kpi.yaml` (processor)

The owner must review the cause and code mappings. All thresholds are
placeholders. Defaults below are the code defaults (`internal/kpi/config.go`),
which equal the shipped file unless noted.

| Section / key | Default | Meaning |
|---|---|---|
| `slots.base_seconds` | `300` | base slot, UTC aligned |
| `slots.rollups` | `[900, 3600, 86400]` | must be multiples of the base and divide a day |
| `slots.late_window` | `10m` | late events accepted; slots re-finalized |
| `trunks.inbound_profiles` | `["external", "gw_*"]` | A-legs on these profiles are bids |
| `trunks.peers` | `[]` | `{name, cidr}`; A-legs from these peers are bids |
| `trunks.max_gateways` | `200` | label cap; others -> `other` |
| `ner.answer` / `user_busy` / `ring_no_answer` / `terminal_reject` | `[200]` / `[486, 600]` / `[480, 408]` / `[403, 404, 484, 485, 603, 604, 410]` | NER categories; a code may appear in one category only |
| `cause_to_sip` | 22 entries (file and code default are identical; a unit test enforces it) | hangup cause -> SIP code when no SIP code is available |
| `blocking.not_eligible_causes` | `[ORIGINATOR_CANCEL, NORMAL_CLEARING]` | |
| `blocking.reasons` | `capacity`, `routing_failure`, `pbx_rejection` lists | unlisted causes -> `other` |
| `destination_groups.file` | `""` | CSV `prefix,group`, `#` comments |
| `destination_groups.max_groups` | `50` | |
| `destination_groups.prefixes` | `{}` | inline prefix -> group |
| `media.mos_threshold` | `3.5` | worst-direction MOS below this counts in `mos_below_threshold` (kpi_slots) |
| `media.assumed_one_way_delay_ms` | `0` | not measured; used in the E-model delay term only |
| `media.bpl` | PCMA 25.1, PCMU 25.1 | packet-loss robustness |
| `media.codecs` | empty | `NAME: {ie, bpl}` E-model parameters for other codecs (G.113); none shipped, unlisted codecs are not scored |
| `privacy.mode` | `masked` | `full`, `masked`, `hash`; must match ingestion `PRIVACY_MODE` |
| `privacy.mask_keep_prefix` / `mask_keep_suffix` | `4` / `2` | |
| `privacy.hash_key_file` | `/run/secrets/number_hash_key` (file) | >= 16 bytes, required in `hash` mode |

## 5. Capacity report thresholds (`monitoring-report capacity --thresholds file.yaml`)

Unknown keys are refused; missing keys use these defaults
(`internal/report/capacity.go`, "starting values; tune them per installation"):

| Key | Default |
|---|---|
| `follow_ratio` | 0.95 |
| `blocking_max_pct` | 1 |
| `failure_max_pct` | 2 |
| `failure_rise_pts` | 1 |
| `p99_jump_factor` | 2 |
| `p99_floor_ms` | 50 |
| `d_create_p99_max_ms` | 200 |
| `srd_p99_max_ms` | 3000 |
| `loss_max_pct` | 1 |
| `mos_p05_min` | 3.6 |
| `asr_drop_pts` | 10 |
| `baseline_points` | 1 |
| `min_seizures` | 20 |

## 6. heplify: `/etc/heplify/heplify.env`

Input of `render-heplify-config.sh` (see [install.md](install.md)).

| Key | Default (script / example) |
|---|---|
| `NODE_ID` | required |
| `HEP_CAPTURE_ID` | `2001` |
| `MONITORING_HEP_HOST` | required |
| `HOMER_HEP_TLS_PORT` | `9061` |
| `SIPKPI_HEP_TLS_PORT` | `9063` |
| `HEPLIFY_DEVICE` | `any` |
| `SIP_PORTS` | required (example `"5060 5080"`) |
| `RTP_MIN_PORT` / `RTP_MAX_PORT` | `16384` / `32768` |
| `TRUNK_PEERS` | `""` |
| `HEPLIFY_CAPTURE_DISCARD_METHODS` | `""` (keep empty unless R3 justifies it) |

The capture-side discard is described in [discard-policy.md](discard-policy.md),
[install.md](install.md) and runbook R3.

## 7. HOMER storage (heplify-server, compose)

`HEPLIFYSERVER_DISCARDMETHOD` = `${HOMER_DISCARD_METHODS}`,
`HEPLIFYSERVER_DBPARTSIP=1h`, `HEPLIFYSERVER_DBDROPDAYS=4` (safety net; exact
retention by homer-pruner), `HEPLIFYSERVER_SCRIPTENABLE=${HOMER_LUA_NOTIFY_FILTER:-false}`
with `deployments/server/homer/lua/notify-filter.lua`. To use the selective
NOTIFY filter set `HOMER_LUA_NOTIFY_FILTER=true` **and** remove `NOTIFY` from
`HOMER_DISCARD_METHODS` (keeps NOTIFY with `Event: refer`; their `200 OK`
responses are still stored).
