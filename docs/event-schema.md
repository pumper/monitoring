# Event schema

The wire contract between the agent, ingestion and processor is defined in
`internal/event/event.go` (`SchemaVersion = 1`). The normalizer
(`internal/normalize`) turns raw ESL events into this envelope. The agent
creates its own system events (`internal/agent/agent.go`, `systemEvent`).

## Batch

The agent POSTs a batch to `/api/v1/ingest/events` as gzip-compressed JSON,
with `Authorization: Bearer <token>`.

```json
{
  "batch_id": "8..64 chars",
  "node_id":  "pbx-01",
  "sent_at":  "RFC3339",
  "events":   [ <Event>, ... ]
}
```

Ingestion enforces these limits (`internal/server/ingest/handler.go`):

- at most 8 MiB compressed and 64 MiB decoded;
- at most 5000 events per batch;
- `batch_id` length 8–64;
- the token's node must equal `node_id`;
- a batch id seen in the last 30 min returns the previous answer with status
  `duplicate_batch`.

Response (`IngestResponse`):

```json
{"status": "ok|partial|duplicate_batch|rejected|unavailable", "accepted": 0, "rejected": 0, "duplicate": 0, "errors": ["<index>: <reason>"]}
```

The `errors` list is capped at 50 entries.

## Event envelope

| Field | Type | Meaning |
|---|---|---|
| `event_id` | string (16–64) | Deterministic id (see below). It is the JetStream `Nats-Msg-Id` and part of the `raw_events` primary key. |
| `event_type` | string | See the type table. |
| `kind` | string | `lifecycle`, `system`, `health`, `gap`. It must match `event_type`. |
| `event_version` | int | 1 |
| `schema_version` | int | must be 1 |
| `source` | string | `esl` (normalized FreeSWITCH event) or `agent` (agent-generated) |
| `agent_version` | string | build version |
| `node_id` | string | required; one per PBX host |
| `core_uuid` | string, optional | FreeSWITCH `Core-UUID` |
| `source_event_sequence` | int, optional | `Event-Sequence` |
| `occurred_at` | time | `Event-Date-Timestamp` (µs, UTC); falls back to the receive time. Must not be more than 10 min in the future. |
| `received_at` | time | agent receive time |
| `call_id` | string | required for lifecycle events |
| `leg_id` | string | required for lifecycle events (`Unique-ID`) |
| `parent_leg_id` | string, optional | B-leg only; never equal to `leg_id` |
| `other_leg_id` | string, optional | `Other-Leg-Unique-ID` when different from the leg itself |
| `leg_role` | string | `a_leg`, `b_leg`, `unknown` (required for lifecycle events) |
| `direction` | string | lower-case FreeSWITCH `Call-Direction` |
| `test_traffic` | bool | true when any configured test variable is truthy (default `relay_call`) |
| `data` | object | whitelisted fields only; at most **16 KiB** (`MaxDataBytes`). Over the cap, the data is replaced by `{"_truncated":true}`. |

## Event types and kinds

| `event_type` | `kind` | Source | JetStream subject |
|---|---|---|---|
| `CHANNEL_CREATE`, `CHANNEL_OUTGOING`, `CHANNEL_PROGRESS`, `CHANNEL_PROGRESS_MEDIA`, `CHANNEL_ANSWER`, `CHANNEL_BRIDGE`, `CHANNEL_UNBRIDGE`, `CHANNEL_HANGUP`, `CHANNEL_HANGUP_COMPLETE` | lifecycle | ESL event of the same name | `mon.events.lifecycle` |
| `HEARTBEAT` | system | ESL `HEARTBEAT` | `mon.events.system` |
| `gateway_state` | system | ESL `CUSTOM` with `Event-Subclass: sofia::gateway_state` (other CUSTOM subclasses are not forwarded) | `mon.events.system` |
| `fs_status` | system | agent: parsed output of the read-only commands | `mon.events.system` |
| `host_metrics` | system | agent: procfs/sysfs snapshot | `mon.events.system` |
| `agent_status` | health | agent: counters and queue state (at most one per batch) | `mon.events.health` |
| `gap` | gap | agent: events it dropped | `mon.events.gap` |

Ingestion rejects any other `event_type`.

## Identity rules (`internal/normalize/normalize.go`)

These rules were verified on FreeSWITCH 1.11.4 (VERIFICATION F3 and wrong
claims 2 and 3).

- **leg_id** = `Unique-ID` (one per channel). A lifecycle event without
  `Unique-ID` is not forwarded.
