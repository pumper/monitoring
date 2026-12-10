#!/usr/bin/env python3
"""Sanitize captured ESL events (JSON lines) into test fixtures.

Masks phone numbers, IP addresses, host names, user names, SIP URIs and any
header whose name suggests credentials. Deterministic: the same input value
always maps to the same placeholder, so call/leg relationships survive.
Usage: sanitize-fixtures.py in.jsonl out.jsonl
"""
import json, re, sys, ipaddress

DROP = re.compile(r'(pass|secret|token|auth|digest|cred|nonce|realm)', re.I)
IP = re.compile(r'\b(\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3})\b')
NUM = re.compile(r'(?<![\d.\-])(\+?\d{5,15})(?![\d\-])|(?<=[A-Za-z]-)(\d{5,15})\b')
maps = {}

def ph(kind, v, fmt):
    m = maps.setdefault(kind, {})
    if v not in m:
        m[v] = fmt(len(m) + 1)
    return m[v]

def mask_ip(v):
    ip = ipaddress.ip_address(v)
    if ip.is_loopback or v.startswith('0.'):
        return v
    return ph('ip', v, lambda n: f'198.51.100.{n}')

def mask(k, v):
    if k in ('Event-Date-Timestamp', 'Event-Sequence') or k.endswith('-Time') or k.endswith('Timestamp') \
       or 'epoch' in k or 'msec' in k or 'sec' in k or k.startswith('Event-Calling') \
       or k in ('Core-UUID', 'Unique-ID', 'Uptime-msec') or re.fullmatch(r'[0-9a-f\-]{36}', v):
        return v
    for a, b in LITERALS.items():
        v = v.replace(a, b)
    v = UIP.sub(lambda m: mask_ip('.'.join(m.groups())).replace('.', '_'), v)
    v = IP.sub(lambda m: mask_ip(m.group(1)), v)
    v = NUM.sub(lambda m: ph('num', m.group(1) or m.group(2), lambda n: f'5550{n:06d}'), v)
    for host in HOSTS:
        v = v.replace(host, 'pbx-dev')
    return v

HOSTS = []
LITERALS = {}
for a in (sys.argv[3:] if len(sys.argv) > 3 else []):
    if '=' in a:
        k, v = a.split('=', 1)
        LITERALS[k] = v
    else:
        HOSTS.append(a)
UIP = re.compile(r'(\d{1,3})_(\d{1,3})_(\d{1,3})_(\d{1,3})')
out = open(sys.argv[2], 'w')
for line in open(sys.argv[1]):
    d = json.loads(line)
    s = {}
    for k, v in d.items():
        if DROP.search(k) and k not in ('variable_sip_auth_username',):
            continue
        if k in ('variable_sip_auth_username', 'variable_sip_user_agent'):
            continue
        s[k] = mask(k, v)
    out.write(json.dumps(s, sort_keys=True) + '\n')
