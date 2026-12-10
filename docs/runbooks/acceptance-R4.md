# R4 - ESL reconnect after a FreeSWITCH restart

**Status: NOT YET EXECUTED.** No FreeSWITCH test instance was available for a
restart test (the live dev FreeSWITCH was used read-only and was never
restarted by this project). The results table is empty on purpose.

## Purpose

Show that the agent detects the loss of the event socket when FreeSWITCH
restarts, reconnects by itself with backoff, resubscribes, and that events
after the restart are correctly separated from those before it (new
`core_uuid`, Event-Sequence restarting).

The FreeSWITCH restart is performed **by the operator on a test host**. The
monitoring system itself never restarts, reloads or controls FreeSWITCH (the
agent's command allowlist is `status`, `show channels count`,
`show calls count`, `sofia status`, `sofia xmlstatus` and
`sofia xmlstatus profile|gateway <name>`; `internal/esl/allowlist.go`).

## Preconditions

- A **test** FreeSWITCH host, never production. Restarting FreeSWITCH drops
  every active call on it.
- Agent installed and connected ([../install.md](../install.md)).
- Relevant agent settings (`/etc/monitoring-agent/agent.yaml`, defaults from
  `internal/agent/config/config.go`): `esl.backoff_min` 1s, `esl.backoff_max`
  30s, `esl.read_timeout` 60s (HEARTBEAT arrives every 20 s).
- Optional: a little owner-supplied test traffic before and after the restart
  so lifecycle events exist on both sides.

## Procedure

```bash
HEALTH=127.0.0.1:9781
curl -s http://$HEALTH/healthz | jq '{connected,reconnects,last_event_at}'
journalctl -u monitoring-agent -f -o cat &          # watch "esl disconnected" / "esl connect failed" / "esl connected"
```

1. Note the current core UUID: `fs_cli -x "status"` does not print it; take it
   from the last HEARTBEAT on the server instead:

   ```sql
   -- on the monitoring DB (docker compose exec postgres psql -U monitoring -d monitoring)
   SELECT node_id, core_uuid, last_seen FROM nodes;
   ```

2. Restart FreeSWITCH the way the test host runs it, e.g.
   `systemctl restart freeswitch` or `docker restart <freeswitch-container>`.
   Record the UTC time `T0`.

3. Every 2 s for 2 minutes:

   ```bash
   curl -s http://$HEALTH/healthz | jq -c '{t:now|todate,connected,reconnects,reader_drops,last_event_at}'
   ```

4. Record `T1` = first time `connected` is `true` again, and the time of the
   first event after the restart (`last_event_at` moves forward; the first
   HEARTBEAT arrives within about 20 s of FreeSWITCH start).

5. Variant: stop FreeSWITCH for 3 minutes before starting it, to exercise the
   backoff ceiling (`backoff_max`). Expect reconnect attempts spaced up to 30 s
   ("esl connect failed" log lines) and reconnection within `backoff_max` of
   FreeSWITCH being ready.

6. On the server, confirm the new core UUID and that events before and after
   are both stored and not merged:

   ```sql
   SELECT node_id, core_uuid, last_seen FROM nodes;
   SELECT envelope->>'core_uuid' AS core, min(occurred_at), max(occurred_at), count(*)
     FROM raw_events WHERE node_id = '<node_id>' AND occurred_at > now() - interval '30 minutes'
     GROUP BY 1 ORDER BY 2;
   ```

7. Check that the alert `MonitoringAgentESLDisconnected` (for: 2m) fired only
   in the long-stop variant and resolved afterwards.

## Pass criteria

- The agent process never restarts (`systemctl show -p NRestarts monitoring-agent`
  unchanged).
- `connected` returns to `true` without operator action; `reconnects` increases.
- Reconnection happens within `backoff_max` (30 s by default) after FreeSWITCH's
  event socket accepts connections.
- Events after the restart carry the new `core_uuid`; no duplicates or merged
  legs across the restart (event ids include `core_uuid`).
- `reader_drops` stays 0.

## Results (fill in; not yet executed)

| Item | Value |
|---|---|
| Date / operator / FreeSWITCH version | |
| Restart method | |
| T0 restart (UTC) | |
| FreeSWITCH event socket ready (UTC) | |
| T1 agent `connected` again (UTC) | |
| Reconnect delay T1 - socket ready (s) | |
| `reconnects` before / after | |
| First event after restart (type, UTC) | |
| core_uuid before / after | |
| `NRestarts` before / after | |
| Long-stop variant: stop duration, reconnect delay, alert fired/resolved | |
| Verdict (PASS / FAIL) and notes | |
