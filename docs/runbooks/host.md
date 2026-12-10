# Runbook: PBX host CPU and memory

> Read-only rule: the monitoring system never changes FreeSWITCH or the PBX
> host. Do not kill or renice FreeSWITCH from a monitoring runbook.
>
> Thresholds in `alerts.yml` are **placeholders** (tune to SLA and baseline).

## Alerts

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `HostCPUHigh` | `max by (node_id) (host_cpu_percent) > 85` | 10m | warning |
| `HostMemoryHigh` | `max by (node_id) (host_memory_used_bytes / host_memory_total_bytes) > 0.9` (used = total - available) | 10m | warning |

Disk alerts are in [disk.md](disk.md).

## Meaning

Host metrics are read by the agent from `/proc` and `/sys` every
`host.interval` (default 15 s) and carried to the server. Process groups
(`host.groups`, default `freeswitch`, `heplify`, `monitoring-agent`) show which
process uses the resources.

## First checks

Dashboard: **PBX Host and services** ("Host CPU %", "Host memory", "Process
group CPU % (of one core)", "Process group RSS", "Network bytes/s",
"FreeSWITCH sessions headroom %").

On the PBX host:

```bash
top -b -n1 | head -20
systemctl show -p CPUUsageNSec,MemoryCurrent monitoring-agent heplify
fs_cli -x "status"      # read-only
```

## Likely causes and actions

| Cause | Evidence | Action |
|---|---|---|
| Call load | freeswitch group CPU tracks CPS/concurrent | capacity planning ([capacity.md](capacity.md)) |
| Monitoring components | `monitoring-agent` or `heplify` group high | they are capped by systemd (`CPUQuota=50%`, `MemoryMax=512M` each); measure with runbook R3; consider the optional capture-side discard for heplify |
| Other processes / containers on the host | other groups high | add a group (`cgroup` or `cmdline` regexp) in `host.groups` to see them |
| Memory leak in a process | RSS of one group rising steadily | report to the owner of that process |
