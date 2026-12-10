# Discard policy and raw SIP retention

## Default

| Setting | Default | Where |
|---|---|---|
| Methods **not stored** in HOMER | exactly `OPTIONS, REGISTER, SUBSCRIBE, NOTIFY` | `HOMER_DISCARD_METHODS` in `deployments/server/.env` → `HEPLIFYSERVER_DISCARDMETHOD` (heplify-server) and `HOMER_DISCARD_METHODS` (sip-kpi) |
| Raw SIP retention in HOMER | **72 h** | `HOMER_RETENTION_HOURS` → `HOMER_RETENTION` of `homer-pruner` and `ingestion` |
| Capture-side discard (heplify) | **empty** (nothing dropped at capture) | `HEPLIFY_CAPTURE_DISCARD_METHODS` in `/etc/heplify/heplify.env` |
| Selective NOTIFY filter (Lua) | **off** | `HOMER_LUA_NOTIFY_FILTER=false` |

The owner chose this list (Monitoring.MD F8/S6). Trunks and extensions share
the sofia profile `internal` (VERIFICATION F8), so the capture also sees
phone REGISTER (with digest credentials), presence/BLF/MWI SUBSCRIBE and
NOTIFY, and keepalive OPTIONS. Those messages are not part of the trunk call
KPIs.

## How the discard works

- It is applied at **heplify-server storage** with `DiscardMethod`.
- It matches the **CSeq method**, so a request **and its responses** are both
  not stored (research §3; lab: 400 HEP messages of the four methods and their
  200 OKs gave 0 rows).
- The drop happens **before** heplify-server's Prometheus stage. So
  heplify-server metrics (`heplify_packets_total`, `heplify_method_response`)
  **do not count** discarded messages (VERIFICATION V7(b), wrong claim 8;
  confirmed again in the M4 HEP flow test).
- **sip-kpi still counts them.** heplify sends sip-kpi its own copy of every
  captured packet, and sip-kpi applies no discard. Discarded methods appear in
  `sipkpi_messages_total`, `sipkpi_responses_total`, the OPTIONS RTT
  histogram, and the per-source category `discarded_method:<METHOD>`
  (requests from non-PBX sources) in the Top-N table `sip_sources`. Its
  `discard_methods` list does **not** filter anything. It only tells sip-kpi
  which methods to count per source.

## What is and is not retained in HOMER

Retained (72 h): INVITE, ACK, BYE, CANCEL, UPDATE, PRACK, REFER, INFO,
PUBLISH, MESSAGE and the other methods not in the list, together with their
responses. Call search and the call ladder in HOMER are unaffected.

Not retained, and the consequences:

| Method | What is lost in HOMER | What still works |
|---|---|---|
| **OPTIONS** | gateway and phone keepalive ladders | OPTIONS RTT per trunk peer (`sipkpi_options_rtt_ms`); gateway ping status and ping time from `sofia xmlstatus` (`freeswitch_gateway_up`, `freeswitch_gateway_ping_ms`); OPTIONS scan volume per source (`discarded_method:OPTIONS`) |
| **REGISTER** | registration troubleshooting of phones **and** of registering trunks; digest credentials of phones are not stored | REGISTER counts and 401/403/407 per source (`resp_401`/`resp_403`/`resp_407`, brute-force detection); registered-client memory for unknown-source INVITE detection; gateway registration state from `sofia::gateway_state` and `sofia xmlstatus` (`freeswitch_gateway_registered`) |
| **SUBSCRIBE** | presence, BLF and MWI subscription ladders | counts in sip-kpi |
| **NOTIFY** | presence/BLF/MWI notifications **and REFER progress notifications of call transfers** (REFER itself is stored) | counts in sip-kpi |

Registration KPIs are out of scope for this project.

## Optional: keep REFER-progress NOTIFY

`deployments/server/homer/lua/notify-filter.lua` stores NOTIFY with
`Event: refer` and drops every other NOTIFY. To use it:

1. Remove `NOTIFY` from `HOMER_DISCARD_METHODS`.
2. Set `HOMER_LUA_NOTIFY_FILTER=true`.

Limits (lab-tested, VERIFICATION V7(a)):

- A 200 OK to a NOTIFY has no Event header, so all NOTIFY 200 OKs **are
  stored**.
- Packets that Lua drops are still counted in `heplify_packets_total`, but
  not in `heplify_method_response`.

