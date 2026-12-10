#!/usr/bin/env bash
# Removes the monitoring agent. Keeps /etc/monitoring-agent unless --purge.
set -euo pipefail
[ "$(id -u)" -eq 0 ] || { echo "run as root"; exit 1; }
systemctl disable --now monitoring-agent 2>/dev/null || true
rm -f /etc/systemd/system/monitoring-agent.service /usr/local/bin/monitoring-agent
systemctl daemon-reload
if [ "${1:-}" = "--purge" ]; then rm -rf /etc/monitoring-agent; userdel monitoring-agent 2>/dev/null || true; fi
echo "monitoring-agent removed"
