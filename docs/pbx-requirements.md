# PBX-side requirements (optional)

The monitoring system makes **no change** to the PBX: it only reads ESL
(allowlisted read-only commands) and captures SIP passively. Everything below
needs a change on the PBX side. None is required for the system to run; the
dependent KPIs are shown as "not available" (null), never fabricated.

**Status (2026-12-12):** R1 and R2 were implemented in the `hosted-pbx-saas`
repository at the PBX owner's request (changes in the working tree, tests
pass). They are **not deployed** to any running FreeSWITCH: R1 needs a sofia
profile restart (drops calls on that profile), R2 only a `reloadxml`. Neither is
verified on live traffic yet; the verification steps are listed in each section.

## R1. Enable RTCP on the sofia profiles

**Implemented in the PBX repo, not deployed.** `rtcp-audio-interval-msec=5000`
added to `docker/freeswitch/conf/sip_profiles/internal.xml`, `external.xml` and to
the generated per-gateway profile template in
`apps/config-generator/internal/generator/xml/generator.go` (golden file
regenerated: exactly two added lines; the pinned hashes of the static profiles in
`gateway_relay_test.go` updated). The parameter name was **verified** in the
running FreeSWITCH's `mod_sofia.so` (`rtcp-audio-interval-msec`) and
`libfreeswitch` (`rtcp_audio_interval_msec`). Deploying needs the static files
copied into the `pbx_freeswitch_config` volume (`make fs-deploy` ships dialplan
files only) and `sofia profile <name> restart reloadxml` per profile, which drops
the calls on that profile; generated `gw_*` profiles pick it up when
config-generator regenerates and the profile restarts. Verify: after a test call
`rtp_audio_rtcp_packet_count` in HANGUP_COMPLETE is above 0, and HOMER shows RTCP
for the call.

- **Why:** the profiles have no RTCP settings, so FreeSWITCH neither sends nor
  expects RTCP (`rtp_audio_rtcp_packet_count=0` in live HANGUP_COMPLETE;
  VERIFICATION.md F5).
- **What it enables:** RTCP reports captured by heplify (already configured with
  capture mode `SIP`+`RTCP` and the RTP port range, `heplify.json.tmpl`) appear
  in HOMER's RTCP views and in heplify-server's `rtcp_*` metrics: per-direction
  loss, jitter and round-trip time as reported by the endpoints, including the
  far-end view. RTCP round-trip time is the only passive source of a delay
  figure; this project does **not** parse RTCP itself (sip-kpi ignores non-SIP
  HEP), so using it beyond HOMER/heplify-server metrics would also need work
  here ([phase2.md](phase2.md)).
- **Risk:** more packets on the RTP path and for heplify to capture (CPU and HEP
  bandwidth on the PBX host; re-run runbook R3); some peers send or expect
  RTCP differently; a profile change needs a profile restart, which drops calls
  on that profile.
- **Suggested change:** in each relevant sofia profile, the FreeSWITCH RTCP
  parameters `rtcp-audio-interval-msec` (e.g. `5000`) - and, for bypassed or
  passthrough cases, `rtcp-passthru` - or the per-call channel variable
  `rtcp_audio_interval_msec`. Parameter names are FreeSWITCH documentation
  names, **not verified in this repository**; verify them against the
  FreeSWITCH 1.11.4 source/docs before use.
- **Optional:** yes. Media KPIs today come from FreeSWITCH's per-leg RTP counters
  and do not need RTCP.

## R2. Correlation header between legs (X-CID or similar)

**Implemented in the PBX repo, not deployed.** One guarded extension
`export_sip_xcid` (`continue="true"`) in `docker/freeswitch/conf/dialplan/public.xml`
and `default.xml` exports `nolocal:sip_h_X-CID=${sip_call_id}` once per call
(`xcid_exported` guard, as `call_uuid_exported`), so every bridge from the
channel carries it, with no change to the generated dialplan or its golden
tests. The monitoring side is configured: `HEPLIFYSERVER_ALEGIDS=X-CID` in
`deployments/server/docker-compose.yml`; heplify-server then uses the header
value as the correlation id (`decoder/sip.go`), so both legs share one id.
Deploy with `make fs-deploy` (reloadxml, no call drop). Limits: bridges that
FreeSWITCH originates itself (mod_callcenter agent legs, bulk-call originates)
may not inherit the exported variable; not verified. **Verify before relying on
it:** place a call and confirm the b-leg INVITE contains `X-CID: <a-leg
Call-ID>` and that HOMER groups both legs.

- **Why:** HOMER correlates the legs of a call by Call-ID, by
  `correlation_id` (from an X-CID header or configured `AlegIDs`), or by the
  `_b2b-1` Call-ID suffix convention (VERIFICATION.md V7; research-homer.md
  section 4). FreeSWITCH B-legs get their own Call-ID, so HOMER does not link
  A-leg and B-leg dialogs by itself.
- **What it enables:** one-click display of both legs of a call in HOMER's call
  ladder. Today the monitoring database already links legs through ESL
  (`calls.sip_call_ids` holds the SIP Call-IDs of all legs), and the Grafana
  call detail / API deep link searches HOMER for **all** of them, so this is a
  convenience, not a gap in the data.
- **Risk:** an extra SIP header leaves the PBX towards carriers and customer
  PBXs (information disclosure of internal ids; some peers reject unknown
  headers rarely); dialplan change.
- **Suggested change:** on B-legs, export the A-leg's SIP Call-ID as a custom
  header, e.g. in the dialplan before bridging:
  `<action application="export" data="sip_h_X-CID=${sip_call_id}"/>`
  (FreeSWITCH `sip_h_` convention; **not tested here**), and limit it to
  carrier/internal legs if disclosure is a concern. On the HOMER side,
  heplify-server's `AlegIDs` setting must name that header (not configured in
  `docker-compose.yml`; would be `HEPLIFYSERVER_ALEGIDS` in the env form -
  not verified).
- **Optional:** yes.

## R3. Do not move monitored trunks to SIP over TLS (or provide another tap)

- **Why:** the PBX allows TLS per trunk (VERIFICATION.md V6); passive capture
  cannot decode TLS.
- **What it enables:** keeping HOMER and sip-kpi coverage of those trunks.
- **Risk / alternative:** if TLS is required, SIP visibility for that trunk is
  lost. An alternative would be FreeSWITCH's own HEP export (`sofia` capture to
  a HEP server), which sends decrypted SIP from inside FreeSWITCH; that is a
  PBX configuration change with its own CPU cost and is **not evaluated** in
  this repository.
- **Optional:** yes (only relevant if TLS trunks are introduced).

## R4. Keep the test-traffic marker on test calls

- **Why:** test traffic is recognized by a channel variable
  (`test_traffic_vars`, default `relay_call`), which the PBX relay feature
  already exports (`relay_call=true`, VERIFICATION.md F4).
- **What it enables:** separating test from production KPIs
  ([test-traffic.md](test-traffic.md)).
- **Risk:** none for the existing marker. For other test sources, the PBX would
  have to set a variable such as `relay_call=true` (or another name added to
  `test_traffic_vars`) on those calls - a dialplan change.
- **Optional:** already in place for the relay feature; no change needed.

## Not requested

- No ESL setting changes: the agent uses the existing event socket on
  `127.0.0.1:8021` with the existing ACL and password (VERIFICATION.md F1).
- No extra dialplan variables are needed for the KPIs implemented.
- No ACL changes.
