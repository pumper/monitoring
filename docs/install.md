# Installing the agent and heplify on a PBX host

Both components run natively under systemd on the FreeSWITCH host (no Docker
there). Neither changes FreeSWITCH: the agent reads ESL events and runs only an
allowlist of read-only commands; heplify captures SIP passively.

Configuration keys and defaults: [config-reference.md](config-reference.md).
Server side: [deployment.md](deployment.md). TLS and tokens: [tls-auth.md](tls-auth.md).

## 1. Build the release tarball (build machine)

```bash
make dist                  # = make build, then scripts/package-agent.sh $(VERSION)
# or directly:
scripts/package-agent.sh <version>
```

Output: `dist/monitoring-agent-<version>-linux-amd64.tar.gz` containing
`monitoring-agent` (static, linux/amd64), `SHA256SUMS` (of the binary),
`monitoring-agent.service`, `agent.yaml.example`, `agent.env.example`,
`install.sh`, `uninstall.sh`, and the `heplify/` directory
(`deployments/heplify`). The heplify **binary is not included**; download it
separately (section 4).

## 2. Prepare on the server

```bash
scripts/new-agent-token.sh <node_id>      # prints the token ONCE; the server stores only its SHA-256
```

If the server uses a private CA (test setups, `scripts/make-test-ca.sh`), copy
`deployments/server/secrets/ca.pem` to the PBX host as well. Never copy
`ca.key`.

## 3. Install the agent

```bash
tar xzf monitoring-agent-<version>-linux-amd64.tar.gz
cd monitoring-agent-<version>-linux-amd64
sudo ./install.sh            # add --start to enable and start immediately
```

`install.sh` (must run as root):

- verifies `sha256sum -c SHA256SUMS` and stops on mismatch;
- creates the system user `monitoring-agent` (no home, nologin);
- installs `/usr/local/bin/monitoring-agent` (0755 root);
- creates `/etc/monitoring-agent` (0750 root:monitoring-agent);
- installs `agent.yaml` (0640 root:monitoring-agent) and `agent.env`
  (0600 root:root) **only if they do not exist** (upgrades keep your config);
- installs `/etc/systemd/system/monitoring-agent.service` and runs
  `systemctl daemon-reload`.

Edit the configuration:

```bash
sudo vi /etc/monitoring-agent/agent.yaml   # node_id, server.url, server.ca_file if private CA, host.mounts
sudo vi /etc/monitoring-agent/agent.env    # ESL_PASSWORD=..., MONITORING_AGENT_TOKEN=<token from step 2>
```

`agent.env` is read by systemd (`EnvironmentFile=`) and must stay 0600 root.
Instead of the environment you may use `esl.password_file` /
`server.token_file`; such files must not be group/world accessible (the agent
refuses them otherwise).

Validate, then start:

```bash
set -a; . /etc/monitoring-agent/agent.env; set +a; /usr/local/bin/monitoring-agent -config /etc/monitoring-agent/agent.yaml -check-config
sudo systemctl enable --now monitoring-agent
curl -s http://127.0.0.1:9781/healthz | jq '{connected,queue_depth,sent,transport_errors}'
```

The unit also runs `-check-config` as `ExecStartPre`, so an invalid config
fails fast. `monitoring-agent -version` prints the version.

### Service hardening (monitoring-agent.service)

| Setting | Value |
|---|---|
| User / Group | `monitoring-agent` |
| Filesystem | `ProtectSystem=strict`, `ReadOnlyPaths=/`, `ProtectHome=yes`, `PrivateTmp=yes`, `PrivateDevices=yes` |
| Kernel / system | `ProtectKernelTunables`, `ProtectKernelModules`, `ProtectKernelLogs`, `ProtectControlGroups`, `ProtectClock`, `ProtectHostname`, `RestrictSUIDSGID`, `RestrictRealtime`, `RestrictNamespaces`, `LockPersonality`, `MemoryDenyWriteExecute` |
| Privileges | `NoNewPrivileges=yes`; capabilities limited to `CAP_SYS_PTRACE CAP_DAC_READ_SEARCH` (bounding and ambient) |
| Syscalls | `SystemCallArchitectures=native`, `SystemCallFilter=@system-service ~@privileged @resources`, `SystemCallErrorNumber=EPERM` |
| Network | `RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX` |
| Resources | `CPUQuota=50%`, `MemoryMax=512M`, `MemoryHigh=384M`, `TasksMax=128`, `Nice=10`, `IOSchedulingClass=idle`, `LimitNOFILE=4096` |
| Restart | `Restart=always`, `RestartSec=5` |

`CAP_SYS_PTRACE` only lets the agent read `/proc/<pid>/fd` of FreeSWITCH and
heplify for fd counts. Remove it to run with no capability; fd counts of other
users' processes are then reported as null. The resource limits are not yet
tuned on a real PBX (runbook R3, not executed).

The agent's network use: ESL on `esl.addr` (default `127.0.0.1:8021`), HTTPS to
`server.url`, optional `heplify.stats_url` on loopback, and the local health
endpoint (`health.listen`, must bind 127.0.0.1; default `127.0.0.1:9781`).
Outbound only; nothing needs to be opened inbound ([firewall.md](firewall.md)).

### Uninstall

```bash
sudo ./uninstall.sh            # stops, disables, removes unit and binary; keeps /etc/monitoring-agent
sudo ./uninstall.sh --purge    # also removes /etc/monitoring-agent and the user
```

## 4. Install heplify

