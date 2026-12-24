# KPI catalog

The definitions below come from the code:

- `internal/kpi/call.go` (`BuildCall`)
- `internal/kpi/slot.go` (`AddCall`, `Derive`)
- `internal/kpi/aggregate.go`
- `internal/kpi/media.go`
- `internal/kpi/emodel.go`
- `internal/sipkpi`
- `internal/server/processor/metrics.go`

Configuration is in `config/kpi.yaml`. **The owner must review the cause and
code mappings in that file. All thresholds in it are placeholders.**

General rules:

- **null, never 0.** A ratio whose denominator is zero is `nil` (shown as "not
  available"). A missing input is absent, never invented.
- **Slots.** Slots are UTC-aligned. The base slot is `slots.base_seconds: 300`.
  Roll-ups are `slots.rollups: [900, 3600, 86400]`. A roll-up must be a
  multiple of the base and must divide one day. Late events are accepted for
  `slots.late_window: 10m`; slot rows are upserted and re-finalized
  idempotently.
- **Slot keys.** Each call is added to all 16 combinations of
  {specific value, `*`} for in-gateway, out-gateway, call type and destination
  group. Dashboards therefore read totals directly and never average ratios.
  The key also contains `node_id` and `traffic_class`.
- **Traffic class.** A call is `production`, `test_run` (test traffic inside a
  registered test run) or `test_excluded` (test traffic outside any run). A
  call is test traffic when any leg has a variable listed in
  `test_traffic_vars` that is true (default `relay_call`). Production KPIs use
  `traffic_class="production"` (recording rules filter on it).
- **Counter attribution.** Counters are attributed to the slot that contains
  the call start (A-leg creation, or B-leg creation when there is no A-leg).
  Occupancy is split across every slot the call spans.
- **Two outputs.** Each finalized call updates `kpi_slots` in PostgreSQL (exact
  per-slot values) and Prometheus counters/histograms `pbx_*`. The Prometheus
  values are added once per call, at its first finalization. Recording rules
  in `deployments/server/prometheus/rules/recording.yml` compute the ratios
  from counter rates.

## 1. Call model (source: L1, ESL)

| Term | Rule (code) |
|---|---|
| Leg | One FreeSWITCH channel (`Unique-ID`). |
| Call | All legs with the same `call_id` (see [event-schema.md](event-schema.md)). |
| A-leg | First leg with role `a_leg`; otherwise the earliest leg with no parent that is not `b_leg`. |
| B-legs | Legs with role `b_leg`, or whose parent is the A-leg. |
| Decisive B-leg | The answered B-leg, else the last created B-leg. All B-leg KPIs use it. |
| **Bid** | A-leg with `Call-Direction=inbound` that came from a trunk: it has `variable_sip_gateway` (registering gateway), or a configured `trunks.peers` CIDR matches its remote IP, or its sofia profile matches `trunks.inbound_profiles` (default `external`, `gw_*`). |
| **Seizure** | Decisive B-leg with `variable_sip_gateway_name` set (INVITE sent on an outbound gateway). |
| **Answer** | Decisive B-leg answered (`Caller-Channel-Answered-Time`). For a call without a B-leg: the A-leg answered by the PBX itself. |
| Call type | `transit` (bid and seizure), `inbound` (bid only), `outbound` (seizure only), `internal` (A-leg plus non-gateway B-leg), `inbound_local` (inbound A-leg only, e.g. IVR or voicemail), `unknown`. |

Assumption: the trunk-facing profiles and peers in `config/kpi.yaml` describe
the installation correctly. The verified fact that trunks and extensions share
the profile `internal` (VERIFICATION F8) means that a BYO trunk on `internal`
is a bid only if it is listed in `trunks.peers` or carries
`variable_sip_gateway`.

## 2. Traffic and ratios (source: L1)

| KPI | Formula (per slot) | Notes / limits |
|---|---|---|
| CPS in, average | `bids / slot_seconds` | |
| CPS in, peak | max of the per-second bid counts in the slot (`CPSIn[]`) | Per-second arrays are merged by offset in roll-ups, so the peak stays exact. |
| CPS out, average / peak | same, with `seizures`; second = B-leg creation | |
| **ABR** | `100 x bids_answered / bids` | |
| **ASR** | `100 x seizures_answered / seizures` | |
| **SER** (RFC 6076) | `100 x invites_200 / (invites - invites_3xx)` | `invites` = seizures; the code is the final SIP code of the decisive B-leg. |
| **SEER** | `100 x invites with final 200, 480, 486, 600 or 603 / (invites - invites_3xx)` | The code list is fixed in `slot.go`. |
| **ISA** | `100 x invites with final 408, 500, 503 or 504 / invites` | The code list is fixed in `slot.go`. |
| **NER** | `100 x ner_effective / seizures`, where `ner_effective` = seizures whose final code is in any `ner` category | Categories from `config/kpi.yaml`: `answer [200]`, `user_busy [486, 600]`, `ring_no_answer [480, 408]`, `terminal_reject [403, 404, 484, 485, 603, 604, 410]`. A code may be in only one category (config load fails otherwise). The 408 entry is kept unconditionally; the "only when the callee was alerted" condition in the YAML comment is **not** applied in code. |
| **Forwarding ratio** | `forwarded / eligible` (fraction, not %) | Eligible: an A-leg that got at least one B-leg, or an A-leg without a B-leg that was not answered and whose hangup cause is not in `blocking.not_eligible_causes` (default `ORIGINATOR_CANCEL`, `NORMAL_CLEARING`). |
| **Internal blocking %** | `100 x blocked / eligible` | Blocked = eligible A-leg without a B-leg. |
| Blocking by reason | count per `block_reason` | Reason from the A-leg hangup cause via `blocking.reasons`: `capacity` (SWITCH_CONGESTION, NORMAL_CIRCUIT_CONGESTION, RESOURCE_UNAVAILABLE, OUTGOING_CALL_BARRED), `routing_failure` (NO_ROUTE_DESTINATION, UNALLOCATED_NUMBER, INVALID_NUMBER_FORMAT, EXCHANGE_ROUTING_ERROR, NO_ROUTE_TRANSIT_NET), `pbx_rejection` (CALL_REJECTED, FACILITY_REJECTED, INCOMING_CALL_BARRED, BEARERCAPABILITY_NOTAUTH, USER_BUSY); other causes go to `other`. |
| A-leg-only calls | counter `a_leg_only` | Counted explicitly. |
| Calls without A-leg | counter `no_a_leg` | For example API originates. |

Limit: calls rejected by FreeSWITCH **before a channel exists** (max-sessions
or sessions-per-second limit, `503 Maximum Calls In Progress`) produce no ESL
event (VERIFICATION V5). They are not bids and not blocked calls in L1. They
appear only in sip-kpi (a 503 produced by the PBX) and in the `status`
counters.

Prometheus: `pbx_calls_total{outcome}`, `pbx_bids_total`,
`pbx_bids_answered_total`, `pbx_seizures_total`,
`pbx_seizures_answered_total`, `pbx_invites_total{class=total|3xx|200|seer|isa|ner}`,
`pbx_forward_eligible_total`, `pbx_internal_blocked_total{reason}`. Recording
rules: `gateway:pbx_asr_percent:rate15m`, `node:pbx_asr_percent:rate15m`,
`node:pbx_abr_percent:rate15m`, `gateway:pbx_ner_percent:rate15m`,
`gateway:pbx_ser_percent:rate15m`, `gateway:pbx_isa_percent:rate15m`,
`node:pbx_internal_blocking_percent:rate15m`, `node:pbx_cps_in:rate1m`,
`node:pbx_cps_out:rate1m`.

## 3. Holding times (source: L1)

| KPI | Definition | Notes |
|---|---|---|
| **AHT** | mean of (decisive B-leg hangup − B-leg creation), in ms | B-leg creation is the outbound INVITE. **AHT is defined only for calls with a B-leg; calls that exist only as an A-leg have AHT = null.** Count in `aht_count`. |
| **ACT** | mean of (B-leg hangup − B-leg answer), in ms, answered calls only | Count in `act_count`. |
| Missing timestamps | counter `missing_timestamps` | B-leg complete but without a hangup time, or answered without an answer time. |

Histograms: `aht_s`, `act_s` (buckets 1 … 7200 s). Prometheus:
`pbx_holding_seconds{kind=aht|act}`.

## 4. Signaling delays (source: L1)

All delays come from the absolute `Caller-Channel-*-Time` timestamps (µs). A
value of `0` means "did not happen" and is treated as null.

| KPI | Definition | Notes |
|---|---|---|
| **D_Create** | B-leg `CHANNEL_OUTGOING` time (else B-leg creation) − A-leg creation | Includes SIP parsing and dialplan work in FreeSWITCH, not only network time. |
| **SRD** | earliest of B-leg progress / progress-media − B-leg creation. Without a B-leg: the same on the A-leg (PBX-generated provisional). | Session request delay as seen by FreeSWITCH. |
| **PDD** | earliest of (first provisional, answer) − B-leg creation (A-leg variant as above). | |
| **Answer delay** | B-leg answer − B-leg creation | |

Histograms use fixed, mergeable buckets (`DelayBucketsMs`, 1 ms … 120000 ms).
P50, P95 and P99 are linear interpolation inside the bucket, bounded by the
observed min and max. Prometheus: `pbx_signaling_delay_ms{kind=d_create|srd|pdd|answer}`;
recording rules `node:pbx_signaling_delay_ms:p50_15m|p95_15m|p99_15m`.

100 Trying, ACK and BYE delays are SIP-level KPIs; see section 8.

## 5. Response codes (source: L1)

| Field | Rule |
|---|---|
| **Final SIP code** | Decisive B-leg answered → 200. B-leg `sip_hangup_disposition=send_cancel` → 487, producer `pbx`. Else `sip_invite_failure_status`, then `sip_term_status`, then `proto_specific_hangup_cause` `sip:<n>` → producer `outbound_trunk` when the B-leg has a gateway, else `unknown`. Else the hangup cause mapped by `cause_to_sip`, producer `unknown`. Without a B-leg: A-leg answered → 200 / `pbx`; A-leg `recv_cancel` → 487 / `inbound_trunk`; A-leg `sip_term_status` → `pbx`; else `cause_to_sip` → `pbx`. |
| **Class** | `2xx`, `3xx`, `401/407`, `403`, `404`, `408`, `480`, `486`, `487`, `500`, `503`, `504`, `6xx`, `4xx-other`, `5xx-other`, `none` (no code). Fixed in `kpi.ResponseClass`. |
| **Producer** | `pbx`, `outbound_trunk`, `inbound_trunk`, `unknown`. |
| **Release party** | `callee` if the decisive B-leg disposition is `recv_bye`, `recv_refuse` or `recv_cancel`; else `caller` if the A-leg disposition is `recv_bye`, `recv_cancel` or `recv_refuse`; `pbx` if the A-leg sent BYE/refuse/CANCEL and there is no B-leg; `caller` if the B-leg disposition is `send_bye`/`send_cancel`; else `unknown`. |
| Hangup cause | cause of the decisive B-leg, else of the A-leg. |

Slot maps: `sip_code`, `resp_class`, `producer`, `release_party`,
`hangup_cause`, `producer_class`. Prometheus:
`pbx_final_responses_total{code_class,producer}`.

487 alone is not classified as user or network.

## 6. Erlang and occupancy (source: L1)

| KPI | Occupancy interval per call | Formula |
|---|---|---|
| **Erlang in** | A-leg creation → A-leg hangup, bids only | `occ_in_s / slot_seconds` |
| **Erlang out** | decisive B-leg creation → B-leg hangup, seizures only | `occ_out_s / slot_seconds` |
| **Erlang bridged** | decisive B-leg answer → B-leg hangup (A- and B-leg present) | `occ_bridged_s / slot_seconds` |

Occupancy is **split across slot boundaries**: a call that spans several slots
adds only the overlapping part to each of them (`Slot.AddOccupancy`). It is
never attributed in full to the start or end slot. When the hangup time is
missing, `CHANNEL_HANGUP_COMPLETE` time is used. The Prometheus counter
`pbx_occupancy_seconds_total{kind}` adds the whole call at finalization. Use
`kpi_slots` for slot-accurate Erlang.

The Traffic dashboard has a Little's law panel ("concurrent vs CPS x AHT").

## 7. Media (source: L1, relayed calls only)

Inputs are the `rtp_audio_*` variables of `CHANNEL_HANGUP_COMPLETE`
(VERIFICATION V3). They are present for relayed calls without RTCP, and
**absent for bypassed calls**.

| KPI | Definition | Notes |
|---|---|---|
| media_bypassed | true if any leg had `bypass_media=true` (or `proxy_media`); false only when RTP counters exist; otherwise absent | Bypassed calls are counted (`media_bypassed`) and have no RTP KPIs. Answered calls without stats are counted as `media_no_stats`. Bypassed share = `100 x media_bypassed / (media_bypassed + media_calls + media_no_stats)`. |
| Received packets | `rtp_in_media_packet_count` | per leg; A = received from the caller side, B = from the callee side |
| Lost | `rtp_in_flaw_total`, capped at received | **Approximation:** FreeSWITCH's flaw total = lost packets from sequence gaps **plus** a consecutive-flaw penalty. |
| Expected | received + lost | |
| **RTP loss %** (slot) | `100 x Σlost / Σexpected` per direction (`a`, `b`) | Prometheus `pbx_rtp_packets_total{dir,kind=expected|lost}`; rule `node:pbx_rtp_loss_percent:rate15m`; histogram `loss_pct` per leg. |
| Skipped | `rtp_in_skip_packet_count` (late or discarded) | counter `rtp_<dir>_skipped` |
| **System-added loss** A→B | `100 x (rxA − B.out_media_packets) / rxA`, with `rxA = A.in_media_packets − A.dtmf − A.cng` | **Approximation**: packets received on one leg against packets sent on the other. Positive = the relay sent fewer packets than it received. B→A is symmetric. The slot value is the mean over calls. |
| **R-factor / MOS** | ITU-T G.107 E-model, computed in the processor (`emodel.go`) | See below. |
| Worst MOS | lower of the two directions | histogram `mos`, Prometheus `pbx_call_mos` |
| MOS P05 | 5th percentile of the slot's `mos` histogram | |
| MOS below threshold % | `100 x mos_below_threshold / mos_calls` | The slot counter uses `media.mos_threshold` (default 3.5). The Prometheus recording rule `node:pbx_mos_below_3_5_percent:rate15m` uses the fixed `le="3.5"` histogram bucket. |
| FS MOS | `rtp_audio_in_mos`, kept for reference only | **FreeSWITCH's `in_mos` is NOT an E-model MOS.** It is `1 + 0.035R + 7e-6 R(R−60)(100−R)` with R = (received − flaws)/received x 100 (VERIFICATION, wrong claim 6). |

E-model as implemented:

- `R = (Ro − Is) − Id − Ie,eff`, with `Ro − Is = 93.2` and `A = 0`.
- `Ie,eff = Ie + (95 − Ie) x Ppl / (Ppl / BurstR + Bpl)`, with Ppl = loss %.
  BurstR = FreeSWITCH `in_jitter_burst_rate` when > 1, else 1.
- `Id = 0.024 Ta + 0.11 (Ta − 177.3) H(Ta − 177.3)`, where `Ta =
  media.assumed_one_way_delay_ms` (default **0**). **One-way delay is not
  measured.**
- MOS-CQE (G.107 Annex B): `1 + 0.035R + 7e-6 R(R−60)(100−R)`, clamped to
  1 … 4.5.
- Codec parameters: PCMA and PCMU, `Ie = 0`, `Bpl = 25.1` (G.711 with PLC),
  overridable per codec in `media.bpl`. Other codecs (G.722 and G.729 are
  offered by the profile) have **no shipped parameters**: add them under
  `media.codecs.<NAME>: {ie: .., bpl: ..}` from ITU-T G.113 for the exact codec,
  bit rate and concealment in use. Without them the leg is `rated: false`, gets no
  R/MOS and is left out of worst MOS (never scored with G.711 values).

Measured in the accuracy test (docs/accuracy-run.txt): worst MOS 4.3281 at 1 %
loss.

## 8. SIP-layer KPIs (source: L2, sip-kpi)

sip-kpi receives a copy of every captured message, **including the methods
that HOMER does not store**. It parses headers only and never reads
`Authorization`, `Proxy-Authorization`, `WWW-Authenticate` or
`Proxy-Authenticate`.

Labels are bounded:

- `gateway`: the configured peer name, or `none` for extensions or unknown
  peers.
- `direction`: `in` / `out` / `unknown`, relative to the PBX addresses in
  `pbx_addresses`. A response is labelled with the direction of its request.
- `method`: one of 14 known methods, or `OTHER`.

Transactions are keyed by Call-ID, top Via branch, CSeq number and method. The
TTL is 64 s (64 x T1). The transaction table holds at most 200000 entries.

| Metric (`internal/sipkpi/metrics.go`) | Meaning |
|---|---|
| `sipkpi_messages_total{method,kind,direction,gateway,proto}` | each SIP message (request/response); recording rule `sipkpi:sip_mps:rate1m` |
| `sipkpi_responses_total{method,code,class,producer,gateway,direction}` | responses by CSeq method and code; producer = `pbx` (sent from a PBX address), `trunk` (from a configured peer), `unknown` |
| `sipkpi_initial_invites_total{gateway,direction}` | initial INVITEs (no To-tag, first transmission) |
| `sipkpi_retransmissions_total{kind,method,gateway,direction}` | request or response seen again for the same transaction; rule `gateway:sipkpi_invite_retrans_percent:rate5m` |
| `sipkpi_duplicate_final_responses_total` | final response seen more than once |
| `sipkpi_transaction_timeouts_total{method,gateway,direction}` | no final response within 64 s (timer B/F indicator) |
| `sipkpi_delay_ms{kind,gateway,direction}` | `trying` (INVITE→100), `srd` (INVITE→first non-100 provisional), `invite_final`, `ack` (INVITE 2xx→ACK, per Call-ID), `bye` (BYE→final) |
| `sipkpi_options_rtt_ms{gateway}` | OPTIONS→final response time for trunk peers (OPTIONS are not stored in HOMER) |
| `sipkpi_orphan_responses_total{method}` | response without a seen request |
| `sipkpi_unknown_source_invites_total` | initial INVITEs from an address that is not the PBX, not a peer, and not registered (no 2xx to REGISTER within 2 h) |
| `sipkpi_source_events_total{category}` | per-source security events: `unknown_invite`, `resp_401`, `resp_403`, `resp_407`, `discarded_method`. The source IPs go only to the PostgreSQL table `sip_sources` (Top-N, default 20 per category per 1 min window, kept 7 days). They are never labels. |
| `sipkpi_ignored_packets_total{reason}` | `not_sip`, `keepalive` (double-CRLF keepalives that heplify 2.1.2 forwards), `malformed` |
| `sipkpi_dropped_total{reason}` | sip-kpi's own drops (`transaction_table_full`, `source_table_full`, `queue_full`) |
| `sipkpi_transactions`, `sipkpi_sources` | table sizes |
| `sipkpi_hep_packets_total{listener,result}` | HEP packets: `ok`, `denied` (not in `hep_allow`), `invalid` |

For 481 and 408 rates, use `sipkpi_responses_total{code="481"|"408"}`.
heplify-server's own metrics (`heplify_packets_total`,
`heplify_method_response`, …) are also scraped. They do **not** count the
discarded methods (see [discard-policy.md](discard-policy.md)).