- **call_id** = the first non-empty value of `variable_call_uuid`,
  `Channel-Call-UUID` and `Unique-ID`. The value is **sticky per leg**: the
  first call_id seen for a leg is kept for its whole life. FreeSWITCH rewrites
  `call_uuid` back to the channel's own uuid on ROUTING/RESET and when a signal
  bond ends. A B-leg whose parent is known inherits the parent's call_id.
- **originator** = `variable_originator`. On `CHANNEL_OUTGOING`, which carries
  no channel variables, the originator is `Other-Leg-Unique-ID` when
  `Other-Type: originator`. An originator equal to the leg itself is ignored.
- **leg_role**:
  - `b_leg` when there is an originator;
  - `a_leg` when there is no originator and `Call-Direction=inbound`;
  - `unknown` otherwise. The role is never guessed.
- **parent_leg_id** = the originator. It is set only for a B-leg, only when the
  parent is in the normalizer's leg cache, and never as a self reference.
- Leg cache: at most 50000 entries, TTL 6 h. A leg is kept for about 5 min
  after its `CHANNEL_HANGUP_COMPLETE`, so a late B-leg can still find its
  parent.
- **event_id** = the first 32 hex characters of SHA-256 over `core_uuid`,
  `Unique-ID`, `<event name>/<Event-Subclass>`, `Event-Sequence` and
  `Event-Date-Timestamp`, each followed by a NUL byte. `core_uuid` is included
  because `Event-Sequence` restarts with FreeSWITCH, so replays and agent
  restarts dedupe. For agent events the id is computed in the same way from
  node_id, the type and the RFC3339Nano creation time.
- **test_traffic** = true when any `variable_<name>` in `test_traffic_vars` is
  truthy (`true`, `yes`, `on`, `1`, `enabled`, `active`, `allow`).

## `data` whitelist (`internal/normalize/whitelist.go`)

Only the fields below are forwarded. For each output key the first non-empty
ESL header in the list is used. Missing headers are left out (null
downstream) and never invented. Strings are truncated to 256 bytes. Integer
fields that end in `_us` and have the value `0` are left out, because
FreeSWITCH writes 0 for "never happened".

### All lifecycle events

| key | ESL header(s) | type |
|---|---|---|
| `channel_name` | `Channel-Name` | s |
| `channel_state` | `Channel-State` | s |
| `answer_state` | `Answer-State` | s |
| `sip_call_id` | `variable_sip_call_id` | s |
| `sip_from_tag` / `sip_to_tag` | `variable_sip_from_tag` / `variable_sip_to_tag` | s |
| `sofia_profile` | `variable_sofia_profile_name` | s |
| `gateway` | `variable_sip_gateway_name` (outbound leg via a gateway) | s |
| `inbound_gateway` | `variable_sip_gateway` (inbound leg on a registering gateway) | s |
| `egress_gateway` | `variable_pbx_cdr_egress_gateway` | s |
| `caller_number` | `Caller-Caller-ID-Number` | s |
| `callee_number` | `Caller-Callee-ID-Number` | s |
| `destination_number` | `Caller-Destination-Number` | s |
| `ani` | `Caller-ANI` | s |
| `remote_ip` | `variable_sip_network_ip`, `Caller-Network-Addr` | s |
| `remote_port` | `variable_sip_network_port` | s |
| `read_codec` / `write_codec` | `Channel-Read-Codec-Name` / `Channel-Write-Codec-Name` | s |
| `bypass_media`, `proxy_media` | `variable_bypass_media`, `variable_proxy_media` | bool |
| `originator` | `variable_originator` | s |
| `created_us`, `answered_us`, `progress_us`, `progress_media_us`, `hangup_us`, `bridged_us` | `Caller-Channel-{Created,Answered,Progress,Progress-Media,Hangup,Bridged}-Time` (µs) | int |

Derived: `media_bypassed` = true when `bypass_media` is true; false only when
`rtp_in_packet_count` is present; absent otherwise.

### Additionally on `CHANNEL_HANGUP` and `CHANNEL_HANGUP_COMPLETE`

