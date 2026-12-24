# Glossary: the terms used in the dashboards

Plain-language explanations. The exact formulas are in [kpi-catalog.md](kpi-catalog.md).
Where this page says *rule of thumb*, the figure is general telephony guidance, not a
limit configured or measured by this system.

## 1. How a call is split

```
caller ──A-leg──► FreeSWITCH (the PBX) ──B-leg──► called party
```

| Term | Meaning |
|---|---|
| **Leg** | One side of a call (one FreeSWITCH channel). |
| **A-leg / B-leg** | The incoming side / the outgoing side. |
| **Trunk, gateway** | The link to a carrier or another PBX. |
| **Trunk side / other side** | In the Gateway report: the selected gateway's leg, and the opposite leg (usually the phone). |
| **Inbound / outbound** | From a trunk into the PBX / from the PBX out to a trunk. |
| **Transit** | In from one trunk and out to another. |
| **Bid** | An INVITE received from a trunk. |
| **Seizure** | An INVITE sent on a trunk. |
| **Attempts** | Bids plus seizures for the selected gateway. |
| **Bypass media** | Audio goes directly between the two ends, so the PBX cannot measure it. |

## 2. Statistics: avg, P05, P50, P95, P99

A percentile is the value that a given share of calls is at or below.

| Label | Meaning | Mostly used for |
|---|---|---|
| **avg** | The sum divided by the count. It can hide a few very bad calls. | everything |
| **min / max** | The single lowest / highest value. | MOS min, jitter max |
| **P05** | 5% of calls are at or below it. | MOS, where **low** is bad |
| **P50** | The median: half are at or below it. | the typical call |
| **P95** | 95% are at or below it; 5% are worse. | jitter and delay, where **high** is bad |
| **P99** | 99% are at or below it; 1% are worse. | delay |

Example: PDD P95 = 2900 ms means 95 of 100 calls waited 2.9 s or less.

- With few calls, P95 is close to the worst call. With one call, all figures are equal.
- Do not average percentiles. For a daily P95, group by 1 day.
- The Gateway report computes percentiles from individual calls. Dashboards built on
  histograms estimate them from fixed buckets, so they are approximate.

## 3. Signaling delays (milliseconds)

Signaling is the setup messages (SIP), not the voice.

```
PBX creates outgoing leg ─► INVITE ─► 180/183 (ringing) ─► 200 OK (answered)
└ D_create ┘                └── SRD / PDD ──┘
                            └────────── answer delay ──────────┘
```

| Term | Full name | Meaning |
|---|---|---|
| **D_create** | creation delay | From the incoming leg being created to the outgoing INVITE. This is the PBX's own processing time. |
| **SRD** | Session Request Delay (RFC 6076) | From creating the outgoing leg to the first `180 Ringing` or `183 Session Progress`. |
| **PDD** | Post-Dial Delay | Like SRD, but an answer (`200 OK`) also counts when nothing rang first. It is the silence the caller hears after dialing. |
| **Answer delay** | | From creating the outgoing leg to the answer. It includes ringing time. |

A high D_create points at the PBX. A high SRD or PDD mostly points at the carrier or the
far network. Rule of thumb for PDD: under 3 s is fine, over 6 s is poor.

## 4. Call duration

| Term | Full name | Meaning |
|---|---|---|
| **AHT** | Average Holding Time | From the outgoing INVITE to hangup, including ringing. |
| **ACT** | Average Call Time | From answer to hangup (talk time), answered calls only. |

## 5. Voice quality

Measured on the audio (RTP). The Gateway report's loss and MOS describe the audio
received **from the trunk**.

| Term | Meaning |
|---|---|
| **RTP / RTCP** | The voice packets / small periodic reports about their quality (every 5 s). |
| **Packet loss** | Share of voice packets that did not arrive. Based on FreeSWITCH's flaw counter, which adds a penalty for consecutive losses, so it is approximate. |
| **Jitter** | How unevenly packets arrive. Here it is the root of FreeSWITCH's maximum inter-arrival variance, so it is **not** the RFC 3550 jitter that Wireshark shows. |
| **RTT** | Round-Trip Time: PBX to the far end of one leg and back, from RTCP. Half of it only estimates one-way delay. Empty when the far end does not echo the reports. |
| **MOS** | Mean Opinion Score, 1 (bad) to 4.5 (best). Calculated from loss and codec, not from people listening. |
| **R-factor** | The E-model score (ITU-T G.107) that MOS is derived from, about 0 to 93. |
| **E-model** | The formula that turns network figures into R and MOS. |
| **Ie, Bpl** | Codec settings in the E-model: the codec's own impairment, and how well it tolerates loss. |
| **PCMA, PCMU** | G.711 codecs. A clean call scores about 4.41. |

Rule of thumb for MOS: 4.0 and above is good, 3.5 to 4.0 is acceptable, below 3.5 is poor.

Not measured: one-way delay, and delay or jitter added inside FreeSWITCH. The MOS
therefore ignores delay. Codecs without E-model settings get no MOS.

## 6. SIP responses

| Class | Meaning | Common examples |
|---|---|---|
| **2xx** | Success | 200 OK |
| **3xx** | Redirected | 302 Moved |
| **4xx** | Request failed | 403 Forbidden, 404 Not Found, 408 Timeout, 480 Unavailable, 486 Busy, 487 Cancelled |
| **5xx** | Server or carrier failure | 500, 503 Service Unavailable |
| **6xx** | Refused everywhere | 603 Declined |
| **no final** | No final response was recorded. | |

| Term | Meaning |
|---|---|
| **INVITE** | The request that starts a call. |
| **OPTIONS** | A keep-alive "ping" to check that a peer is up. |
| **REGISTER** | A phone or trunk signing in. |
| **Retransmission** | The same message sent again because no reply arrived. |

## 7. Success ratios (percent)

| Term | Full name | Meaning |
|---|---|---|
| **ASR** | Answer Seizure Ratio | Answered outbound calls out of all outbound attempts. |
| **ABR** | Answer Bid Ratio | Answered inbound calls out of all inbound attempts. |
| **NER** | Network Effectiveness Ratio | Outbound attempts that the network delivered: answered, busy, no answer or a definite refusal. |
| **SER** | Session Establishment Ratio | Final 200 out of INVITEs, leaving out redirects. |
| **SEER** | Session Establishment Effectiveness Ratio | Like SER, but busy and declined also count. |
| **ISA** | Ineffective Session Attempts | INVITEs ending in 408, 500, 503 or 504. Lower is better. |
| **Internal blocking** | | Calls the PBX itself failed to forward. |

A low ASR with a high NER usually means people did not answer, not that the network failed.

## 8. Load and capacity

| Term | Meaning |
|---|---|
| **CPS** | Calls Per Second (new attempts). |
| **Concurrent calls** | Calls in progress at the same moment. |
| **Erlang** | Traffic amount: 1 Erlang is one line busy for the whole period. |
| **Sessions** | FreeSWITCH channels in use. A bridged call uses two. |

## 9. System parts

| Term | Meaning |
|---|---|
| **ESL** | FreeSWITCH's event interface, which the agent reads. |
| **HEP** | The protocol that carries copies of SIP and RTCP packets to the server. |
| **heplify** | Captures those packets on the PBX host. |
| **HOMER** | Stores them and shows the SIP message flow of a call. |
| **sip-kpi** | Computes SIP and RTCP figures from the same copies. |
| **KPI** | Key Performance Indicator: a measured figure. |
