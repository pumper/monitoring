# M0 Verification

Date: 2026-12-10. Verifier: implementation run of this repository.

Every claim from `Monitoring.MD` section 1 (F1-F8) and section 3 (V1-V9) is
listed with evidence and a verdict: **CONFIRMED**, **PARTLY CONFIRMED**,
**REFUTED** or **UNVERIFIABLE**. Evidence is one of: command output from the
live dev stack (read-only), a `file:line` in a pinned source tree, or a lab
measurement on throwaway containers.

Detailed HOMER/heplify research (sources, lab commands and raw outputs) is in
[`research-homer.md`](research-homer.md); this file summarizes it.

## Environment

| Item | Value |
|---|---|
| Host OS | Debian GNU/Linux 13 (trixie), kernel 6.12.111 |
| Go | go1.26.4 linux/amd64 |
| Docker / Compose | 29.9.1 / v5.6.0 |
| promtool | 3.5.0 (run from `prom/prometheus:v3.5.0`; no native binary) |
| golangci-lint | not installed natively (run through `go run` in CI) |
| tcpreplay / sipp | not installed |
| FreeSWITCH under test | live dev stack container `pbx-freeswitch`, `FreeSWITCH Version 1.11.4-release-44405182291-795228ad43` (git `795228ad43` = tag `v1.11.4`) |
| FreeSWITCH source | `github.com/signalwire/freeswitch` tag `v1.11.4`, shallow clone in `/tmp/fs-src/fs` |
| PBX repository | `PBX_REPO_DIR` default `../hostedpbx` **does not exist** on this host. The PBX repository is at `/home/mohsen/hosted-pbx-saas` (remote `pumper/hostedpbx`); it was used read-only with `PBX_REPO_DIR=/home/mohsen/hosted-pbx-saas`. |
| sudo | not available (no password); no host packet capture was run |

Access to the live stack was read-only: an ESL client of this repository
(`cmd/esl-capture`) subscribed to the 10 events of section 4.3 plus
`sofia::gateway_state`, and ran only allowlisted commands (`status`,
`show channels count`, `sofia status`, `sofia xmlstatus ...`). `fs_cli -x`
was used for the same read-only commands and for `version`.

Disclosure: the first 25-second test run of `esl-capture` against the live
stack included `reload mod_sofia` in its `-api` list, as a deliberate check of
the allowlist. `esl.Conn.Api` calls `CheckAllowed` before writing to the
socket, so the command was refused client-side and never sent (the same path
is proven at socket level by `TestNonAllowlistedCommandNeverSent`). `sofia
status` immediately afterwards showed all profiles `RUNNING` with unchanged
uptime. No control command reached FreeSWITCH. Future verification runs pass
only allowlisted commands.

Captured live events (149 events, of which 10 CHANNEL_HANGUP_COMPLETE, from
real calls placed by the owner during the capture window) are sanitized into
`tests/fixtures/esl/live_calls.jsonl` with `scripts/sanitize-fixtures.py`
(numbers, IPs, host name masked; credential-like headers removed).
Command outputs are in `tests/fixtures/commands/` (IPs and gateway users masked).

## Wrong or imprecise claims in the brief (prominent)

