# Phase 2: deferred items

Things that are **not implemented** in this repository (checked against the
code), with why they matter. Nothing here is required for the current system to
run.

## Done in Phase 2

- **Per-slot jitter.** `jitter_ms` is a slot histogram (`internal/kpi/slot.go`)
  and the capacity report fills `jitter_ms`, both from the root of FreeSWITCH's
  interarrival variance in ms^2 (RMS jitter of the worse leg per call; see
  `docs/kpi-catalog.md`). Prometheus gets `pbx_call_jitter_ms`, and the Media
  dashboard has P50/P95/P99 and per-slot mean panels. Tested in
  `TestJitterRMSAndSlotAggregation`.

- **Retransmission rate per slot.** sip-kpi writes per-window totals (all SIP
  messages, retransmissions, duplicate finals, timeouts) to `sip_kpi_windows`
  (migration 0004); the capacity report's `retransmission_pct` is
  retransmissions / all call-signaling messages (INVITE, ACK, BYE, CANCEL, UPDATE,
  PRACK, REFER, INFO, MESSAGE) inside the slot, null when sip-kpi wrote nothing.
  OPTIONS/REGISTER/SUBSCRIBE/NOTIFY are left out of these totals (an unanswered
  trunk ping is retransmitted by design and swamped the rate with no calls
  running); Prometheus still counts every method. Tested in `TestTransactionKPIs` and `TestBuildPointsSIPWindows`.
- **RTCP in the capacity report.** The heplify BPF only matched SIP ports, so
  RTCP never left the PBX host even with `capture_mode: RTCP`. The rendered BPF
  now also matches RTCP in the kernel (RTP port range, version 2, packet type
  200-204; RTP media is not captured; `CAPTURE_RTCP=false` turns it off). sip-kpi
  parses HEP type 5 SR/RR report blocks and the report shows `rtcp_loss_pct`,
  `rtcp_loss_max_pct` and `rtcp_reports`. Tested in `TestRTCPReportsCountedPerWindow`
  and `deployments/heplify/render_test.go`. **Verified live (2026-12-12)**: one test call
  gave 79 RTCP packets from heplify, 79 rows in HOMER `hep_proto_5_default` and
  58 report blocks in `sip_kpi_windows` (loss max 3.1 %, a single call).
  RTCP jitter is stored in RTP timestamp units (`rtcp_jitter_*`) and not reported,
  because the codec clock rate is not known to sip-kpi.
- **E-model for other codecs.** A codec without parameters is no longer scored
  with G.711 values: its legs have `rated: false` and are left out of worst MOS/R.
  Parameters for G.722/G.729 come from `media.codecs` (Ie and Bpl per codec).
  **No values are shipped**: ITU-T G.113 could not be fetched while writing this
  (the ITU server returned a login page), and Ie/Bpl depend on codec bit rate and
  loss concealment. The owner takes them from G.113 (and G.107.1 for wideband
  G.722, which is on a different scale than the narrowband E-model used here).

## Media

- **Packet-level RTP and one-way delay.** No RTP capture (heplify capture modes
  exclude RTP). One-way delay and per-packet relay delay are not measured
  (`one_way_delay_measured` is always false in `internal/kpi/media.go`).
- **SSRC-change detection.** FreeSWITCH exposes no counter (VERIFICATION.md V3).

## SIP layer

- **Kernel capture-drop counter.** heplify 2.1.2 does not export it
  (VERIFICATION.md wrong claim 12); would need a heplify change or a different
  probe (for example `/proc/net/packet` drop counters - not evaluated).
- **SIP over TLS visibility.** Would need a PBX-side HEP export
  ([pbx-requirements.md](pbx-requirements.md) R3).
- **Multi-socket heplify template.** The shipped `heplify.json.tmpl` defines one
  capture socket; multi-NIC hosts rely on `device: any` (runbook R5, not executed).

## Security hardening

- **Mutual TLS.** Not implemented for agent -> server (no client certificate
  option in `internal/agent/sender/sender.go`) or for HEP to sip-kpi (no
  client-CA option in `cmd/sip-kpi/main.go`). heplify-server has client-cert
  options that are not configured. See [tls-auth.md](tls-auth.md).
- **TLS inside the server host.** Internal services use plain connections on
  internal docker networks (`sslmode=disable`, plain NATS).
- **API token tooling.** No script to create read-API tokens; API token file is
  read only at ingestion start (agent tokens reload every 10 s).
- **homer-app password in logs.** Upstream behaviour; residual risk documented
  in [known-limitations.md](known-limitations.md).
- **Privacy `hash` mode end to end.** The key secret is created and mounted
  into the processor; ingestion-side search in hash mode needs the secret
  added to the ingestion service and has not been exercised.

## Reliability and scale

- **Disk spool for the agent.** The queue is memory only (Monitoring.MD 4.6:
  "No disk spool in Phase 1"); events beyond the limits are dropped by priority
  and reported as gaps.
- **High availability / replicas.** Single instance of every server component.
  `JS_REPLICAS` exists (default 1) but there is no NATS cluster configuration
  in `nats/nats.conf`; PostgreSQL has no replica; no ingestion/processor scaling
  setup is provided.
- **Multi-host measurements.** A4 throughput was measured on a single host with
  loopback networking; R1-R5 on a real FreeSWITCH have not been executed.
- **Systemd limit tuning.** `CPUQuota` / `MemoryMax` of the agent and heplify
  units are untuned starting values pending runbook R3.

## Operations

- **Backup automation.** Only documented commands ([backup-restore.md](backup-restore.md)), no scheduled job.
- **Down-migrations.** Migrations are append-only; rollback of a schema change
  requires a database restore ([upgrade.md](upgrade.md)).
- **Grafana users/roles provisioning.** Only the admin user is provisioned.