Pinned version **2.1.2**. The expected SHA-256 of the binary
`heplify_linux_amd64` is in `deployments/heplify/heplify.sha256`
(`bfb2898781d271b453a34560da0cd54305bf5fda6ee0d1da8e64df518b7be564`), recorded from
the upstream release's `SHA256SUMS` at pin time. Download the binary from the
sipcapture/heplify GitHub release `2.1.2` (asset `heplify_linux_amd64`).

Prepare `/path/to/heplify.env` from `heplify/heplify.env.example`:

| Key | Meaning |
|---|---|
| `NODE_ID` | node name sent in HEP (set it; otherwise heplify uses the hostname) |
| `HEP_CAPTURE_ID` | HEP capture id (default 2001) |
| `MONITORING_HEP_HOST` | server name as in its TLS certificate |
| `HOMER_HEP_TLS_PORT` / `SIPKPI_HEP_TLS_PORT` | 9061 / 9063 |
| `HEPLIFY_DEVICE` | capture device, default `any` |
| `SIP_PORTS` | SIP ports of **all** sofia profiles, space separated (get them read-only with `fs_cli -x "sofia xmlstatus"` and `fs_cli -x "sofia xmlstatus profile <name>"`) |
| `RTP_MIN_PORT` / `RTP_MAX_PORT` | FreeSWITCH RTP range (RTCP lives inside it; only relevant if the PBX enables RTCP) |
| `TRUNK_PEERS` | optional hosts/CIDRs to restrict capture to; empty = all peers (extensions too) |
| `HEPLIFY_CAPTURE_DISCARD_METHODS` | optional capture-side discard, **default empty**; see below |

Install:

```bash
cd monitoring-agent-<version>-linux-amd64/heplify
sudo ./install-heplify.sh /path/to/heplify_linux_amd64 /path/to/heplify.env /path/to/ca.pem
```

`install-heplify.sh` (root):

- checks the binary against the pinned SHA-256 and stops on mismatch;
- creates user `heplify`; installs `/usr/local/bin/heplify`;
- installs `/etc/heplify/ca.pem` and `/etc/heplify/heplify.env` (0640 root:heplify);
- renders `/etc/heplify/heplify.json` with `render-heplify-config.sh` from
  `heplify.json.tmpl`;
- installs `/etc/systemd/system/heplify.service`.

Review, then start:

```bash
jq '.socket[0] | {device,bpf_filter,capture_mode}, .transport' /etc/heplify/heplify.json
sudo systemctl enable --now heplify
curl -s http://127.0.0.1:9096/metrics | grep -E '^heplify_hep_(sent|error|dropped)_count'
```

The rendered config:

- captures `SIP` and `RTCP` with `afpacket`, `promisc: false`;
- BPF `((udp or tcp) and (port <p1> or port <p2> ...) and not port 9061 and not port 9063)`,
  with `and (host ... or net ...)` when `TRUNK_PEERS` is set, plus a clause that
  keeps non-first IP fragments of large UDP SIP messages;
- sends HEPv3 over **TLS** to two destinations: `homer` (port 9061,
  heplify-server) and `sip-kpi` (port 9063), with `skip_verify: false` and
  `ca_file: /etc/heplify/ca.pem`;
- exposes heplify's Prometheus metrics on `127.0.0.1:9096` (read by the agent
  via `heplify.stats_url` for the capture-drop probe).

To change settings later: edit `/etc/heplify/heplify.env`, re-render and restart:

```bash
sudo sh -c './render-heplify-config.sh /etc/heplify/heplify.env heplify.json.tmpl > /etc/heplify/heplify.json'
sudo systemctl restart heplify
```

### heplify.service hardening

`User=heplify`, `AmbientCapabilities=CAP_NET_RAW`, `CapabilityBoundingSet=CAP_NET_RAW`
(verified sufficient in VERIFICATION.md V8; no `CAP_NET_ADMIN`, so no promiscuous
mode), `NoNewPrivileges`, `ProtectSystem=strict`, `ProtectHome`, `PrivateTmp`,
`PrivateDevices`, kernel/clock/hostname protection, `RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK AF_PACKET`,
`SystemCallFilter=@system-service ~@privileged`, `StateDirectory=heplify`,
`UMask=0077`, `CPUQuota=50%`, `MemoryMax=512M`, `MemoryHigh=384M`,
`TasksMax=256`, `Nice=10`, `LimitNOFILE=65536`. The limits are to be tuned after
runbook R3.

### Optional capture-side discard

Default: empty. The storage discard (OPTIONS, REGISTER, SUBSCRIBE, NOTIFY not
stored in HOMER) is applied at heplify-server, so sip-kpi still sees all
messages. Only on hosts where forwarding extension traffic costs too much, set
for example `HEPLIFY_CAPTURE_DISCARD_METHODS="OPTIONS,REGISTER"`. heplify 2.1.2
drops **requests only** (prefix match on the request line); responses are
still sent. What stops working: requests of those methods no longer reach
sip-kpi, so OPTIONS RTT (`sipkpi_options_rtt_ms`), per-source discarded-method
volume (scan detection), and learning of "known" clients from REGISTER (which
feeds the unknown-source INVITE detection) are lost or weakened for the
discarded methods. Measure the saving with runbook R3 before enabling it.

## 5. Verify

- Grafana **Monitoring pipeline health** and **PBX Overview** show the node.
- HOMER (`https://homer.<MONITORING_DOMAIN>`) shows INVITE dialogs after the
  first calls.
- `fs_cli -x "show channels count"` on the PBX matches the Grafana "Active
  sessions" panel (HEARTBEAT every 20 s).
