# Runbook: media quality (RTP loss, MOS)

> Read-only rule: the monitoring system never changes FreeSWITCH, codecs or
> RTP settings.
>
> Thresholds in `alerts.yml` are **placeholders** (tune to SLA and baseline).

## Alerts

| Alert | Expression (summary) | for | severity |
|---|---|---|---|
| `RTPLossHigh` | `node:pbx_rtp_loss_percent:rate15m > 1` per `node_id, dir` = lost / expected RTP packets (production) | 15m | warning |
| `MOSBelowThreshold` | `node:pbx_mos_below_3_5_percent:rate15m > 5` = share of relayed calls with worst-direction MOS <= 3.5 | 15m | warning |

`dir` is `a` (from the caller side) or `b` (from the callee side).

## Meaning

- RTP statistics come from FreeSWITCH's per-leg counters in
  CHANNEL_HANGUP_COMPLETE (`rtp_audio_in_*`), present for calls whose media is
  relayed through FreeSWITCH, **without RTCP** (VERIFICATION.md V3).
- Bypassed calls have no RTP statistics and are counted separately ("Answered
  calls by media handling").
- MOS is this project's E-model (ITU-T G.107) from loss and burst ratio for
  PCMA/PCMU; one-way delay is **not measured** (no RTCP, no packet capture) and
  `media.assumed_one_way_delay_ms` in `config/kpi.yaml` defaults to 0. It is
  not FreeSWITCH's `rtp_audio_in_mos`.
- Statistics arrive at hangup, so long calls report late.

## First checks

Dashboard: **PBX Media quality** ("RTP loss %", "MOS (E-model, worst
direction) P05 / P50", "Calls below MOS 3.5 %", "Answered calls by media
handling", "System-added loss % and jitter (per slot)", "R-factor").

**PBX Call search** -> **PBX Call detail** for affected calls (per-leg RTP JSON).
**PBX Host and services** (CPU and network of the PBX host at the same time).

## Likely causes and actions

| Cause | Evidence | Action |
|---|---|---|
| Loss on carrier side | loss high in `dir` from the trunk only, one gateway | escalate to carrier |
| Loss on access network of phones/PBXs | loss from the caller side, specific customers | customer network |
| PBX host overloaded | system-added loss high, CPU high | see [host.md](host.md); PBX operations |
| Network interface errors | interface `rx_errs`/`rx_drop`/`tx_errs`/`tx_drop` in the agent's host samples (`node_samples`, kind `host`) | PBX host network |