## Optional: capture-side discard (heplify)

This setting is for PBX hosts where capturing and forwarding extension
traffic costs too much CPU or bandwidth. Its cost and benefit were **not
measured** (runbook R3 not run).

```bash
# /etc/heplify/heplify.env
HEPLIFY_CAPTURE_DISCARD_METHODS="OPTIONS,REGISTER"
```

Then re-render the config and restart heplify:

```bash
sudo deployments/heplify/render-heplify-config.sh /etc/heplify/heplify.env deployments/heplify/heplify.json.tmpl | sudo tee /etc/heplify/heplify.json >/dev/null
sudo systemctl restart heplify
```

(`install-heplify.sh` does the same render on reinstall.)

heplify 2.1.2 `discard_methods` matches the **payload prefix**: it drops the
requests only, and responses (for example `200 OK` with `CSeq: 1 OPTIONS`)
are still sent (research §2, tested). The requests are dropped before HEP, so
**neither HOMER nor sip-kpi sees them**.

| Method dropped at capture | What stops working |
|---|---|
| OPTIONS | `sipkpi_options_rtt_ms` (gateway OPTIONS RTT; the responses then become orphan responses); OPTIONS scan detection per source (`discarded_method:OPTIONS`); OPTIONS counts in `sipkpi_messages_total`. Gateway ping state from `sofia xmlstatus` still works. |
| REGISTER | REGISTER scan volume per source (`discarded_method:REGISTER`); REGISTER request counts in `sipkpi_messages_total`. Responses still pass, so the following keep working: `resp_401`/`resp_403`/`resp_407` per client IP, and the registered-client memory (it is fed by the PBX's 2xx response to REGISTER). Gateway registration state from ESL still works. |
| SUBSCRIBE | SUBSCRIBE counts and the per-source `discarded_method:SUBSCRIBE` volume |
| NOTIFY | NOTIFY counts and the per-source `discarded_method:NOTIFY` volume; the Lua REFER-progress option has nothing to keep |
| INVITE, BYE, ACK, CANCEL or other call methods | **Do not do this.** HOMER call ladders, every sip-kpi call transaction KPI (initial INVITEs, retransmissions, timeouts, 100 Trying, SRD, ACK and BYE delays, response producer) and unknown-source INVITE detection would break. |

## How to change the discard list

The default must stay exactly the four methods unless the owner decides
otherwise. VERIFICATION V7(d) recommends keeping PUBLISH and MESSAGE stored.

```bash
# deployments/server/.env
HOMER_DISCARD_METHODS=OPTIONS,REGISTER,SUBSCRIBE,NOTIFY     # comma separated, no spaces
```

```bash
cd deployments/server
docker compose up -d heplify-server sip-kpi
```

The same variable feeds heplify-server (storage) and sip-kpi (per-source
`discarded_method` counting), so the two stay consistent. Messages already
stored are not removed retroactively; they expire with the retention.

## How to change the retention

```bash
# deployments/server/.env
HOMER_RETENTION_HOURS=72
```

```bash
cd deployments/server
docker compose up -d homer-pruner ingestion
```

- **homer-pruner** enforces the retention. It runs every 10 min and drops
  hourly partitions whose upper bound is older than the retention. It never
  drops the newest one.
- **ingestion** uses the retention to stop issuing HOMER deep links for calls
  older than it.
- **Grafana** call search and detail dashboards read the same
  `HOMER_RETENTION_HOURS` (substituted into the dashboards by
  `deployments/server/grafana/entrypoint.sh` at container start) for the
  "SIP not retained" decision. Restart Grafana after changing it.
- `HEPLIFYSERVER_DBDROPDAYS` (`4`) is heplify-server's own whole-day safety
  net. It guarantees at least 72 h and drops data by about 99.75 h at the
  latest. For a retention **longer than 72 h**, raise it to at least
  `ceil(retention_hours / 24) + 1` in `docker-compose.yml`. Otherwise
  heplify-server drops days before homer-pruner would. This formula is derived
  from research §3: `DBDropDays=N` keeps data from midnight `N−1` days ago.
- Disk use scales linearly with the retention; see
  [disk-sizing.md](disk-sizing.md).
- To check without dropping:
  `docker compose run --rm homer-pruner homer-pruner -once -dry-run` (flags
  from `cmd/homer-pruner`; this exact invocation was not run).
