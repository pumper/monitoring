#!/usr/bin/env bash
# Installs the monitoring agent on a PBX host from a release directory that
# contains: monitoring-agent, SHA256SUMS, monitoring-agent.service,
# agent.yaml.example, agent.env.example (created by scripts/package-agent.sh).
# Usage: sudo ./install.sh [--start]
set -euo pipefail
cd "$(dirname "$0")"
[ "$(id -u)" -eq 0 ] || { echo "run as root"; exit 1; }

echo "verifying checksums"
sha256sum -c SHA256SUMS

id monitoring-agent >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin monitoring-agent
install -m 0755 -o root -g root monitoring-agent /usr/local/bin/monitoring-agent
install -d -m 0750 -o root -g monitoring-agent /etc/monitoring-agent
[ -f /etc/monitoring-agent/agent.yaml ] || install -m 0640 -o root -g monitoring-agent agent.yaml.example /etc/monitoring-agent/agent.yaml
[ -f /etc/monitoring-agent/agent.env ] || install -m 0600 -o root -g root agent.env.example /etc/monitoring-agent/agent.env
chmod 0600 /etc/monitoring-agent/agent.env
install -m 0644 monitoring-agent.service /etc/systemd/system/monitoring-agent.service
if [ -d docs ]; then install -d -m 0755 /usr/share/doc/monitoring-agent && install -m 0644 docs/*.md /usr/share/doc/monitoring-agent/; fi
systemctl daemon-reload
echo "installed. Edit /etc/monitoring-agent/agent.yaml and agent.env, then:"
echo "  set -a; . /etc/monitoring-agent/agent.env; set +a; /usr/local/bin/monitoring-agent -config /etc/monitoring-agent/agent.yaml -check-config"
echo "  systemctl enable --now monitoring-agent"
if [ "${1:-}" = "--start" ]; then systemctl enable --now monitoring-agent; fi
