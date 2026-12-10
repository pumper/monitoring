# PBX monitoring

Passive monitoring for the FreeSWITCH-based Hosted PBX: call KPIs, SIP
transaction KPIs, raw SIP ladders (HOMER), gateway health and host metrics.
It runs on its own server with its own NATS, PostgreSQL, HOMER database,
Prometheus and Grafana. It shares no infrastructure with the PBX.

Two rules hold everywhere in this repository:

- **This project generates no traffic.** There is no SIP or RTP generator. Test
  runs use traffic that the owner supplies from outside this project. Test
  traffic is tagged by a channel variable (default `relay_call`; see
  `test_traffic_vars` in `deployments/agent/agent.yaml.example`).
- **It never controls FreeSWITCH.** The agent reads ESL events, and it can send
  only the read-only commands in `internal/esl/allowlist.go`: `status`,
  `show channels count`, `show calls count`, `sofia status`, `sofia xmlstatus`,
  `sofia xmlstatus profile <name>` and `sofia xmlstatus gateway <name>`. The
  client refuses every other command before any byte reaches the socket. A
  test (`TestNonAllowlistedCommandNeverSent`) proves this.

## Layers

| Layer | Source | Path | Can measure | Cannot measure |
|---|---|---|---|---|
| **L1 call events** | `monitoring-agent` on the PBX host reads ESL (`127.0.0.1:8021`): CHANNEL_* events, HEARTBEAT, `sofia::gateway_state`, and polls the read-only commands | HTTPS → ingestion → NATS JetStream → processor → PostgreSQL + Prometheus | bids, seizures, ABR, ASR, SER, SEER, ISA, NER, forwarding and internal blocking, AHT, ACT, D_Create, SRD, PDD and answer delay, final response codes with producer and release party, Erlang in/out/bridged, CPS average and peak, per-leg RTP loss and E-model MOS for relayed calls, FreeSWITCH sessions, sessions per second and limits, gateway state, ping and call counters | calls rejected before a channel exists (`503 Maximum Calls In Progress`; there is no ESL event, see VERIFICATION V5), SIP retransmissions, 100 Trying, ACK and BYE delays, media of bypassed calls, one-way delay, jitter per slot, RTCP |
| **L2 SIP** | `heplify` 2.1.2 on the PBX host captures SIP passively and sends HEP over TLS to **two** destinations | heplify-server 1.60.11 → HOMER database (homer-app 1.5.28 UI) and `sip-kpi` → Prometheus + Top-N tables | each SIP message (sip-kpi also sees the methods that HOMER does not store), transactions, retransmissions, duplicate finals, timeouts, 100 Trying, SRD, final-response, ACK and BYE delays, response producer from the IP address, OPTIONS RTT per trunk peer, security Top-N (unknown-source INVITEs, 401/403/407, discarded-method volume), raw call-related SIP for 72 h | SIP over TLS (passive capture cannot decrypt it), RTP (heplify captures SIP and RTCP only), RTCP (the PBX has no RTCP enabled, F5), heplify kernel capture drops (heplify 2.1.2 exports no counter for them) |
| **L3 host** | the agent reads procfs and sysfs every 15 s (`host.interval`) | inside the same batches as L1 | CPU, load, memory, swap, filesystems, disk IO, network per interface, fds, and per process group (`host.groups`: freeswitch, heplify, monitoring-agent) CPU, RSS, threads and fds | anything that needs the docker socket (not used); containers are visible only as process groups matched by cgroup regexp |

Details: [docs/architecture.md](docs/architecture.md), [docs/kpi-catalog.md](docs/kpi-catalog.md).

## Quick start

These commands were checked against the scripts and Makefile in this
repository. Replace `monitor.example.com` and `pbx-01` with your own values.

### 1. Server (monitoring host)