1. **`../hostedpbx` does not exist**; the PBX repository lives at `/home/mohsen/hosted-pbx-saas`. (environment)
2. **F3 is only PARTLY right.** `variable_call_uuid` is copied from the A-leg to the B-leg at originate time (`switch_ivr_originate.c:3096`), but FreeSWITCH **rewrites** `call_uuid` back to the channel's own uuid on ROUTING/RESET (`switch_core_state_machine.c:180,232`) and when a signal bond ends (`switch_ivr_bridge.c:1446`). Observed live: B-leg `1931bfa2` carried `call_uuid=5fb419e7` (shared) on CREATE/ANSWER but `call_uuid=1931bfa2` (its own) on CHANNEL_HANGUP and HANGUP_COMPLETE. The shared id is therefore **not stable over the life of a leg**. Decision: call_id is made sticky per leg in the normalizer (first value wins; a B-leg inherits the call_id of its validated parent).
3. **CHANNEL_OUTGOING carries no channel variables** (no `variable_*` at all, verified live). `variable_originator` is absent there; the parent is given by `Other-Type: originator` + `Other-Leg-Unique-ID`. Decision: normalizer uses that pair on CHANNEL_OUTGOING.
4. **F6: lifecycle events per bridged call are about 11, not 16-20**, with the subscription of section 4.3 (measured: CREATE x2, OUTGOING, ANSWER x2, BRIDGE, UNBRIDGE, HANGUP x2, HANGUP_COMPLETE x2; plus PROGRESS/PROGRESS_MEDIA when ringing/early media occur, up to about 15). That is about 1,100-1,500 events/s at 100 CPS. **Event sizes are larger than the brief implies**: HANGUP_COMPLETE averages 10.6 KB raw (max 13 KB), other channel events 3-10 KB; raw ESL volume is therefore about 75 KB per call (7.5 MB/s at 100 CPS) - the whitelist reduces this to about 1 KB per forwarded event.
5. **V2: `Session-Per-Sec` is the configured LIMIT (600), not the current rate.** The current rate is `Session-Per-Sec-Last`; peaks are `Session-Per-Sec-Max` / `Session-Per-Sec-FiveMin`. `Session-Peak-Max` / `Session-Peak-FiveMin` are concurrent-session peaks.
6. **V3: FreeSWITCH's `rtp_audio_in_mos` is not an E-model MOS.** It is `1 + 0.035R + 7e-6 R(R-60)(100-R)` where R = (received - flaws)/received x 100 and flaws include lost packets plus a consecutive-flaw penalty (`switch_rtp.c:1679-1684`). It is kept as "FS MOS" but this project computes its own E-model MOS (7.2).
7. **heplify-server cannot forward HEP** (no forward option in 1.60.11). The "second HEP destination for sip-kpi" must come from **heplify** itself (`-hs a,b` fans out to both), which V7 confirms.
8. **Messages discarded by heplify-server `DiscardMethod` are NOT counted** in its Prometheus metrics (dropped before the metrics stage). The brief's hope (S6) that "metrics still see those messages" is only met through **sip-kpi**, which receives its own copy from heplify.
9. **heplify `-dim` drops requests only, not their responses** (prefix match on the request line); a capture-side discard therefore still forwards `200 OK` to OPTIONS etc.
10. **Exact 72-hour retention is not a native heplify-server feature**: rotation is in whole days (`DBDropDays*`, run daily at 03:45). Decision: hourly partitions (`DBPartSip=1h`) + `DBDropDays=4` as a safety net + an external hourly pruning job in this project that drops HOMER partitions older than 72 h.
11. **V7(e) REFUTED: heplify 2.1.2 forwards double-CRLF keepalives** as HEP SIP packets; heplify-server does not store them but counts them in `heplify_packets_total{type="sip"}`. sip-kpi must ignore them (it does, see tests).
12. **heplify 2.1.2 exposes no kernel capture-drop counter** (`afpacketHandle.Stats()` is never called). Only HEP send-side drops (`heplify_hep_dropped_count`) are available. The capture-drop probe reports these and marks kernel drops "not available".
13. The default homer-app credential `admin/sipcapture` is no longer seeded (random bootstrap password or `HOMER_FORCE_PASSWORD`).

## F-list

