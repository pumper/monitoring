# Known limitations

Each item names what is affected and where the fact comes from.

## Calls rejected before a channel exists

When FreeSWITCH hits `max-sessions` or `sessions-per-second`, it answers
`503 Maximum Calls In Progress` before creating a channel; no CHANNEL_* event
is emitted (VERIFICATION.md V5). These calls are **invisible to ESL-based KPIs**
(bids, ABR, internal blocking). They are visible only in the SIP layer
(sip-kpi `sipkpi_responses_total{code="503",producer="pbx",direction="in"}`,
alert `PBXRejects503`) and indirectly in the HEARTBEAT/`status` peaks.

## SIP over TLS is not capturable

heplify captures passively; TLS-encrypted SIP cannot be decoded. Today the PBX
profiles bind `udp,tcp` only and no TLS listener exists (VERIFICATION.md V6),
but the PBX allows TLS per trunk. Any trunk moved to TLS disappears from HOMER
and sip-kpi.

## No RTCP

The PBX sofia profiles have no RTCP settings; FreeSWITCH neither sends nor
expects RTCP (`rtp_audio_rtcp_packet_count=0`, VERIFICATION.md F5). HOMER RTCP
views and heplify-server `rtcp_*` metrics stay empty. heplify is configured to
capture RTCP so it would work if the PBX enabled it
([pbx-requirements.md](pbx-requirements.md)).

## No packet-level RTP; one-way delay not measured

There is no RTP packet capture. Media KPIs come from FreeSWITCH's per-leg
counters at hangup (`rtp_audio_in_*`, VERIFICATION.md V3). Consequences:
- one-way delay and per-packet delay inside the relay are **not measured**
  (`one_way_delay_measured` is always false; `media.assumed_one_way_delay_ms`
  defaults to 0 and only feeds the E-model delay term);
- no SSRC-change counter exists in FreeSWITCH's statistics;
- jitter fields are FreeSWITCH's interarrival variance, not RFC 3550 jitter;
- statistics arrive only at hangup (long calls report late);
- FreeSWITCH's own `rtp_audio_in_mos` is not an E-model MOS; this project
  computes its own E-model MOS for PCMA/PCMU only.

## Jitter not aggregated per slot

Jitter is not aggregated into `kpi_slots` in Phase 1. The capacity report's
`jitter_ms` is always null and media capacity uses RTP loss and MOS P05 only
(`internal/report/capacity.go`). The retransmission rate is not in
`kpi_slots` either (sip-kpi is Prometheus only), so `retransmission_pct` in the
capacity report is null.

## Bypassed calls

Calls with media bypass (`bypass_media=true`, e.g. the gateway relay) have no
RTP statistics: FreeSWITCH is not in the media path. They are counted
separately ("Answered calls by media handling") and reported as "no RTP stats".

## Extension traffic is captured but not stored

Trunks and phones share the sofia profile `internal` (VERIFICATION.md F8).
heplify therefore captures phone traffic too. The storage discard at
heplify-server (`HOMER_DISCARD_METHODS`, default
`OPTIONS,REGISTER,SUBSCRIBE,NOTIFY`) drops those methods **and their responses**
(CSeq-based). They still travel over HEP and are counted by sip-kpi (sip-kpi
receives its own copy from heplify). heplify-server's Prometheus metrics do
**not** count discarded methods (VERIFICATION.md wrong claim 8).

What is not in HOMER as a result:
- no OPTIONS, REGISTER, SUBSCRIBE, NOTIFY;
- no presence, BLF or MWI traffic;
- **no registration troubleshooting** of phones or of registering trunks in
  HOMER. Counters and 401/403/407 detection remain in sip-kpi, gateway
  registration state comes from `sofia xmlstatus`;
- **transfer progress NOTIFY** (REFER `Event: refer` notifications) is not
  retained, while REFER itself is. An optional Lua filter can keep `Event: refer`
  NOTIFYs (OFF by default; their `200 OK` responses cannot be filtered by event)
  - see [config-reference.md](config-reference.md) section 7.

Call search and the call ladder for INVITE dialogs are otherwise unaffected.
To change the list, set `HOMER_DISCARD_METHODS` in `deployments/server/.env`
and run `docker compose up -d heplify-server sip-kpi`.

## SIP retained for 72 hours only

Raw SIP in HOMER is kept `HOMER_RETENTION_HOURS` (default 72) by the hourly
`homer-pruner`. Older calls show "SIP not retained" in call detail instead of a
HOMER link. KPIs and call records in the monitoring database are kept much
longer (legs 90 days, 5-min KPI slots 13 months by default).

## Agent buffering is memory only

No disk spool. Events beyond the queue limits (default 200000 events /
256 MiB) are dropped by priority and reported as gaps; events still queued when
the agent stops are lost after a short final flush.

## Kernel capture drops not visible

heplify 2.1.2 exports no kernel capture-drop counter; only HEP send-side drops
and errors are reported (VERIFICATION.md wrong claim 12). heplify 2.1.2 also
forwards double-CRLF keepalives as SIP packets; sip-kpi ignores them, and
heplify-server counts them in `heplify_packets_total{type="sip"}` without
storing them (wrong claim 11).

## HOMER deep link not browser-tested

The HOMER search deep-link format comes from homer-ui source; it was not opened
in a browser during verification (VERIFICATION.md V7, research-homer.md
section 4: "PARTLY").

## Residual risk: homer-app logs the database password

homer-app 1.5.28 logs its database connection string at start
("CONNECT to DB ROOT STRING"), **including the password** (docs/PROGRESS.md,
M4). Anyone with access to `docker compose logs homer-app` or the Docker log
files (`json-file` driver, 5 x 50 MB rotation) can read the HOMER DB password.
Mitigation: restrict Docker/log access on the server; the HOMER DB is on an
internal network only.

## REGISTER credentials in memory

REGISTER digest credentials of phones are not stored in HOMER (REGISTER is
discarded), but they travel over HEP/TLS and are present in the memory of
heplify-server and sip-kpi. sip-kpi never copies `Authorization` /
`Proxy-Authorization` out of the packet and never stores or logs them.

## Measurements from a single host

The A4 throughput figures in [PROGRESS.md](PROGRESS.md) (4,000 events/s
sustained with 0 drops; 60 s outage at 2,000 events/s recovered without losing
HANGUP_COMPLETE) were measured with the agent, server and PostgreSQL on **one
16-core host** with loopback networking. Real network latency, TLS over WAN
and a separate server were not part of the test. The manual tests R1-R5 have
not been executed, so there is **no measured overhead on a PBX host**.

## Other

- E-model parameters exist only for PCMA/PCMU; the profiles also offer G722
  and G729 (VERIFICATION.md F4).
- HOMER PostgreSQL 17.6 is newer than the official compose (11); compatibility
  was verified only through the HEP flow test and the smoke test.
- Per-method SIP volume on a production node was not measured
  (VERIFICATION.md V7(d)); disk sizing for HOMER uses the lab figure of about
  2.2-2.6 KB stored per message including indexes (research-homer.md section 5).
