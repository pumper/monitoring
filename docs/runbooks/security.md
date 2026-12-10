# Runbook: SIP security (auth failures, unknown sources, scans)

> Read-only rule: the monitoring system never changes FreeSWITCH, its ACLs or
> any firewall on the PBX host. Blocking sources is a PBX operations decision.
>
> Thresholds in `alerts.yml` are **placeholders** (tune to SLA and baseline).

## Alerts

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `SIPAuthFailureFlood` | `sum(rate(sipkpi_source_events_total{category=~"resp_401\|resp_403\|resp_407"}[5m])) > 5` (401/403/407 sent by the PBX) | 5m | warning |
| `SIPUnknownSourceInvites` | `rate(sipkpi_unknown_source_invites_total[5m]) > 0.5` | 5m | warning |
| `SIPScanSpike` | discarded-method volume (`category="discarded_method"`) 5m rate > 3x the same hour yesterday and > 20/s | 10m | info |

## Meaning

All three come from **sip-kpi**, which receives every captured SIP message
(including OPTIONS, REGISTER, SUBSCRIBE, NOTIFY that HOMER does not store).

- `resp_401`/`resp_403`/`resp_407`: challenges or rejections **sent by the PBX**
  to a client, counted per client IP. A flood usually means REGISTER or INVITE
  brute force.
- unknown-source INVITE: an initial INVITE from an address that is neither a
  PBX address, nor a configured trunk peer (`peers` in `sip-kpi.yaml`), nor a
  client that recently registered successfully (learned from 2xx to REGISTER,
  remembered 2 h by default).
- discarded-method volume: OPTIONS/REGISTER/SUBSCRIBE/NOTIFY requests per source
  (not from the PBX itself). A spike vs. yesterday suggests a scanner.

Source IPs are never Prometheus labels; they are written to the PostgreSQL
table `sip_sources` (Top-N per category per window, kept 7 days by default).
sip-kpi never stores or logs `Authorization` / `Proxy-Authorization`.

## First checks

Dashboard: **PBX Security (scans, auth failures)** - "401/403/407 sent by PBX,
unknown-source INVITEs, discarded-method volume" and "Top sources (selected
range)" (variable `category`).

```sql
SELECT category, source_ip, sum(count) AS n FROM sip_sources
 WHERE window_start > now() - interval '1 hour'
 GROUP BY 1,2 ORDER BY 3 DESC LIMIT 30;
```

## Likely causes and actions

| Cause | Evidence | Action |
|---|---|---|
| Brute force on REGISTER | many `resp_401`/`resp_403` from few IPs | hand the source list to PBX operations (fail2ban / ACL / firewall is their decision) |
| Toll-fraud attempts | unknown-source INVITEs from foreign IPs | same; also check for answered calls from those sources in call search |
| Misconfigured phone | one internal IP with steady 401/403 | fix the device |
| New carrier/peer not configured | legitimate peer shows as unknown source | add it to `peers` in `deployments/server/sip-kpi.yaml`; restart `sip-kpi` |
| Scanner (OPTIONS) | discarded-method spike | PBX operations; informational |
| `pbx_addresses` incomplete | PBX's own traffic shows up as unknown | list every FreeSWITCH bind IP in `pbx_addresses` |

If the optional capture-side discard is active on the PBX host
(`HEPLIFY_CAPTURE_DISCARD_METHODS`), the discarded requests never reach sip-kpi
and these detections are weaker; see runbook R3.
