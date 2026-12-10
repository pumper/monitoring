# HOMER 7 stack: verified research notes

Date: 2026-12-10. Method: source read at pinned tags, registry queries, and a throwaway lab (postgres + heplify-server + heplify containers on a private docker network `homer-research-net`; all `homer-research-*` containers and the network were removed afterwards).

## Sources (pinned)

| Repo | Tag | Commit | Cloned to |
|---|---|---|---|
| sipcapture/heplify | `2.1.2` (no `v` prefix for 2.x) | 3c4ad7c185162386c56493247826b4382f926bcc | /tmp/homer-src/heplify |
| sipcapture/heplify (legacy, for comparison) | `v1.67.1` | d524943f75620a689a6e5f8ace6ccb36ac8372de | /tmp/homer-src/heplify-1.67.1 |
| sipcapture/heplify-server | `1.60.11` (no `v`) | 1a1283ce2d9a8083544fe5ff6eaf11d53ee60a57 | /tmp/homer-src/heplify-server |
| sipcapture/homer-app | `1.5.28` | 17627139091d53f9f41d6d21d261bf6fb286d697 | /tmp/homer-src/homer-app |
| sipcapture/homer-ui | master (no tag; homer-app's Dockerfile clones master) | 10c8c7b6c255179891b2a492189fe7c803600958 | /tmp/homer-src/homer-ui |
| sipcapture/homer7-docker | master | 0169f1530544d03a09dc44ab1559bef369e4a99a | /tmp/homer-src/homer7-docker |

Release dates come from the GitHub API (`/repos/sipcapture/<r>/releases`): heplify 2.1.2 2026-11-25, heplify-server 1.60.11 2026-12-02. Tag lists come from `git ls-remote --tags`.

File references below are paths inside the repo at the pinned commit (`file:line`).

---

## 1. Components, compatible versions, images

**Components:** heplify (capture agent) sends HEP to heplify-server (HEP collector). heplify-server writes to PostgreSQL (`homer_data`, `homer_config`) and exposes Prometheus metrics. homer-app (Go API that also serves the homer-ui Angular SPA) reads PostgreSQL.

**Official compose:** `homer7-docker/heplify-server/hom7-prom-all/docker-compose.yml`
- `image: ghcr.io/sipcapture/heplify-server` (line 132, untagged, so `latest`)
- `image: ghcr.io/sipcapture/homer-app` (line 180, untagged)
- `image: postgres:11-alpine` (line 235; also used for the `homer-mapping-patch` job, line 205)
- heplify-server is configured with env vars only (`HEPLIFYSERVER_DBSHEMA=homer7`, `DBDRIVER=postgres`, `DBADDR=db:5432`, `DBUSER=root`, `DBPASS=homerSeven`, `DBDROPDAYS=5`, `PROMADDR=0.0.0.0:9096`, ...).
- homer-app README line 18 says "postgres 11+". No official compose tests a newer PostgreSQL. The lab used `postgres:11-alpine`; nothing newer was tested.

**Images (registry check on 2026-12-10):**

| Image | Exists | Evidence |
|---|---|---|
| `ghcr.io/sipcapture/heplify:2.1.2` (also `-amd64`, `-arm64`) | yes | ghcr tags/list; pulled, digest `sha256:deffebc03a2a0fa8641a7451c9fa6883c7a3107deda6978fb040ab61130cf569`, `User=homer:homer`, `Entrypoint=[heplify]` |
| `ghcr.io/sipcapture/heplify:v1.67.1` | yes | ghcr tags/list (1.x tags keep the `v` prefix) |
| `ghcr.io/sipcapture/heplify-server:1.60.11` | yes | pulled, digest `sha256:2484a43928f7260f69ea300988cc3287380e3b8833c0e8fe72bacba183548ab6`, created 2026-12-02, `Cmd=[./heplify-server]`, workdir `/app/`, runs as root (no USER) |
| `ghcr.io/sipcapture/homer-app:1.5.28` | yes | `docker manifest inspect` OK; ghcr tags/list |
| `sipcapture/*` on Docker Hub | UNVERIFIABLE from this host | `docker manifest inspect` returns `denied: RBAC: access denied` through the local registry mirror/proxy. The locally cached `sipcapture/heplify-server:latest` was built 2024-02-12, so it is stale. |

**heplify 2.x vs 1.x:** 2.x is a rewrite. 1.x is a flat `main.go` with `decoder/` and `publish/`. 2.x moved to `src/` with JSON config, zerolog, and a multi-transport sender (README "What's new in v2"). Most short flags kept the same names (`-hs -i -m -bpf -pr -dim -diip -disip -didip -di -fi -dd -nt -hp -hn -hi -prometheus -t -wf -rf`). Differences that matter:

| | v1.67.1 | 2.1.2 |
|---|---|---|
| `-prometheus` | default `":8090"`, always on (main.go:45) | default `""`, so disabled unless set (src/cmd/heplify/main.go:199) |
| `-t` | `af_packet` | `afpacket` default; `af_packet` still accepted (main.go:525) |
| `-dim` semantics | matches the **CSeq method** (decoder/decoder.go:256-264, `internal.ParseCSeq`), so responses to discarded methods are dropped too | matches the **payload prefix** (src/sniffer/sniffer.go:902-907), so only requests are dropped and responses (e.g. `200 OK` with `CSeq: 1 OPTIONS`) still go out. Tested, see §2. |
| logging | `-p -n -sl -e` file/syslog | `-S` stdout, `-e` stderr, `-log-format json` |
| multiple `-hs` | not verified | comma-separated, fan-out (main.go:160, 488) |

**Pin recommendation:** heplify `2.1.2` (`ghcr.io/sipcapture/heplify:2.1.2`), heplify-server `1.60.11`, homer-app `1.5.28`, all from ghcr. heplify 2.x is the maintained line, has the non-root image, multi-destination support and local metrics. Do the method discard in heplify-server (`DiscardMethod`, which is CSeq-based), not in heplify `-dim`, or responses leak through. PostgreSQL: the official compose uses 11 (EOL); a newer major is untested here.

**Verdict:** CONFIRMED (versions and ghcr images). Docker Hub images: UNVERIFIABLE. PostgreSQL newer than 11: UNVERIFIABLE (not tested).

---

## 2. heplify 2.1.2

Flags are in `src/cmd/heplify/main.go:134-239`. README usage block is at README.md lines ~258-400.

- **HEP transports:** `-nt udp|tcp|tls` (main.go:164), `-skipverify`, `-keepalive` (TCP, s). The JSON `transport[]` section also supports `grpc-flight` (Arrow Flight) (src/config/config.go:246). Optional gzip `payload_zip` (config.go:183; warns that it only makes sense on UDP, transport/sender.go:164-167). **CONFIRMED** (source); UDP also tested.
- **Multiple destinations:** `-hs "a:9060,b:9060"` comma-separated, fan-out/mirror to all (main.go:160, 488). JSON `transport[]` adds `failover_only` backups (docs/TRANSPORT.md:187-232). **CONFIRMED** (source). Multi-destination not tested.
- **Capture modes (`-m`):** SIP, SIPDNS, SIPLOG, SIPRTCP (default), SIPRTP, DIAMETER, SIPDIAMETER, SIPRTCPDIAMETER (main.go:707-724). **CONFIRMED.**
- **Port/BPF filters:** `-pr 5060-5090` (default; drives an auto-generated kernel BPF), `-bpf "<expr>"` custom. Observed log: `BPF filter applied filter="((udp and port 5060) or (tcp and port 5060)) and not dst port 9060"`. **CONFIRMED** (tested).
- **Deduplication:** `-dd` sets both `sip_settings.deduplicate` and `hep_settings.deduplicate` (main.go:172, 585, 592). It uses a seeded maphash of the payload in an LRU (sniffer.go:764-773) and counts hits as `heplify_packet_count{type="duplicates"}`. **CONFIRMED** (source).
- **Discard flags:** `-dim OPTIONS,NOTIFY` matches the payload prefix (request line only; case-sensitive). `-diip` drops if src or dst IP equals; `-disip` src IP; `-didip` dst IP (exact string match, sniffer.go:745-762). `-di <str>` drops if the payload contains the string; `-fi <str>` passes only if it contains the string (sniffer.go:732-743). There is no Event-header filter; use `-di "Event: keep-alive"` (substring, any packet) or Lua `-script-file`.
  - **Tested:** heplify 2.1.2 with `-dim OPTIONS,NOTIFY`; sent 20 INVITE, 20 OPTIONS, 20 NOTIFY and 20 `\r\n\r\n`, then 10 `SIP/2.0 200 OK` with `CSeq: 1 OPTIONS`. Agent metrics: `heplify_sip_requests_total{method="INVITE"} 20`, `heplify_hep_sent_count 40` after the first batch, then `heplify_hep_sent_count 50` and `heplify_sip_responses_total{method="OPTIONS",status_code="200"} 10`. So OPTIONS/NOTIFY requests were dropped before metrics and before HEP, but **responses to them were forwarded and counted**.
  - **CONFIRMED.**
- **Double-CRLF keepalive:** 2.1.2 has no keepalive check on the UDP path; any non-empty payload on a SIP port is sent as HEP type 1 (sniffer.go:877-920). **Tested:** the 20 `\r\n\r\n` packets were forwarded (`hep_sent 40` = 20 INVITE + 20 KA) and counted as `heplify_packet_count{type="sip"}`. In v1.67.1 only TCP reassembly skipped leading CRLFCRLF (decoder/decoder.go:728). **CONFIRMED** (forwarded). heplify-server then ignores it, see §3.
- **Local Prometheus:** `-prometheus :9096` (empty means off). The same HTTP server also serves `/api/stats` if `-api` is set. Optional Basic Auth via `prometheus_settings.auth` + `api_settings` creds. Metrics (src/apiserver/prometheus.go:13-85):
  - `heplify_packet_count{type}`: sip, rtcp, rtcp_fail, rtp, dns, diameter, log, hep_sent, duplicates, unknown (sniffer/stats.go:63-88)
  - `heplify_sip_requests_total{method,carrier}`
  - `heplify_sip_responses_total{status_code,status_class,method,carrier}`
  - `heplify_hep_sent_count`, `heplify_hep_error_count`, `heplify_hep_dropped_count` (queue full / buffer limit, transport/sender.go:519-568)
  - `heplify_hep_reconnect_count{addr,proto}`, `heplify_hep_queue_size`, `heplify_hep_buffer_size_bytes`, `heplify_hep_transport_connected{addr,proto}`, `heplify_packet_panics_total{where}`
  - RTCP gauges `heplify_rtcp_*`/`heplify_rtcpxr_*{target_name,direction,node_id}`
  - `method` is bounded to known SIP methods plus `sip_methods`, otherwise `UNKNOWN`. `carrier` comes from the `carriers[]` CIDR list, otherwise `other` (docs/PROMETHEUS_METRICS.md).
  - **No kernel drop counter is exported.** `afpacketHandle.Stats()` (afpacket_linux.go:264) exists but is never called in 2.1.2 (grep shows no caller). v1.67.1 logged `Stats {received dropped}` (sniffer/sniffer.go:614-640).
  - **CONFIRMED** (tested scrape; the kernel-drop gap is from source).
- **Non-root / capabilities:** the image Dockerfile does `setcap cap_net_raw,cap_net_bind_service+ep` and `USER homer:homer` (docker/Dockerfile:63, 79). The packaged systemd unit uses `User=homer`, `AmbientCapabilities=CAP_NET_RAW CAP_NET_ADMIN CAP_NET_BIND_SERVICE` (examples/heplify.service:49-57). No setuid/chroot code in src.
  - **Tested:** the container ran as `uid=999(homer)` with no `--cap-add` (Docker default set includes NET_RAW), captured on eth0, and forwarded.
  - Promiscuous mode failed without NET_ADMIN: `WRN Failed to set promiscuous mode ... SIOCSIFFLAGS eth0: operation not permitted`. Capture continued, so this is only needed for traffic not addressed to the host.
  - **CONFIRMED:** CAP_NET_RAW alone is sufficient. Add NET_ADMIN only for promisc.
- **afpacket vs pcap:** `-t afpacket` (default, Linux) or `-t pcap`; `-fg/-fw` fanout for afpacket. Observed `libpcap 1.10.5 (with TPACKET_V3)`. **CONFIRMED.**
- **Multi-interface:** `-i any` is the default. `-pi eth0,eth1` sets promisc on specific NICs when `-i any` (main.go:150). The JSON `socket[]` array allows several devices. **CONFIRMED** (source).
- **Node name gotcha:** if `-hn` is unset, node name = hostname (main.go:598-600). Tested: in docker it showed up in heplify-server as `node_id="99f97cf075a0"` (the container id). Set `-hn` explicitly.

---

## 3. heplify-server 1.60.11

Config struct: `config/config.go:7-98`. Example: `example/homer7_config/heplify-server.toml`.

- **Not storing methods:** `DiscardMethod []string` (config.go:71; example `DiscardMethod = ["OPTIONS","NOTIFY"]`). It is applied in `decoder/decoder.go:151-156` **after SIP parse, on `h.SIP.CseqMethod`**, so requests and their responses are both dropped. It sets `ProtoType = 0`. The worker (`server/server.go:247-254`) then `continue`s before script, Prometheus, DB, ES and Loki. Discarded messages are therefore **not counted in Prometheus** (they only bump the 5-minute log stat "Filtered").
  - **Tested:** with `DiscardMethod=["OPTIONS","REGISTER","SUBSCRIBE","NOTIFY"]`, 400 HEP messages (requests + 200 OKs) gave 0 rows in call/registration/default and no `heplify_packets_total`/`heplify_method_response` series.
  - **CONFIRMED.**
- **HEP forwarding:** heplify-server 1.60.11 has **no HEP forward option** (no `ForwardTo`/`HEPForward` field in config.go; grep `-i forward` finds only SIP Max-Forwards). Outputs are DB, Prometheus, Elasticsearch, Loki, Lineproto. The "before/after forwarding" question does not apply. **CONFIRMED** (absence verified by grep).
- **`CensorMethod`** (config.go:72; decoder.go:143-149) replaces the SIP **body** with `x` for listed methods. It does not mask headers. Nothing in heplify-server masks `Authorization`. heplify 2 masks Authorization/Proxy-Authorization **only in its debug logs** (src/sniffer/logmask.go:8-40). **CONFIRMED.**
- **Finer filter (NOTIFY by Event):** there is no config option. The Lua engine can: `ScriptEnable=true`, `ScriptEngine="lua"`, `ScriptFolder=<dir of *.lua>`, `ScriptHEPFilter=[1]`. Every global function runs per packet (luaengine.go:346-361), and `SetHEPField("ProtoType","0")` is allowed (luaengine.go:121-126).
  - **Tested** with this script:
    ```lua
    function dropKeepaliveNotify()
      if GetHEPProtoType() ~= 1 then return end
      local raw = GetRawMessage()
      if raw:find("CSeq:%s*%d+%s+NOTIFY") and raw:find("\nEvent:%s*keep%-alive") then
        SetHEPField("ProtoType", "0")
      end
    end
    ```
    Sent 10 NOTIFY each with Event keep-alive, dialog and message-summary. Stored: dialog 10 and message-summary 10, keep-alive 0.
  - The metrics differ from `DiscardMethod`: Lua-dropped packets **are still counted in `heplify_packets_total`** (the worker forwards them to promCh; `expose` increments packets_total before checking ProtoType, metric/prometheus.go:107). They are **not** counted in `heplify_method_response` (which needs `ProtoType==1`). Observed packets_total = 60 for 70 sent minus 10 OPTIONS dropped by DiscardMethod.
  - The `200 OK` to a keep-alive NOTIFY has no Event header, so a stateless Lua script cannot drop it.
  - `AlegIDs` is only for correlation (X-CID etc.), not filtering.
  - **CONFIRMED** (tested).
- **Prometheus** (metric/definition.go, database/dbmetrics.go):
  - `heplify_packets_total{node_id,type}`
  - `heplify_packets_size{node_id,type}` (gauge, last size)
  - `heplify_method_response{target_name,direction,node_id,response,method}`: `response` = request method or status code; `method` = CSeq method
  - `heplify_reason_isup_total{target_name,cause,method}`
  - `heplify_kpi_srd{target_name,node_id}`, `heplify_kpi_rrd{target_name,node_id}` (gauges, value = nanoseconds delta, prometheus.go:176-186). Not observed in the lab.
  - `heplify_log_alert_total{node_id,level,host}`
  - `heplify_xrtp_*{target_name}`
  - `heplify_rtcp_*` / `heplify_rtcpxr_*{target_name,direction,node_id}`
  - `heplify_vqrtcpxr_*{node_id}`, `heplify_rtpagent_*{node_id}`
  - `horaclifix_rtp_*`/`horaclifix_rtcp_*{sbc_name,direction,inc_realm,out_realm}`
  - `heplify_db_up{driver}`, `heplify_db_insert_errors_total`, `heplify_db_insert_success_total`, `heplify_db_last_insert_success_timestamp_seconds`
  - **`PromTargetIP`/`PromTargetName`:** comma lists of equal length; CIDRs are allowed (prometheus.go:65-83). With targets set, only matching src/dst IPs get named `target_name`; others are labeled `"unknown"`. With them empty, `target_name` is the Lua-settable `TargetName` (normally `""`), and each `callID+first+cseq` is counted **once** through an in-memory cache, so retransmits are not double-counted (prometheus.go:191-197). Hot reload: SIGHUP.
  - **Cardinality:** labels contain **no IPs or Call-IDs**. Risk sources are `node_id` (one per capture node name; set `-hn`), and `response`/`method`, which are free text from the packet (no allow-list, unlike heplify 2).
  - Observed lab series: `heplify_method_response{direction="",method="INVITE",node_id="pbx-research-node",response="180",target_name=""} 1500`.
  - **CONFIRMED** (tested scrape + source).
- **Storage options:** `DBShema` (sic, default `homer5`; use `homer7`), `DBDriver` (`postgres`), `DBAddr`, `DBUser`, `DBPass`, `DBDataTable` (`homer_data`), `DBConfTable` (`homer_config`), `DBBulk`, `DBTimer`, `DBBuffer`, `DBWorker`, `DBRotate` (default true).
  - Partition size: `DBPartSip` (default `2h`; allowed 5m...24h via `setStep`, rotator.go:576-605), `DBPartLog`, `DBPartQos`, `DBPartIsup`. There is no `DBPartisionSize`.
  - Retention: `DBDropDays` (14), `DBDropDaysCall`, `DBDropDaysRegister`, `DBDropDaysDefault` (0 means inherit DBDropDays, rotator.go:81-90), `DBDropOnStart`.
  - Size-based: `DBUsageProtection`, `DBUsageScheme` (percentage|maxusage), `DBPercentageUsage`, `DBMaxSize`, `DBProcDropLimit`.
- **Retention mechanics** (rotator.go):
  - Partitions are created for day -1, 0 and +1 at start, then for +1/+2 daily at cron `30 03 * * *`.
  - Drop runs daily at `45 03 * * *` (container local time, UTC in the image). It drops every partition whose name is `< <midnight of (now - 24*(DBDropDays-1)h)>` (rotator.go:329-335, pgfiles.go:8-10).
  - Granularity is **whole days**, applied once a day. `DBDropDays=3` keeps from 00:00 two days ago, i.e. about 51.75h right after the drop up to about 75.75h before the next run. It does not guarantee 72h.
  - `DBDropDays=4` guarantees at least 72h (about 75.75h to 99.75h).
  - Exact 72h would need an external job that drops `hep_proto_1_*_YYYYMMDD_HHMM` partitions older than 72h. This is feasible because partitions can be hourly (lab: `DBPartSip="1h"` gave 72 partitions `hep_proto_1_call_20261209_0000` ... `_20261211_2300`).
  - **CONFIRMED** (source + partition creation observed). Drop timing not observed in the lab.
- **HEP listeners:** `HEPAddr` (UDP, default 0.0.0.0:9060), `HEPTCPAddr`, `HEPTLSAddr`, `HEPWSAddr`. TLS uses `TLSCertFile`/`TLSKeyFile` (or an auto-generated cert in `TLSCertFolder`), `TLSClientCAFile`, `TLSRequireClientCert`, `TLSMinVersion` (server/tls.go:95-138).
  - **There is no HEP authentication:** the HEP chunk 0x000e (NodePW / "capture password") is only copied into `protocol_header.capturePass` (database/header.go:36-39) and never checked.
  - The only access control is network ACL or TLS client certificates.
  - `Dedup` (bool) drops identical payloads seen within 500 ms (decoder.go:164-186).
  - **CONFIRMED.**
- **Env-var form:** `HEPLIFYSERVER_<FIELDNAME uppercased>` via koding/multiconfig (cmd/heplify-server/heplify-server.go:31-33; used throughout the homer7-docker compose). The TOML file is read only if `Config` points to an existing `.toml`. **CONFIRMED.**

---

## 4. homer-app / homer-ui

- **Tables** (heplify-server rotator/pgfiles.go:122-163):
  - Shape: `hep_proto_1_call`, `hep_proto_1_registration`, `hep_proto_1_default` with columns `id bigserial, sid varchar, create_date timestamptz, protocol_header jsonb, data_header jsonb, raw bytea`, `PARTITION BY RANGE (create_date)`.
  - Other tables: `hep_proto_100_default` (logs), `hep_proto_5_default` (RTCP), `hep_proto_53_default` (DNS), `hep_proto_54_default` (ISUP), `hep_proto_35/34/...` reports.
  - Partitions are `<table>_YYYYMMDD_HHMM`, each with 13 indexes (lab: `select count(*) from pg_indexes` gave 13). The indexes cover `create_date`, `sid`, srcIp/dstIp/correlation_id and data_header ruri_domain/ruri_user/from_user/to_user/pid_user/auth_user/callid/method.
- **Routing by CSeq method** (heplify-server decoder/sip.go:24-31):
  - **call**: INVITE, ACK, BYE, CANCEL, UPDATE, PRACK, REFER, INFO, NOTIFY
  - **registration**: REGISTER
  - **default**: everything else (OPTIONS, SUBSCRIBE, MESSAGE, PUBLISH, ...)
  - Lab confirmed: REGISTER and its 200 went to registration, SUBSCRIBE+200 to default, NOTIFY to call.
  - Lua `SetSIPProfile` can override this.
  - `sid` = Call-ID. `protocol_header.correlation_id` = X-CID/AlegIDs match, else Call-ID (sip.go:33-45).
- **Correlation config:** `mapping_schema.correlation_mapping` (homer-app model/mappingSchema.go:34). The default for `1_call` (migration/jsonschema/jsonschema.go:1359-1402) looks up:
  - logs (100) and RTCP (5) by `sid` = `data_header.callid`
  - call by `sid` = `protocol_header.correlation_id`
  - call by `data_header->>'callid'` = callid+`_b2b-1`
  - All within lookup_range -300/+200 s.
  - **CONFIRMED** (source).
- **Deep link** (homer-ui routes, src/app/app.routing.ts):
  - Routes: `search/result`, `search/result/:id`, `transaction/:uuid`, `dashboard/:id`. The URL format the UI itself generates ("share link", tab-export.component.ts:345-385) is:
    ```
    https://<homer>/search/result?<encodeURIComponent(JSON)>=
    JSON = {"timestamp":{"from":<ms epoch>,"to":<ms epoch>},
            "param":{"search":{"1_call":{"callid":["<call-id>"]}},
                     "location":{},"transaction":{},"id":{},"timezone":{...}}}
    ```
  - It is parsed by `Functions.getUriJson()`, which does `JSON.parse(decodeURIComponent(location.search.slice(1,-1)))`. The trailing `=` is required because the last char is stripped (helpers/functions.ts:237-247).
  - `callid` is mapped to `sid` (search-grid-call.component.ts:509-540). The timestamp sets the date range (search.service.ts:38-60).
  - With advanced setting `export/transaction openwindow=true`, the transaction dialog opens automatically (search-grid-call.component.ts:636-660).
  - There is also a server-stored share link `/share/#<uuid>` (onCopyLink).
  - homer-app serves index.html for `/search/result/:name` and `/transaction/:name` (main.go:1835-1841). The query-string form relies on the SPA fallback.
  - **PARTLY:** source-confirmed only; not exercised in a browser (homer-app was not run in the lab).
- **Authentication** (homer-app 1.5.28):
  - `auth_settings.type` = `internal` | `ldap` | `http_auth`, plus OAuth2 routes (etc/webapp_config.json:113-160; router/v1/user.go:53-60). There is an `ldap_config` block. JWT secret is in `auth_settings.jwt_secret`.
  - Default users are `admin` and `support`. The historical default password `sipcapture` is now **disallowed** (`DisallowedDefaultPassword = "sipcapture"`, migration/jsonschema/jsonschema.go:328).
  - On start, `RotateWellKnownDefaultPasswords` (main.go:307; migration/passwords.go:98-140) replaces a `sipcapture` hash with `HOMER_FORCE_PASSWORD`/`-force-password` if set. Otherwise it generates a random password written to `/usr/local/homer/bootstrap-password-<user>` (mode 0600; only the path is logged).
  - To change a password: `homer-app -update-ui-user <u> -update-ui-password <p>` (or `HOMER_UPDATE_UI_PASSWORD`) (main.go:193-194, 277-279), or via the UI.
  - **CONFIRMED** (source); not run.
- **Licenses:** heplify, heplify-server, homer-app and homer-ui LICENSE files are all **GNU AGPL v3** (first lines of each LICENSE at the pinned commits). **CONFIRMED.**

---

## 5. Lab measurement: stored bytes per SIP message

Setup: network `homer-research-net`, `homer-research-db` (postgres:11-alpine, user root), `homer-research-hs` (heplify-server 1.60.11, TOML with `DBShema=homer7`, `DBPartSip="1h"`, `DBDropDays=3`, `DiscardMethod=["OPTIONS","REGISTER","SUBSCRIBE","NOTIFY"]`, `PromAddr=0.0.0.0:9096`). A HEP3 UDP sender in Python (`/tmp/homer-research/scripts/hepsend.py`; chunks 1,2,3,4,7,8,9,10,11,12,19,15) generated FreeSWITCH-like calls of 7 messages each: INVITE with SDP, 100, 180, 200 with SDP, ACK, BYE, 200.

**Run A:** 1500 calls = 10,500 messages. Sender: `avg_sip_payload_bytes=729 min=577 max=1127`. All landed in one hourly partition.

```
rows=10500  heap=17,186,816  indexes=6,103,040  toast=8,192  total=23,330,816 bytes
avg octet_length(raw)=729  pg_column_size: protocol_header=340 data_header=296 raw=733
```
That is **≈2,222 bytes/row total** (1,637 heap + 581 index), about 3.0x the SIP payload.

**Run B:** another 10,500 messages padded with an `X-Pad` header, `avg_sip_payload_bytes=1108 (956-1506)`, into the same partition.
```
rows=21000 heap=38,068,224 indexes=12,025,856 total=50,143,232
```
Incremental: (50,143,232 − 23,330,816) / 10,500 = **≈2,554 bytes/row** (1,989 heap + 564 index) at ~1.1 KB payload.

Rule of thumb from these two points: **stored ≈ raw SIP bytes + ~1.45 KB per message** (JSON headers ~640 B + tuple overhead + 13 indexes ~570 B). Raw under ~2 KB is stored uncompressed (pg_column_size ≈ octet_length).

Each empty hourly call partition costs 114,688 bytes (13 index root pages + TOAST). Measured after `VACUUM ANALYZE`, with no deletes and no bloat. Real traffic with more varied header values may index slightly larger.

**Discard test:** 50 iterations of OPTIONS/REGISTER/SUBSCRIBE/NOTIFY plus their 200 OKs (400 HEP) gave 0 rows in all three tables and no `heplify_packets_total` or `heplify_method_response` series. Only `heplify_db_up{driver="postgres"} 1` was present.

**Double-CRLF keepalive** (5 HEP packets with payload `\r\n\r\n`): 0 rows stored (payloads ≤32 bytes are not SIP-parsed, decoder.go:135, and postgres.go:146 requires `pkt.SIP != nil`). They **are** counted: `heplify_packets_total{node_id="pbx-research-node",type="sip"} 5` and `heplify_packets_size ... 4`. No warning was logged.

**Run A metrics:** `heplify_method_response{...,method="INVITE",response="INVITE"} 1500`, `response="100"/"180"/"200"` 1500 each, `method="BYE",response="BYE"/"200"` 1500 each, `method="ACK",response="ACK"` 1500, `heplify_packets_total{type="sip"} 10505`.

**heplify-agent test and Lua NOTIFY test:** see §2 and §3. Containers `homer-research-heplify` (heplify 2.1.2, non-root, no cap-add) and `homer-research-hs2` (Lua filter, separate DBs `homer_data2`/`homer_config2`).

**Cleanup:** `docker rm -f homer-research-heplify homer-research-hs homer-research-hs2 homer-research-db && docker network rm homer-research-net`. Afterwards `docker ps -a | grep -c homer-research` returned 0. No `pbx-*` resource was touched.

**Verdict:** CONFIRMED (measured). Limits: synthetic traffic, one PostgreSQL version (11), call table only (registration/default have the same index layout but were not sized).