Limit: SIP over TLS is not decoded (VERIFICATION V6). Today the PBX has no TLS
listener.

## 9. Gateway health (source: L1, ESL event and read-only commands)

| Metric | Source |
|---|---|
| `freeswitch_gateway_up{node_id,gateway}` | 1 when `sofia xmlstatus gateway <name>` `status` is `UP` (OPTIONS ping) |
| `freeswitch_gateway_registered` | 1 when `REGED`, 0 when registering but not `REGED`; absent for `NOREG` gateways |
| `freeswitch_gateway_ping_ms` | sofia `pingtime` |
| `freeswitch_gateway_calls{kind=in|out|failed_in|failed_out}` | sofia gateway counters, cumulative since the gateway started |
| `freeswitch_gateway_state_changes_total` | state or ping-status changes (flaps) |
| tables `gateway_states`, `gateway_state_changes` | current state, last change, flap count; history kept as long as legs (90 days) |

The sources are the `sofia::gateway_state` event (on change) and the poll
every `commands.interval`. The OPTIONS RTT measured on the wire comes from
sip-kpi (`sipkpi_options_rtt_ms`).

## 10. Capacity and resources (source: L1 HEARTBEAT, `status`, L3)

| Metric | Source |
|---|---|
| `freeswitch_sessions` | HEARTBEAT `Session-Count` / `status` |
| `freeswitch_max_sessions` | `Max-Sessions` |
| `freeswitch_sessions_per_second` | HEARTBEAT `Session-Per-Sec-Last` (the current rate) |
| `freeswitch_sessions_per_second_limit` | HEARTBEAT `Session-Per-Sec` (**the configured limit, not the rate**; VERIFICATION V2) |
| `freeswitch_idle_cpu_percent` | HEARTBEAT `Idle-CPU` |
| `node:freeswitch_sessions_headroom_percent` | `100 x (1 − sessions / max_sessions)` |
| `node:freeswitch_sps_headroom_percent` | `100 x (1 − max_over_time(sps[5m]) / sps_limit)` |
| `host_*`, `host_process_group_*` | agent procfs/sysfs: CPU, memory, load, filesystem used ratio, network bytes; per group CPU (percent of one core), RSS, threads, fds, processes |
| `monitoring_agent_*`, `monitoring_heplify_hep_dropped`, `monitoring_agent_gap_events_total` | pipeline health from `agent_status` and `gap` |

