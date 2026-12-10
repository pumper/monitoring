# Runbook: heplify / HOMER / sip-kpi (SIP layer)

> Read-only rule: heplify only captures passively; the monitoring system never
> changes FreeSWITCH. Do not change sofia profiles or SIP settings from here.
>
> Thresholds in `alerts.yml` are **placeholders** (tune to SLA and baseline).

## Alerts

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `HeplifyCaptureDrops` | `increase(monitoring_heplify_hep_dropped[10m]) > 0` | 0m | warning |
| `SipKpiDrops` | `sum by (reason) (increase(sipkpi_dropped_total[10m])) > 0` | 0m | warning |
| `HomerNoSIP` | `sum(rate(heplify_packets_total{type="sip"}[10m])) == 0` | 15m | warning |

## Meaning

- **HeplifyCaptureDrops**: `monitoring_heplify_hep_dropped` is the sum of
  heplify's local counters `heplify_hep_dropped_count` and
  `heplify_hep_error_count`, scraped by the agent from `heplify.stats_url`
  (default `http://127.0.0.1:9096/metrics`) and carried in `agent_status`.
  These are **HEP send-side** drops/errors (queue full, buffer limit, transport
  failure). heplify 2.1.2 exports **no kernel capture-drop counter**
  (VERIFICATION.md wrong claim 12), so kernel-level loss is not visible here.
- **SipKpiDrops**: sip-kpi dropped data; `reason` is one of
  `transaction_table_full`, `source_table_full`, `topn_write_failed` (and its
  queue-full reason, if any). Transaction/source tables are bounded on purpose.
- **HomerNoSIP**: heplify-server receives no SIP at all. Capture, HEP/TLS path,
  firewall or heplify-server is broken - or there is genuinely no traffic.
  Note: with the default storage discard, OPTIONS/REGISTER/SUBSCRIBE/NOTIFY are
  not counted in heplify-server metrics (VERIFICATION.md wrong claim 8), so a
  host with only phone keepalives and no calls can trigger this.

## First checks

Dashboards: **Monitoring pipeline health** ("heplify HEP drops / sip-kpi
drops"), **PBX SIP transactions** ("HOMER ingest (heplify-server)"),
**PBX Overview** ("HOMER SIP msgs/s", "sip-kpi msgs/s").

PBX host:

```bash
systemctl status heplify
journalctl -u heplify --since "-30 min" -o cat | tail -50
curl -s http://127.0.0.1:9096/metrics | grep -E '^heplify_(hep_sent_count|hep_error_count|hep_dropped_count|hep_queue_size|hep_transport_connected|hep_reconnect_count|packet_count)'
jq '.socket[0] | {device,bpf_filter}' /etc/heplify/heplify.json
```

Server:

```bash
cd deployments/server
docker compose ps heplify-server sip-kpi homer-db
docker compose logs --since 30m heplify-server | tail -50
docker compose logs --since 30m sip-kpi | tail -50
```

Ports: heplify-server HEP/TLS on 9061, sip-kpi HEP/TLS on 9063 (see
[../firewall.md](../firewall.md)).

## Likely causes and actions

| Cause | Evidence | Action |
|---|---|---|
| heplify not running | `systemctl status heplify` | check journal; `systemctl restart heplify` (does not affect FreeSWITCH) |
| TLS/certificate mismatch | `heplify_hep_transport_connected` 0, reconnects rising | `/etc/heplify/ca.pem` must be the CA of `hep_tls.crt`; `MONITORING_HEP_HOST` must match the certificate name |
| Firewall blocks 9061/9063 | transport not connected | open the HEP ports **only** to the PBX addresses ([../firewall.md](../firewall.md)) |
| Server side slow / down | heplify queue grows, drops | `docker compose start heplify-server sip-kpi`; check `homer-db` ([disk.md](disk.md)) |
| Wrong ports in BPF | no SIP captured although calls exist | `SIP_PORTS` in `/etc/heplify/heplify.env` must list every sofia profile port; re-render with `render-heplify-config.sh` and restart heplify |
| heplify CPU limited | drops at peak load | measure with runbook R3 before raising `CPUQuota`; consider the optional capture-side discard (R3 documents what it costs) |
| sip-kpi tables full | `SipKpiDrops{reason="transaction_table_full"\|"source_table_full"}` | usually a scan/flood ([security.md](security.md)); the limits are code defaults (200000 transactions, 100000 sources) |
| sip-kpi cannot write Top-N | `reason="topn_write_failed"` | check `postgres` ([pipeline.md](pipeline.md)) |
| SIP over TLS on a trunk | no SIP for that trunk | not capturable passively ([../known-limitations.md](../known-limitations.md)) |
