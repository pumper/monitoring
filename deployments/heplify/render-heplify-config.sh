#!/usr/bin/env bash
# Renders /etc/heplify/heplify.json from heplify.json.tmpl and heplify.env.
# Builds the BPF filter "only SIP ports of the FreeSWITCH profiles [and only these peers]".
# Usage: render-heplify-config.sh heplify.env heplify.json.tmpl > heplify.json
set -euo pipefail
ENVF="$1"; TMPL="$2"
set -a; . "$ENVF"; set +a
: "${NODE_ID:?}" "${MONITORING_HEP_HOST:?}" "${SIP_PORTS:?}"
HEP_CAPTURE_ID="${HEP_CAPTURE_ID:-2001}"
HOMER_HEP_TLS_PORT="${HOMER_HEP_TLS_PORT:-9061}"
SIPKPI_HEP_TLS_PORT="${SIPKPI_HEP_TLS_PORT:-9063}"
HEPLIFY_DEVICE="${HEPLIFY_DEVICE:-any}"

ports=""
for p in $SIP_PORTS; do
  [[ "$p" =~ ^[0-9]{1,5}$ ]] || { echo "bad port $p" >&2; exit 1; }
  ports="${ports:+$ports or }port $p"
done
# Exclude HEP traffic to the monitoring server itself.
bpf="((udp or tcp) and ($ports) and not port $HOMER_HEP_TLS_PORT and not port $SIPKPI_HEP_TLS_PORT)"
if [ -n "${TRUNK_PEERS:-}" ]; then
  peers=""
  for h in $TRUNK_PEERS; do
    [[ "$h" =~ ^[0-9a-fA-F:.]+(/[0-9]{1,3})?$ ]] || { echo "bad peer $h" >&2; exit 1; }
    if [[ "$h" == */* ]]; then peers="${peers:+$peers or }net $h"; else peers="${peers:+$peers or }host $h"; fi
  done
  bpf="($bpf and ($peers))"
fi
# RTCP (RFC 3550): version 2, packet type 200-204 (SR/RR/SDES/BYE/APP) in the second
# payload byte, on the RTP port range. Matched in the kernel so RTP media itself
# never reaches heplify. Needs RTP_MIN_PORT/RTP_MAX_PORT (defaults below).
RTP_MIN_PORT="${RTP_MIN_PORT:-16384}"; RTP_MAX_PORT="${RTP_MAX_PORT:-32768}"
[[ "$RTP_MIN_PORT" =~ ^[0-9]{1,5}$ && "$RTP_MAX_PORT" =~ ^[0-9]{1,5}$ ]] || { echo "bad rtp port range" >&2; exit 1; }
if [ "${CAPTURE_RTCP:-true}" = "true" ]; then
  rtcp="(udp and portrange $RTP_MIN_PORT-$RTP_MAX_PORT and (udp[8] & 0xc0) = 0x80 and udp[9] >= 200 and udp[9] <= 204)"
  if [ -n "${peers:-}" ]; then rtcp="($rtcp and ($peers))"; fi
  bpf="($bpf) or $rtcp"
fi
# Keep non-first IP fragments of large UDP SIP messages (they carry no ports);
# heplify reassembles them (ipfragments=true).
bpf="$bpf or (udp and ip[6:2] & 0x1fff != 0)"
disc="[]"
if [ -n "${HEPLIFY_CAPTURE_DISCARD_METHODS:-}" ]; then
  disc="[$(echo "$HEPLIFY_CAPTURE_DISCARD_METHODS" | tr ',' '\n' | sed '/^$/d' | sed 's/.*/"&"/' | paste -sd, -)]"
fi
SIP_MIN_PORT=$(for p in $SIP_PORTS; do echo "$p"; done | sort -n | head -1)
SIP_MAX_PORT=$(for p in $SIP_PORTS; do echo "$p"; done | sort -n | tail -1)
export SIP_MIN_PORT SIP_MAX_PORT RTP_MIN_PORT RTP_MAX_PORT
export NODE_ID HEP_CAPTURE_ID MONITORING_HEP_HOST HOMER_HEP_TLS_PORT SIPKPI_HEP_TLS_PORT HEPLIFY_DEVICE
export HEPLIFY_BPF="$bpf" HEPLIFY_CAPTURE_DISCARD_METHODS_JSON="$disc"
envsubst '${SIP_MIN_PORT} ${SIP_MAX_PORT} ${RTP_MIN_PORT} ${RTP_MAX_PORT} ${NODE_ID} ${HEP_CAPTURE_ID} ${MONITORING_HEP_HOST} ${HOMER_HEP_TLS_PORT} ${SIPKPI_HEP_TLS_PORT} ${HEPLIFY_DEVICE} ${HEPLIFY_BPF} ${HEPLIFY_CAPTURE_DISCARD_METHODS_JSON}' < "$TMPL"