HEARTBEAT arrives every 20 s (measured, V2). Test-run capacity curves come
from `monitoring-report capacity --run <id>`. It uses separate thresholds
(`internal/report`: `DefaultThresholds`, overridable with `--thresholds
file.yaml`) and reports signaling capacity and media capacity separately.
Offered CPS, AHT and Erlang in a run are the owner's **planned** values and
are labelled as planned.

## 11. KPIs that are NOT available (and why)

| KPI | Why |
|---|---|
| One-way delay, per-packet delay inside the relay | No RTCP and no packet-level RTP capture. `one_way_delay_ms` is always null, and the E-model uses `assumed_one_way_delay_ms` (default 0). |
| RFC 3550 jitter (timestamp-unit interarrival) | FreeSWITCH does not report it. It reports its own interarrival variance in ms^2 (`switch_rtp.c`: arrival spacing in ms, variance = mean squared deviation), which this project aggregates as RMS jitter (`jitter_ms`, the root). The two are not numerically identical; the FreeSWITCH one is a variance peak, the RFC one is an EWMA. |
| RTCP-based KPIs in `kpi_slots` (RTCP loss, RTT, RTCP-XR) | The PBX now sends RTCP every 5 s (`pbx-requirements.md` R1, verified: `rtcp_packet_count` 218-725 per leg). heplify captures it and HOMER/heplify-server store and show it. This project's own `sip-kpi` has no RTCP parser and `kpi_slots` has no RTCP fields, so RTCP is visible in HOMER only, not in `kpi_slots` or the capacity report. |
| Packet-level RTP (SSRC changes, sequence analysis) | heplify captures SIP and RTCP only. FreeSWITCH has no SSRC-change counter (V3). |
| Media KPIs of bypassed calls | With `bypass_media` FreeSWITCH is not in the RTP path, so there are no `rtp_audio_*` variables. These calls are counted as bypassed. |
| SIP over TLS | Passive capture cannot decrypt TLS (V6). No TLS listener exists today. |
| Calls rejected before a channel exists | No ESL event (V5). Visible only as PBX-produced 503s in sip-kpi. |
| heplify kernel capture drops | heplify 2.1.2 never calls `afpacketHandle.Stats()`. Only HEP send drops/errors are reported. |
| Registration KPIs | Out of scope. REGISTER is not stored in HOMER; sip-kpi still counts REGISTER and 401/403/407 per source. |
| MOS for codecs other than PCMA/PCMU | Only G.711 E-model parameters are configured. |
| Offered and blocked Erlang in production | Offered traffic is unknown outside registered test runs. |