```bash
cp deployments/server/.env.example deployments/server/.env   # then edit MONITORING_DOMAIN, CADDY_TLS, alert settings
scripts/init-secrets.sh                      # creates deployments/server/secrets/* (never overwrites)
scripts/make-test-ca.sh monitor.example.com  # TEST ONLY: private CA + HEP TLS cert/key; use a real cert in production
scripts/new-agent-token.sh pbx-01            # prints the agent token ONCE; stores only its SHA-256
```

`init-secrets.sh` puts the secret files in a `0700` directory. The files are
`0644` because compose bind-mounts file secrets with their host mode, and the
containers run as different uids. For the HEP TLS certificate in production,
put the certificate and key for `$MONITORING_DOMAIN` in
`deployments/server/secrets/hep_tls.crt` and `hep_tls.key`.

Edit `deployments/server/sip-kpi.yaml`:

- `pbx_addresses` must list every IP that FreeSWITCH binds. Producer and
  direction depend on it.
- `hep_allow` lists the HEP senders.
- `peers` maps trunk CIDRs to gateway labels.

Review `config/kpi.yaml`. The owner must review its cause and code mappings.

Then start the stack:

```bash
cd deployments/server
docker compose build ingestion   # builds monitoring/server:${MONITORING_VERSION:-dev}, shared by processor, sip-kpi, homer-pruner
docker compose up -d
```

The stack serves these URLs:

- `https://$MONITORING_DOMAIN/grafana/`: Grafana.
- `https://$MONITORING_DOMAIN/api/v1/...`: ingestion and the read API.
- `https://homer.$MONITORING_DOMAIN`: HOMER.

Published ports: 443 and 80 (Caddy), 9061/tcp (HEP/TLS to heplify-server) and
9063/tcp (HEP/TLS to sip-kpi). Restrict 9061 and 9063 to the PBX addresses
with the host firewall. heplify-server has no HEP authentication (see
[docs/hep-homer.md](docs/hep-homer.md)).

For a local smoke test, `docker-compose.test.yml` moves every port to
`127.0.0.1` high ports:

```bash
docker compose -p montest -f docker-compose.yml -f docker-compose.test.yml --env-file .env.example up -d
```

### 2. Agent (PBX host, native systemd service)

Build the release tarball on a build machine:

```bash
make dist        # -> dist/monitoring-agent-<version>-linux-amd64.tar.gz (agent, unit, examples, install scripts, heplify/)
```

On the PBX host, in the extracted directory:

```bash
sudo ./install.sh                     # verifies SHA256SUMS, creates user monitoring-agent, installs the unit
sudo editor /etc/monitoring-agent/agent.yaml   # node_id, server.url (https://<domain>/api/v1/ingest/events), ca_file/tls_server_name if needed
sudo editor /etc/monitoring-agent/agent.env    # ESL_PASSWORD, MONITORING_AGENT_TOKEN (from new-agent-token.sh)
sudo sh -c 'set -a; . /etc/monitoring-agent/agent.env; set +a; /usr/local/bin/monitoring-agent -config /etc/monitoring-agent/agent.yaml -check-config'
sudo systemctl enable --now monitoring-agent
```

### 3. heplify (PBX host, native systemd service)

The heplify binary is not part of this repository. Download
`heplify_linux_amd64` of release 2.1.2 from the upstream `sipcapture/heplify`
GitHub release. The installer checks it against the pinned SHA-256 in
`deployments/heplify/heplify.sha256`.

```bash
cp heplify/heplify.env.example heplify.env      # set NODE_ID, MONITORING_HEP_HOST, SIP_PORTS (all sofia profiles), TRUNK_PEERS
sudo heplify/install-heplify.sh ./heplify_linux_amd64 ./heplify.env ./ca.pem   # ca.pem = CA that signed hep_tls.crt
sudo less /etc/heplify/heplify.json                                            # review the rendered config and BPF
sudo systemctl enable --now heplify
```

### Developer commands

