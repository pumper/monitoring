# R5 - heplify on a multi-interface host

**Status: NOT YET EXECUTED.** Multi-NIC behaviour was UNVERIFIABLE during
implementation (docs/VERIFICATION.md V8: no root on the build host, no
multi-interface test machine). The results table is empty on purpose.

## Purpose

On a PBX host where FreeSWITCH uses several interfaces and addresses
(profile `internal`, profile `external`, dedicated gateway profiles with their
own bind IP and SIP port), verify that heplify:

- captures SIP of **every** sofia profile on every interface,
- captures nothing else (BPF limited to the SIP ports, HEP ports excluded),
- does not duplicate packets (for example the same packet on `any` and on a
  bridge or VLAN device),
- honours the optional `TRUNK_PEERS` restriction,
- works with `CAP_NET_RAW` only (no promiscuous mode).

## Preconditions

- A **test** host with at least two interfaces/addresses used by FreeSWITCH,
  never production.
- heplify installed with `deployments/heplify/install-heplify.sh`
  ([../install.md](../install.md)).
- `SIP_PORTS` in `/etc/heplify/heplify.env` lists the SIP port of **every**
  sofia profile. Get them read-only:

  ```bash
  fs_cli -x "sofia xmlstatus"
  fs_cli -x "sofia xmlstatus profile <name>"     # bind-url for each profile
  ss -lunpt | grep freeswitch
  ip -br addr
  ```

- Owner-supplied test calls over each profile (one through each trunk / bind
  address, plus one phone registration on `internal`). This project generates
  no traffic.

## Procedure

1. Record the rendered filter and device:

   ```bash
   jq '.socket[0] | {device, bpf_filter, promisc}' /etc/heplify/heplify.json
   ```

   The shipped template sets `device` from `HEPLIFY_DEVICE` (default `any`) and
   `promisc: false`. The BPF has the form
   `((udp or tcp) and (port A or port B ...) and not port 9061 and not port 9063)`,
   optionally `and (host ... or net ...)` for `TRUNK_PEERS`, plus a clause for
   non-first IP fragments.

2. Confirm capabilities:

   ```bash
   grep Cap /proc/$(systemctl show -p MainPID --value heplify)/status
   systemctl show -p AmbientCapabilities,CapabilityBoundingSet heplify
   ```

3. Reset counters by restarting heplify, then let the owner place exactly
   **N** calls per profile (record N and which profile/bind address each used).

4. Read heplify counters:

   ```bash
   curl -s http://127.0.0.1:9096/metrics | grep -E '^heplify_(sip_requests_total|packet_count|hep_sent_count|hep_dropped_count)'
   ```

5. On the server compare, per profile, the INVITEs the owner sent with:
   - sip-kpi: `sum by (gateway, direction) (increase(sipkpi_initial_invites_total[15m]))`
     (Grafana Explore on Prometheus, or "PBX SIP transactions" dashboard);
   - HOMER: search the test window in `https://homer.<domain>` and count dialogs
     per source/destination address;
   - duplicates: `sipkpi_retransmissions_total` should not jump compared with a
     single-NIC baseline; an exact duplicate on two devices shows up as a
     retransmission in sip-kpi and as doubled rows in HOMER.

6. Negative checks:
   - RTP must not be captured as SIP: `heplify_packet_count{type="rtp"}` should
     stay 0 with the shipped capture mode (`SIP`, `RTCP`).
   - HEP itself must not be re-captured: no traffic on 9061/9063 in HOMER.

7. If `TRUNK_PEERS` is used: place one call from a peer inside the list and one
   from outside; only the first must appear in HOMER and sip-kpi.

8. Variant (only if the counts above are wrong with `HEPLIFY_DEVICE=any`): set
   `HEPLIFY_DEVICE` to a single interface, re-render, restart, repeat. heplify's
   JSON `socket[]` array supports several devices (research-homer.md section 2),
   but the shipped template defines one socket; a multi-socket config is not
   part of this repository and would have to be written and tested here.

## Pass criteria

- For every profile: INVITEs seen by sip-kpi and dialogs in HOMER equal the
  calls the owner placed (no loss, no duplicates).
- No RTP, no HEP traffic captured.
- heplify runs with `CAP_NET_RAW` only; `heplify_hep_dropped_count` 0.

## Results (fill in; not yet executed)

Host interfaces / addresses: ____ ; `HEPLIFY_DEVICE` ____ ; `SIP_PORTS` ____ ;
`TRUNK_PEERS` ____ ; rendered BPF ____ ; date / operator ____ .

| Profile (bind IP:port) | Calls placed (owner) | INVITEs in sip-kpi | Dialogs in HOMER | Duplicates seen | Notes |
|---|---|---|---|---|---|
| | | | | | |
| | | | | | |
| | | | | | |

| Check | Result |
|---|---|
| Capabilities (CapEff) | |
| RTP packets captured | |
| HEP ports captured | |
| TRUNK_PEERS inside / outside behaviour | |
| heplify dropped / errors | |
| Verdict (PASS / FAIL) and notes | |
