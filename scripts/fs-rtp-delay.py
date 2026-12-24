#!/usr/bin/env python3
"""Delay added by FreeSWITCH to relayed audio, from a capture taken on the PBX.

Usage: fs-rtp-delay.py capture.pcap PBX_IP [PBX_IP ...]
An audio packet arriving at a PBX address is matched with the first later packet
leaving a PBX address with the same payload, so both legs need the same codec.
Repeated payloads (silence) are skipped. Standard library only.
"""
import socket
import struct
import sys

LINK_HDR = {1: (14, 12), 113: (16, 14), 276: (20, 0)}  # linktype: (length, ethertype offset)


def packets(path):
    with open(path, "rb") as f:
        head = f.read(24)
        magics = {b"\xd4\xc3\xb2\xa1": ("<", 1e-6), b"\xa1\xb2\xc3\xd4": (">", 1e-6),
                  b"\x4d\x3c\xb2\xa1": ("<", 1e-9), b"\xa1\xb2\x3c\x4d": (">", 1e-9)}
        if len(head) < 24 or head[:4] not in magics:
            sys.exit("not a pcap file (write it with tcpdump -w)")
        end, frac = magics[head[:4]]
        link = struct.unpack(end + "I", head[20:24])[0]
        if link not in LINK_HDR:
            sys.exit(f"unsupported link type {link}")
        hlen, etype = LINK_HDR[link]
        while len(rec := f.read(16)) == 16:
            sec, sub, incl, _ = struct.unpack(end + "IIII", rec)
            data = f.read(incl)
            if data[etype:etype + 2] != b"\x08\x00":  # IPv4 only
                continue
            ip = data[hlen:]
            if len(ip) < 28 or ip[9] != 17:
                continue
            udp = ip[(ip[0] & 0x0F) * 4:]
            sport, dport, ulen = struct.unpack("!HHH", udp[:6])
            yield (sec + sub * frac, socket.inet_ntoa(ip[12:16]), sport,
                   socket.inet_ntoa(ip[16:20]), dport, udp[8:ulen])


def rtp_payload(d):
    if len(d) < 13 or d[0] >> 6 != 2 or 72 <= d[1] & 0x7F <= 76:  # not RTP, or RTCP
        return None
    off = 12 + 4 * (d[0] & 0x0F)
    if d[0] & 0x10:  # header extension
        if len(d) < off + 4:
            return None
        off += 4 + 4 * struct.unpack("!H", d[off + 2:off + 4])[0]
    p = d[off:]
    return p if len(p) >= 40 else None  # skips DTMF and comfort noise


def main():
    if len(sys.argv) < 3:
        sys.exit(__doc__)
    pbx = set(sys.argv[2:])
    arrived, repeated, delays, sent = {}, set(), {}, set()
    seen = 0
    for t, src, sport, dst, dport, data in packets(sys.argv[1]):
        p = rtp_payload(data)
        if p is None:
            continue
        seen += 1
        if dst in pbx:
            first = arrived.setdefault(p, (t, f"{src}:{sport}"))
            if first[0] != t:
                repeated.add(p)
        elif src in pbx and p in arrived and p not in sent:
            sent.add(p)
            t0, origin = arrived[p]
            ms = (t - t0) * 1000
            if 0 <= ms < 1000:
                delays.setdefault((origin, f"{dst}:{dport}"), []).append((p, ms))
    print(f"RTP packets read: {seen}")
    found = False
    for (a, b), v in sorted(delays.items()):
        ms = sorted(d for p, d in v if p not in repeated)
        if len(ms) < 10:
            continue
        found = True
        print(f"{a} -> {b}  packets={len(ms)} avg={sum(ms)/len(ms):.2f}ms "
              f"p95={ms[int((len(ms)-1)*0.95)]:.2f}ms max={ms[-1]:.2f}ms")
    if not found:
        print("no matches: check the PBX addresses, that the call was not bypassed, and that both legs use one codec")


if __name__ == "__main__":
    main()