```bash
make build        # bin/monitoring-agent, ingestion, processor, sip-kpi, monitoring-report
make test         # unit tests
make race         # unit tests with -race
make ci           # fmt vet build race promtool compose-config
make integration  # MONITORING_INTEGRATION=1, needs docker (postgres, nats, homer)
make accuracy     # KPI accuracy tests (tests/accuracy)
make throughput   # A4 throughput test
make check-pbx    # proves the PBX repository was not modified (scripts/check-pbx-untouched.sh)
```

## Repository layout

```
cmd/
  monitoring-agent/   agent (PBX host)
  ingestion/          POST /api/v1/ingest/events + read API (/api/v1/calls, /api/v1/test-runs)
  processor/          JetStream consumer, leg/call model, KPI slots, retention, migrations
  sip-kpi/            second HEP destination: SIP transaction KPIs, Top-N sources
  homer-pruner/       hourly-exact HOMER retention (default 72 h)
  monitoring-report/  offline capacity report: monitoring-report capacity --run <id>
  esl-capture/, gen-sip-pcap/   verification and test tools
internal/
  esl/                ESL client and read-only command allowlist
  normalize/          ESL event -> envelope, identity rules, data whitelist
  event/              wire envelope (schema_version 1)
  agent/              agent wiring, queue, sender, host metrics, fs status parsers
  server/             ingest, bus (JetStream), db (migrations, partitions, retention), processor, api
  kpi/                call model and KPI definitions (pure)
  sipkpi/             HEP3 decoder, header-only SIP parser, transaction tracker
  homer/              HOMER partition pruner
  report/             capacity report
config/kpi.yaml       KPI configuration (slots, trunks, NER, cause mapping, blocking, media, privacy)
deployments/
  agent/              systemd unit, install/uninstall, example config
  heplify/            pinned heplify install, config template, BPF renderer
  server/             docker-compose.yml, Caddy, NATS, Prometheus rules, Alertmanager, Grafana (dashboards as code), HOMER
scripts/              init-secrets, make-test-ca, new-agent-token, package-agent, check-pbx-untouched
tests/                acceptance, accuracy, integration, fixtures (sanitized live ESL events)
docs/                 see below
```

## Documentation

| Document | Content |
|---|---|
| [docs/architecture.md](docs/architecture.md) | components, data flow, networks, independence from the PBX |
| [docs/kpi-catalog.md](docs/kpi-catalog.md) | each KPI: definition, formula, source, assumptions, limits; KPIs that are not available |
| [docs/event-schema.md](docs/event-schema.md) | envelope, event types, data whitelist, ESL mapping, identity rules |
| [docs/hep-homer.md](docs/hep-homer.md) | heplify, HEP over TLS, heplify-server, homer-app, deep links |
| [docs/discard-policy.md](docs/discard-policy.md) | what HOMER does not store, 72 h retention, consequences per method, how to change |
| [docs/disk-sizing.md](docs/disk-sizing.md) | HOMER and monitoring database sizing with worked examples |
| [docs/VERIFICATION.md](docs/VERIFICATION.md) | M0 verification of every assumption (evidence and verdicts) |
| [docs/research-homer.md](docs/research-homer.md) | HOMER/heplify source research and lab measurements |
| [docs/PROGRESS.md](docs/PROGRESS.md) | milestone gates and the results of the commands that were run |

## Status

Milestones M0 to M5 passed their gates (see [docs/PROGRESS.md](docs/PROGRESS.md)).
All measurements come from synthetic streams, a mock ESL, lab containers and a
live **dev** FreeSWITCH (read-only, 2 real calls). The manual runbooks R1-R5
have **not** been run: they need a dedicated FreeSWITCH test instance with
owner-supplied traffic, and none was available. Production overhead of the
agent and heplify on a loaded PBX is therefore not measured.

## License

Proprietary; see [LICENSE](LICENSE). HOMER components (heplify,
heplify-server, homer-app, homer-ui) are AGPL-3.0. They run as unmodified
upstream binaries and images, and this project talks to them only over HEP,
HTTP and Prometheus (VERIFICATION V7).