| id | claim | evidence | verdict | decision |
|---|---|---|---|---|
| F1 | FS host networking; ESL 0.0.0.0:8021, ACL `lan`, shared password | `docker inspect pbx-freeswitch` → `NetworkMode=host`; PBX `docker-compose.dev.yml:458` and `docker/deployment/compose/docker-compose.production-like.yml` `network_mode: host`; `docker/freeswitch/conf/autoload_configs/event_socket.conf.xml` listen-ip 0.0.0.0, port 8021, `apply-inbound-acl=lan`, password `${FS_ESL_PASSWORD}`; `acl.conf.xml:5-10` lan = 127.0.0.1/32, 172.16/12, 10/8, 192.168/16; `ss -ltn` shows `0.0.0.0:8021`; connection from 127.0.0.1 authenticated (esl-capture run) | CONFIRMED | agent connects to 127.0.0.1:8021; password via env or 0600 file |
| F2 | FS 1.11.3 older, 1.11.4 current | `docker/freeswitch/Dockerfile:68` `FS_VERSION=1.11.4`; `fs_cli -x version` → 1.11.4 commit 795228ad43 = tag v1.11.4 | CONFIRMED (tested against 1.11.4) | record 1.11.4 |
| F3 | call_uuid shared, Unique-ID per leg, originator on B-leg | PBX `apps/realtime/internal/consumers/freeswitch_consumer.go:1390-1473` comments; FS `switch_ivr_originate.c:3096`, `switch_core_session.c:710`; live capture | PARTLY CONFIRMED (see wrong claim 2, 3) | sticky call_id; parent from originator or OUTGOING Other-Leg; never self |
| F4 | gateways, BYO trunks, media modes, codecs, `sip_gateway_name`, `pbx_cdr_egress_gateway`, `relay_call` | PBX `apps/config-generator/internal/domain/entities/gateway_relay.go:145-157` (`export relay_call=true`, `export pbx_cdr_egress_gateway`, `set bypass_media=true`); live: B-leg `variable_sip_gateway_name=trunk_...`, A-leg `variable_bypass_media=true` with **no** `rtp_audio_*` variables; relayed calls carry `rtp_audio_*`; codecs PCMA observed, profile inbound-codecs `PCMA,PCMU,G722,G729` | CONFIRMED (G722/G729 also offered by the profile; E-model parameters provided for PCMA/PCMU only) | `media_bypassed` from `bypass_media`, else false when RTP counters exist |
| F5 | no RTCP settings | repo `sip_profiles/*.xml` and live `/etc/freeswitch/sip_profiles/` contain no rtcp param; live HANGUP_COMPLETE `rtp_audio_rtcp_packet_count=0` | CONFIRMED | RTCP KPIs NULL; request R1 in pbx-requirements.md |
| F6 | ~16-20 events/call, ~14 SIP msgs/call | live capture (11 lifecycle events per bridged call without ringing) | REFUTED in detail (see wrong claim 4); SIP count UNVERIFIABLE (no host capture possible without root) | capacity planned for 4,000 events/s anyway (brief's requirement) |
| F7 | ESL reader must not block | design rule; PBX realtime consumer | CONFIRMED (design) | reader → bounded channel; drops counted |
| F8 | trunks and extensions share profile `internal` | live `sofia status`: profile `internal` (192.x:5060, `transport=udp,tcp`) carries 14 registrations and the BYO trunk gateway `internal::trunk_...`; carrier gateways on `external` (5080) and a dedicated `gw_<ip>_5080` profile | CONFIRMED | default storage discard OPTIONS, REGISTER, SUBSCRIBE, NOTIFY |

## V-list

### V1 ESL - CONFIRMED (timing semantics clarified)
- Connection from 127.0.0.1 with the ACL works (live).
- The 10 subscribed events are sufficient for the KPIs of section 7 except blocking before channel creation (V5).
- Variables present in live HANGUP_COMPLETE (name → example):
  `sip_term_status` (200, only on the leg that received the final response / BYE),
  `sip_invite_failure_status` (487 on cancelled B-legs), `sip_hangup_disposition`
  (`recv_bye`, `send_bye`, `send_cancel`, `recv_cancel`, `send_refuse`, `recv_refuse`),
  `originate_disposition` (`SUCCESS` on A-legs), `proto_specific_hangup_cause` (`sip:200`),
  `last_bridge_proto_specific_hangup_cause`, `sip_term_cause` (16), `hangup_cause`,
  `hangup_cause_q850`, `progresssec`, `progressmsec`, `progress_mediamsec`, `answermsec`,
  `waitmsec`, `billmsec`, `billsec`, `duration`, `mduration`, `start_uepoch`,
  `answer_uepoch`, `progress_uepoch`, `end_uepoch`, `sip_call_id`, `sip_from_tag`, `sip_to_tag`.
  Source: `switch_channel.c:4672-4821`, `sofia.c:1037-1099,1662,6683-6693`, `mod_sofia.c:539-639`, `switch_ivr_originate.c:391-4063`.
- Note: the `*msec` fields are relative to the leg's own creation time; `0` means "did not happen" (e.g. `answermsec=0` on a B-leg that was answered appears when the answer was immediate - live B-leg `1931bfa2` had `answermsec=0` and `billmsec=108880`). Decision: KPIs use the absolute `Caller-Channel-*-Time` / `*_uepoch` timestamps (µs) and treat `0` as null.
- Caller-profile timestamps are present on every channel event: `Caller-Channel-Created-Time`, `-Answered-Time`, `-Progress-Time`, `-Progress-Media-Time`, `-Hangup-Time`, `-Bridged-Time` (`switch_caller.c:434-448`).
- Channel variables (`variable_*`) are included in every subscribed CHANNEL_* event except CHANNEL_OUTGOING (`switch_channel.c:2768-2800`; verified live).

### V2 HEARTBEAT - CONFIRMED
Fields observed live: `Core-UUID, Event-Info, FreeSWITCH-Hostname, FreeSWITCH-IPv4, FreeSWITCH-Version, Idle-CPU, Max-Sessions, Session-Count, Session-Peak-FiveMin, Session-Peak-Max, Session-Per-Sec (limit), Session-Per-Sec-FiveMin, Session-Per-Sec-Last, Session-Per-Sec-Max, Session-Since-Startup, Up-Time, Uptime-msec`.
Interval: 20.0 s measured (5 consecutive deltas 19.99-20.02 s); default `event_heartbeat_interval = 20` (`switch_core.c:1816`). Live `switch.conf.xml`: `max-sessions=10000`, `sessions-per-second=600`.

### V3 RTP statistics - CONFIRMED
- Names (`switch_core_media.c:1871-1912`): `rtp_audio_in_{raw_bytes,media_bytes,packet_count,media_packet_count,skip_packet_count,jitter_packet_count,dtmf_packet_count,cng_packet_count,flush_packet_count,largest_jb_size,jitter_min_variance,jitter_max_variance,jitter_loss_rate,jitter_burst_rate,mean_interval,flaw_total,quality_percentage,mos}`, `rtp_audio_out_{raw_bytes,media_bytes,packet_count,media_packet_count,skip_packet_count,dtmf_packet_count,cng_packet_count}`, `rtp_audio_rtcp_{packet_count,octet_count}`.
- Set at hangup (`switch_core_state_machine.c:848`) → present in CHANNEL_HANGUP_COMPLETE.
- Present **without RTCP** for relayed calls (live: `in_packet_count=1291`, `in_jitter_loss_rate=0.06`, `in_mos=4.02`, `rtcp_packet_count=0`).
- **Absent** for bypassed calls (live: `bypass_media=true`, no `rtp_audio_*`).
- Semantics: `in_flaw_total` = lost packets (from sequence gaps) + consecutive-flaw penalty; `in_jitter_loss_rate`/`burst_rate` computed by `burstr_calculate` every 5 s from the loss histogram; `in_*_variance` are interarrival-time variance (ms²-like units, not RFC 3550 jitter). `in_mos`/`quality_percentage` see wrong claim 6. No SSRC-change counter exists. No per-packet delay.

### V4 Gateway state and read-only commands - CONFIRMED
- Event `CUSTOM sofia::gateway_state` (`mod_sofia.h:90`; fired from `sofia_reg.c:153-170`) with headers `Gateway, State, Ping-Status, Register-Network-IP, Register-Network-Port, Phrase, Status`. Observed live: `State=REGISTER → REGED`, `Ping-Status=UP` every re-register (300 s).
- `sofia xmlstatus` lists profiles, gateways, aliases with `name/type/data/state`.
- `sofia xmlstatus gateway <name>` gives `state` (registration: REGED/NOREG/FAILED/...), `status` (UP/DOWN from OPTIONS ping), `pingtime` (ms), `calls-in`, `calls-out`, `failed-calls-in`, `failed-calls-out`, `uptime-usec`, plus `username`/`password` presence (yes/no) - the parser does not decode those.
- `sofia xmlstatus profile <name>` gives `calls-in/out`, `failed-calls-in/out`, `registrations`, `bind-url`.
- `status`: sessions since startup, current, peak, last 5 min; sessions per second, limit, peaks; max sessions; idle CPU. `show channels count`: `N total.`.

### V5 Calls rejected by max-sessions / sps - CONFIRMED (no event)
`switch_core_session_request_uuid` returns NULL with "Throttle Error!" / "Over Session Limit!" before any channel exists (`switch_core_session.c:2419-2435`); sofia answers `503 Maximum Calls In Progress` (`sofia.c:2483,2608,2630,10517,11964`). No CHANNEL_* event is emitted. Decision: these rejections are only visible in the SIP layer (sip-kpi: 503 produced by the PBX to inbound INVITEs) and via `status` peaks.

### V6 SIP transport - CONFIRMED (UDP/TCP, TLS possible)
Live profiles bind `transport=udp,tcp`; no TLS parameters in live or repo profiles. The PBX allows a per-trunk transport (`trunk.go:499-541`, `;transport=<t>` / `register-transport`) and `docs/BYO_PBX_TRUNK.md:86` lists UDP, TCP or TLS. Today no TLS listener exists; if one is enabled later, that traffic is not capturable passively (documented in known limitations).

### V7 HOMER 7 / heplify - PARTLY CONFIRMED (several assumptions corrected; V7(e) REFUTED) (details: research-homer.md)
- Pinned: heplify **2.1.2** (`ghcr.io/sipcapture/heplify:2.1.2`, binary `heplify_linux_amd64` + `SHA256SUMS` on GitHub release), heplify-server **1.60.11** (`ghcr.io/sipcapture/heplify-server:1.60.11`), homer-app **1.5.28** (`ghcr.io/sipcapture/homer-app:1.5.28`). Official compose uses `postgres:11-alpine`; this project uses `postgres:17.6-alpine` for homer-db — compatibility verified only by running the HEP flow test in M4 (see PROGRESS).
- HEP transports: heplify `-nt udp|tcp|tls`; heplify-server `HEPAddr` (UDP), `HEPTCPAddr`, `HEPTLSAddr` (+`TLSCertFile`, `TLSKeyFile`, optional client CA). **No HEP authentication** (capture password not checked) → IP allowlist + TLS.
- Multiple destinations: `-hs a:9060,b:9060` mirrors to all (source; multi-destination not lab-tested).
- Modes: SIP, SIPDNS, SIPLOG, SIPRTCP (default), SIPRTP, DIAMETER, ...
- Filters: `-pr` port range (auto BPF), `-bpf` custom; dedup `-dd`.
- Metrics heplify-server: `heplify_packets_total{node_id,type}`, `heplify_packets_size`, `heplify_method_response{target_name,direction,node_id,response,method}`, `heplify_kpi_srd`/`heplify_kpi_rrd{target_name,node_id}`, `heplify_reason_isup_total`, `rtcp_*`, `rtcpxr_*`, `heplify_db_*`. No IP or Call-ID labels. `heplify_method_response` counts each Call-ID+CSeq+response once (retransmissions not double counted).
- Metrics heplify (local `-prometheus`): `heplify_packet_count{type}`, `heplify_sip_requests_total{method,carrier}`, `heplify_sip_responses_total{status_code,status_class,method,carrier}`, `heplify_hep_{sent,error,dropped}_count`.
- Storage partitions: `DBPartSip` 5m..24h; retention whole days (wrong claim 10).
- Correlation: Call-ID, `correlation_id` (X-CID / AlegIDs), `callid_b2b`.
- Deep link (from homer-ui source, not opened in a browser): `/search/result?<urlencoded JSON>=` with `{"timestamp":{"from":ms,"to":ms},"param":{"search":{"1_call":{"callid":["<id>"]}},"location":{},"transaction":{},"id":{},"timezone":{}}}`.
- Auth homer-app: internal users (random bootstrap password / `HOMER_FORCE_PASSWORD`), LDAP, OAuth2.
- Licenses: heplify, heplify-server, homer-app, homer-ui are **AGPL-3.0**. This project runs the unmodified upstream images/binaries and talks to them only over HEP, HTTP and Prometheus; it does not link, modify or redistribute modified versions. No license blocker (no STOP needed).
- (a) **`DiscardMethod`** (env `HEPLIFYSERVER_DISCARDMETHOD`) matches the CSeq method → requests **and** responses not stored. Finer NOTIFY filter: no config option; possible through the Lua script engine (`ScriptEnable`, `ScriptFolder`, `SetHEPField("ProtoType","0")`) - lab-tested to keep dialog/refer-type NOTIFY while dropping keep-alive. Implemented as optional, **OFF** by default (`deployments/server/homer/lua/notify-filter.lua`). Caveat: 200 OK to a NOTIFY has no Event header and cannot be filtered by event.
- (b) DiscardMethod-dropped messages are **not counted** in heplify-server metrics; Lua-dropped ones are counted in `heplify_packets_total` but not `heplify_method_response`. sip-kpi receives every message because heplify sends its own copy to sip-kpi.
- (c) Stored size (lab, postgres 11, call table incl. 13 indexes): **2,222 B/message** at 729 B average SIP size, **2,554 B/message** at 1,108 B → `stored ≈ raw SIP bytes + ~1.45 KB`. Empty hourly partition ≈ 112 KB.
- (d) Per-method volume on the live stack: UNVERIFIABLE by capture (no root for tcpdump). From configuration: 14 registered phones, registration expiry 60-3600 s observed (`EXPSECS`), `manage-presence=true` (SUBSCRIBE/NOTIFY BLF/MWI active), gateway OPTIONS ping 30 s and REGISTER 300 s per gateway. Estimate for a production node with N phones: REGISTER ≈ 2N/expires (with 401 challenge: request+401+request+200 = 4 messages per refresh), NOTIFY/SUBSCRIBE dominated by BLF (each state change × watchers). Recommendation: **keep PUBLISH and MESSAGE stored** (low volume, useful for troubleshooting); revisit after R3 measurement. Default list stays exactly OPTIONS, REGISTER, SUBSCRIBE, NOTIFY.
- (e) **REFUTED** for heplify (wrong claim 11); heplify-server does not store them.

### V8 native heplify with CAP_NET_RAW - CONFIRMED (multi-NIC behaviour UNVERIFIABLE here, runbook R5)
Image runs as uid 999 with `setcap cap_net_raw,cap_net_bind_service+ep`; lab capture worked without extra caps; promiscuous mode needs CAP_NET_ADMIN (not needed: traffic is addressed to the host). Upstream systemd example uses `AmbientCapabilities=CAP_NET_RAW CAP_NET_ADMIN ...`; this project uses `CAP_NET_RAW` only. Multi-interface: `-i any` (default) captures all interfaces; BPF built from the SIP ports of all profiles, e.g. for this dev host
`(udp or tcp) and (port 5060 or port 5080) and not port 9060` (profiles internal 5060, external 5080, gw_<ip> 5080). Optional peer restriction: `and (host 203.0.113.10 or net 198.51.100.0/24)`. Multi-NIC behaviour itself (R5) requires a real host: UNVERIFIABLE here.

### V9 Go libraries - CONFIRMED
| purpose | choice | version | license | notes |
|---|---|---|---|---|
| ESL | purpose-built `internal/esl` | - | this project | read deadlines, non-blocking handoff, command allowlist; avoids `fiorix/go-eventsocket` (unmaintained since 2018, no read deadlines) |
| Prometheus | `github.com/prometheus/client_golang` | v1.25.0 | Apache-2.0 | maintained |
| JetStream | `github.com/nats-io/nats.go` (`jetstream` pkg) | v1.56.0 | Apache-2.0 | maintained |
| PostgreSQL | `github.com/jackc/pgx/v5` | v5.13.0 | MIT | COPY support |
| Migrations | purpose-built embedded SQL runner with checksums (`internal/server/db/migrate.go`) | - | this project | avoids an extra dependency; append-only, checksummed |
| YAML | `gopkg.in/yaml.v3` | v3.0.1 | MIT/Apache-2.0 | archived upstream but stable; used for config only |
| goroutine leaks | `go.uber.org/goleak` | v1.3.0 | MIT | tests only |
| NATS server image | `nats:2.11.8-alpine` | 2.11.8 | Apache-2.0 | own instance (same image tag as the PBX uses, but a separate container, volume and network) |
