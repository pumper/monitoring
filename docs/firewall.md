# Firewall

## Monitoring server: inbound

Published ports in `deployments/server/docker-compose.yml`:

| Port | Service | Who needs it |
|---|---|---|
| 443/tcp | caddy | agents (ingest), operators (Grafana, HOMER, read API) |
| 80/tcp | caddy | only for ACME HTTP challenges / HTTP->HTTPS redirect; close it when `CADDY_TLS=internal` or when not needed |
| 9061/tcp | heplify-server, HEP over TLS | **PBX hosts only** |
| 9063/tcp | sip-kpi, HEP over TLS | **PBX hosts only** |

Nothing else is published. NATS, both PostgreSQL instances, Prometheus,
Alertmanager and all exporters live on internal docker networks.

Restrict 9061 and 9063 to the PBX addresses (the value you put in
`PBX_HEP_ALLOWLIST` in `.env`; compose does not apply that variable itself).
Docker publishes ports through its own iptables chains, which bypass the
host's `INPUT` chain; filter in the `DOCKER-USER` chain. Example with iptables
(`203.0.113.10` = PBX, `eth0` = public interface; adapt):

```bash
iptables -I DOCKER-USER -i eth0 -p tcp -m multiport --dports 9061,9063 -j DROP
iptables -I DOCKER-USER -i eth0 -p tcp -m multiport --dports 9061,9063 -s 203.0.113.10 -j ACCEPT
```

`DOCKER-USER` sees the container-side destination port; with the default
mappings (`9061:9061`, `9063:9063`) host and container ports are the same.
Make the rules persistent with your distribution's mechanism. Optionally also
limit 443 to agent addresses and operator networks.

As a second layer, sip-kpi refuses HEP from addresses outside `hep_allow`
(`deployments/server/sip-kpi.yaml`). heplify-server has no source allowlist and
no HEP authentication; the firewall is its only access control.

## PBX host

The agent and heplify need **outbound only**:

| Direction | Destination | Purpose |
|---|---|---|
| out tcp/443 | monitoring server | agent HTTPS ingest |
| out tcp/9061 | monitoring server | heplify HEP/TLS to HOMER |
| out tcp/9063 | monitoring server | heplify HEP/TLS to sip-kpi |
| loopback 8021 | FreeSWITCH ESL | agent (already local) |
| loopback 9781 | agent health endpoint | local diagnostics, must stay on 127.0.0.1 |
| loopback 9096 | heplify metrics | read by the agent |

No inbound port is needed on the PBX host for monitoring. Do not expose 9781
or 9096. Changing the PBX host firewall is a PBX operations task; monitoring
never changes it.