| key | ESL header(s) |
|---|---|
| `hangup_cause` | `Hangup-Cause`, `variable_hangup_cause` |
| `hangup_cause_q850` | `variable_hangup_cause_q850` |
| `sip_term_status`, `sip_term_cause` | `variable_sip_term_status`, `variable_sip_term_cause` |
| `sip_invite_failure_status` | `variable_sip_invite_failure_status` |
| `sip_hangup_disposition` | `variable_sip_hangup_disposition` |
| `originate_disposition` | `variable_originate_disposition` |
| `proto_specific_hangup_cause`, `last_bridge_proto_specific_hangup_cause` | `variable_proto_specific_hangup_cause`, `variable_last_bridge_proto_specific_hangup_cause` |
| `start_us`, `answer_us`, `end_us` | `variable_start_uepoch`, `variable_answer_uepoch`, `variable_end_uepoch` |
| `progress_uepoch`, `progress_media_uepoch` | `variable_progress_uepoch`, `variable_progress_media_uepoch` |
| `duration_s`, `billsec`, `billmsec`, `progressmsec`, `progress_mediamsec`, `answermsec`, `waitmsec`, `mduration` | `variable_duration`, `variable_billsec`, `variable_billmsec`, `variable_progressmsec`, `variable_progress_mediamsec`, `variable_answermsec`, `variable_waitmsec`, `variable_mduration` |
| `read_codec`, `write_codec`, `rtp_use_codec` | `variable_read_codec` (fallback `Channel-Read-Codec-Name`), `variable_write_codec` (fallback `Channel-Write-Codec-Name`), `variable_rtp_use_codec_name` |
| `rtp_in_{raw_bytes,media_bytes,packet_count,media_packet_count,skip_packet_count,jitter_packet_count,dtmf_packet_count,cng_packet_count,flush_packet_count,largest_jb_size,flaw_total}` | `variable_rtp_audio_in_*` (int) |
| `rtp_in_{jitter_min_variance,jitter_max_variance,jitter_loss_rate,jitter_burst_rate,mean_interval,quality_percentage,mos}` | `variable_rtp_audio_in_*` (float) |
| `rtp_out_{raw_bytes,media_bytes,packet_count,media_packet_count,skip_packet_count,dtmf_packet_count,cng_packet_count}` | `variable_rtp_audio_out_*` |
| `rtcp_packet_count`, `rtcp_octet_count` | `variable_rtp_audio_rtcp_packet_count`, `variable_rtp_audio_rtcp_octet_count` |

The processor stores the `rtp_*` and `rtcp_*` keys of `CHANNEL_HANGUP_COMPLETE`
in `legs.rtp`.

### `HEARTBEAT`

| key | header |
|---|---|
| `session_count` | `Session-Count` |
| `max_sessions` | `Max-Sessions` |
| `sps_limit` | `Session-Per-Sec` (the configured **limit**) |
| `sps_last` | `Session-Per-Sec-Last` |
| `sps_peak_5min`, `sps_peak_max` | `Session-Per-Sec-FiveMin`, `Session-Per-Sec-Max` |
| `session_peak_5min`, `session_peak_max` | `Session-Peak-FiveMin`, `Session-Peak-Max` |
| `session_since_startup` | `Session-Since-Startup` |
| `idle_cpu` | `Idle-CPU` |
| `uptime_msec` | `Uptime-msec` |
| `fs_version`, `hostname` | `FreeSWITCH-Version`, `FreeSWITCH-Hostname` |

### `gateway_state`

`gateway` (`Gateway`), `state` (`State`), `ping_status` (`Ping-Status`),
`status` (`Status`, int), `phrase` (`Phrase`).

### Agent-generated `data`

- `fs_status` (`agent.FSStatus`): `status` (parsed `status`: sessions, peaks,
  sps, sps_limit, max_sessions, idle CPU), `channels` (`show channels count`),
  `entries` (`sofia xmlstatus`), `profiles` (`sofia xmlstatus profile <name>`,
  at most 32), `gateways` (`sofia xmlstatus gateway <name>`, at most 256:
  state, status, ping time, calls in/out, failed in/out, uptime, register and
  ping frequency), `errors`. The parser never decodes the gateway
  `username`/`password` presence fields.
- `host_metrics` (`hostmetrics.Snapshot`): CPU (total, per core), load 1/5/15,
  memory, swap, uptime, procs, fds, filesystems, disk IO, network per
  interface, process groups. Unreadable values are null.
- `agent_status` (`agent.Status`): connected, version, uptime, received,
  enqueued, sent and dropped by type, reader drops, queue depth and bytes and
  their limits, reconnects, transport errors, retries, last event time, clock
  offset, leg cache size, heplify drops.
- `gap` (`queue.Gap`): `count`, `by_type`, `from`, `to`.

## Not forwarded

Every other ESL header and channel variable is dropped. This includes SIP
headers, SDP and credentials. Raw ESL volume is about 75 KB per call; after
the whitelist it is about 1 KB per forwarded event (VERIFICATION, wrong claim
4).