## Gateway report dashboard

`PBX Gateway report` (uid `pbx-gateway-report`) shows one gateway or trunk, chosen
in the *Gateway / trunk* variable, with a *Group by* bucket (1 minute to 1 day).
All figures come from the `calls` table, so they are per call and exact, not
sampled from Prometheus.

- A call belongs to the gateway when it was a **bid** (INVITE received from it)
  or a **seizure** (INVITE sent on it). **Attempts** = bids + seizures.
  **INVITEs sent** = seizures; **INVITEs received** = bids.
- **2xx / 3xx / 4xx / 5xx / 6xx** = final SIP code class of the decisive
  outbound INVITE (seizures only); *no final* = no final response recorded.
- **MOS, jitter, loss** = audio received *from the trunk*: A-leg media for bids,
  B-leg media for seizures. Bypassed calls and codecs without E-model
  parameters are excluded; a bucket with no data stays empty.
- **Delay** = SIP signalling delay (PDD, SRD, D_create, answer delay) for
  outbound INVITEs. One-way media delay is not measured.
- **Export**: the *Export (all data)* table has every figure above in one row per
  bucket. Panel menu > Inspect > Data > tick *Download for Excel* > Download
  CSV gives a single file that opens in Excel. Grafana OSS cannot write `.xlsx`.
- **By side**: jitter and round-trip time are shown for the *trunk side* (the
  selected gateway's leg) and the *other side*. Round-trip time comes from RTCP
  (`rtcp_rtt`, written by sip-kpi, joined to legs by SIP Call-ID): FreeSWITCH's
  sender report leaving, to the far end's echo arriving, minus the far end's
  hold time. It is empty when the far end does not echo sender reports, and only
  exists for calls made after this was deployed. Delay and jitter added inside
  FreeSWITCH are not measured.
