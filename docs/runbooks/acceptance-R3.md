# R3 - Overhead on the PBX host

**Status: NOT YET EXECUTED.** No FreeSWITCH test instance with owner-supplied
load was available, and the implementation host had no root/sudo for packet
capture (docs/PROGRESS.md, Phase 0). No overhead figure in this repository is
measured on a PBX host. The tables below are empty on purpose.

## Purpose

Measure, at the target load, the cost of monitoring on the PBX host:

1. FreeSWITCH CPU and RSS **with and without the agent** and **with and
   without heplify**.
2. heplify capture-drop rate.
3. heplify CPU and HEP bandwidth **with and without the optional capture-side
   discard** (`HEPLIFY_CAPTURE_DISCARD_METHODS` in `heplify.env`).

The results are also the input for tuning the systemd limits
(`CPUQuota`, `MemoryMax`) of `monitoring-agent.service` and `heplify.service`,
which currently carry untuned values (50 % / 512M each).

## Preconditions

- A **test** FreeSWITCH host with production-like hardware, never production.
- Agent and heplify installed ([../install.md](../install.md)).
- The owner supplies a constant load at the target rate (Monitoring.MD F6:
  100 CPS sustained; 3,000 to 5,000 concurrent calls) from outside this project,
  for example via the gateway relay. This project generates no traffic.
  Each phase below needs the **same** load profile.
- `sysstat` installed (`pidstat`, `sar`), `jq`, `curl`.
- Note that extension traffic (REGISTER, SUBSCRIBE, NOTIFY, OPTIONS from
  phones) shares the profile `internal` (VERIFICATION.md F8). Run R3 with the
  same phone population as production, or record that it differs.

## Measurement commands

```bash
FS_PID=$(pidof freeswitch)
AG_PID=$(systemctl show -p MainPID --value monitoring-agent)
HP_PID=$(systemctl show -p MainPID --value heplify)

# CPU % and RSS every 10 s for 10 min (60 samples)
pidstat -u -r -h -p $FS_PID 10 60 > fs-<phase>.txt
pidstat -u -r -h -p $AG_PID,$HP_PID 10 60 > mon-<phase>.txt

# Alternative without sysstat: utime+stime (clock ticks) and RSS from /proc
awk '{print $14+$15}' /proc/$FS_PID/stat; grep VmRSS /proc/$FS_PID/status

# systemd accounting per unit
systemctl show -p CPUUsageNSec,MemoryCurrent,MemoryPeak monitoring-agent heplify
```

heplify local metrics (enabled by the shipped template on `127.0.0.1:9096`):

```bash
curl -s http://127.0.0.1:9096/metrics | grep -E '^heplify_(hep_sent_count|hep_error_count|hep_dropped_count|packet_count|hep_queue_size)'
```

HEP bandwidth leaving the PBX host towards the monitoring server (ports 9061
and 9063, HEP over TLS). Two options:

```bash
# a) interface counters during a phase (includes all traffic; use when HEP dominates the delta)
sar -n DEV 10 60 > net-<phase>.txt

# b) per-port byte counters with nftables (exact; needs root; remove afterwards)
nft add table inet r3
nft add chain inet r3 out '{ type filter hook output priority 0; }'
nft add rule inet r3 out tcp dport 9061 counter
nft add rule inet r3 out tcp dport 9063 counter
nft list table inet r3          # read bytes at start and end of the phase
nft delete table inet r3
```

Agent self-reported drops (also forwarded to the server as
`monitoring_heplify_hep_dropped`):

```bash
curl -s http://127.0.0.1:9781/healthz | jq '{heplify_drops,dropped,reader_drops}'
```

## Procedure

Keep the owner's load constant. Each phase lasts 10 minutes after a 2-minute
settle period.

| Phase | monitoring-agent | heplify | capture discard |
|---|---|---|---|
| P0 | stopped | stopped | - |
| P1 | running | stopped | - |
| P2 | stopped | running | empty (default) |
| P3 | running | running | empty (default) |
| P4 | running | running | `OPTIONS,REGISTER,SUBSCRIBE,NOTIFY` |

```bash
systemctl stop monitoring-agent heplify          # P0
systemctl start monitoring-agent                 # P1
systemctl stop monitoring-agent; systemctl start heplify   # P2
systemctl start monitoring-agent                 # P3
```

P4: edit `/etc/heplify/heplify.env`, set
`HEPLIFY_CAPTURE_DISCARD_METHODS="OPTIONS,REGISTER,SUBSCRIBE,NOTIFY"`,
re-render and restart:

```bash
/path/to/release/heplify/render-heplify-config.sh /etc/heplify/heplify.env /path/to/release/heplify/heplify.json.tmpl > /etc/heplify/heplify.json
systemctl restart heplify
```

Afterwards set the variable back to `""`, re-render and restart.

Capture-drop rate: read `heplify_hep_dropped_count` and `heplify_hep_error_count`
at the start and end of P3 and P4; rate = delta / (delta of
`heplify_hep_sent_count` + delta of drops). heplify 2.1.2 exposes **no kernel
capture-drop counter** (VERIFICATION.md wrong claim 12), so packets the kernel
drops before heplify sees them are not measurable this way; record this
limitation with the result. As a cross-check compare the number of INVITEs the
owner sent with `heplify_packet_count{type="sip"}` and with the
sip-kpi counter `sipkpi_initial_invites_total` on the server.

What P4 costs (V7, research-homer.md section 2): heplify 2.1.2 `discard_methods`
drops **requests only** (prefix match); responses such as `200 OK` to OPTIONS
are still sent. With the discard active, sip-kpi no longer sees the dropped
requests, so these stop working: OPTIONS RTT (`sipkpi_options_rtt_ms`),
REGISTER-based detections (401/403/407 per source are still counted from the
responses, but REGISTER scan volume and "known client" learning from REGISTER
are affected), and discarded-method volume per source on the Security
dashboard. Record which detections the owner accepts losing.

## Pass criteria

Thresholds are the owner's decision; none is defined in this repository.
Suggested reading: the FreeSWITCH CPU and RSS difference P3 - P0 is small
compared with the host headroom; heplify drop rate is 0 at target load;
agent and heplify stay below their `CPUQuota` / `MemoryMax`.

## Results (fill in; not yet executed)

Load (owner): CPS ____ , concurrent ____ , AHT ____ s, phones registered ____ ,
FreeSWITCH version ____ , host CPU model / cores / RAM ____ , date ____ .

| Phase | FS CPU % (avg / max) | FS RSS (MiB) | Agent CPU % / RSS | heplify CPU % / RSS | HEP bytes/s (9061 + 9063) | heplify sent / dropped / errors (delta) | Agent drops / reader_drops |
|---|---|---|---|---|---|---|---|
| P0 | | | - | - | - | - | - |
| P1 | | | | - | - | - | |
| P2 | | | - | | | | - |
| P3 | | | | | | | |
| P4 | | | | | | | |

Derived:

| Quantity | Value |
|---|---|
| FS CPU overhead of agent (P1 - P0) | |
| FS CPU overhead of heplify (P2 - P0) | |
| FS CPU overhead of both (P3 - P0) | |
| FS RSS difference (P3 - P0) | |
| heplify capture-drop rate at target load (P3) | |
| heplify CPU saving with discard (P3 - P4) | |
| HEP bandwidth saving with discard (P3 - P4) | |
| Recommended `CPUQuota` / `MemoryMax` (agent, heplify) | |
| Verdict and notes | |
