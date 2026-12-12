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

## Media

- **RTCP-based KPIs.** The PBX now sends RTCP every 5 s
  ([pbx-requirements.md](pbx-requirements.md) R1, deployed and verified on live
  calls), so heplify captures it and HOMER/heplify-server store and display it.
  What this project still lacks: an RTCP parser of its own (sip-kpi ignores
  non-SIP HEP; `sipkpi_ignored_packets_total{reason="not_sip"}`) and RTCP fields
  in `kpi_slots`, so per-direction loss, jitter and round-trip time as the
  endpoints report them never reach the capacity report.
- **Packet-level RTP and one-way delay.** No RTP capture (heplify capture modes
  exclude RTP). One-way delay and per-packet relay delay are not measured
  (`one_way_delay_measured` is always false in `internal/kpi/media.go`).
- **E-model for other codecs.** Parameters exist only for PCMA and PCMU
  (`internal/kpi/emodel.go`); G722/G729 calls get no MOS.
- **SSRC-change detection.** FreeSWITCH exposes no counter (VERIFICATION.md V3).

## SIP layer

- **Retransmission rate per slot.** sip-kpi exposes it in Prometheus only; it
  is not written to `kpi_slots`, so the capacity report's `retransmission_pct`
  is null.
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
