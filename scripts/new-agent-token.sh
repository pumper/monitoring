#!/usr/bin/env bash
# Generates a token for an agent, appends its SHA-256 to ingest_tokens.yaml
# (the server stores only the hash) and prints the token ONCE.
# Rotation: run again for the same node (both tokens valid), deploy the new
# token to the agent, then mark the old entry "revoked: true".
set -euo pipefail
NODE="${1:?node_id}"
[[ "$NODE" =~ ^[A-Za-z0-9._-]{1,64}$ ]] || { echo "bad node_id"; exit 1; }
F="$(cd "$(dirname "$0")/../deployments/server" && pwd)/secrets/ingest_tokens.yaml"
TOK="$(head -c 32 /dev/urandom | base64 | tr -d '/+=' | head -c 43)"
HASH="$(printf '%s' "$TOK" | sha256sum | cut -d' ' -f1)"
grep -q '^agents: \[\]' "$F" 2>/dev/null && printf 'agents:\n' > "$F"
printf '  - node_id: %s\n    sha256: %s\n    revoked: false\n    # created %s\n' "$NODE" "$HASH" "$(date -u +%FT%TZ)" >> "$F"
chmod 644 "$F"  # directory is 0700; see init-secrets.sh
echo "token for $NODE (store it in /etc/monitoring-agent/agent.env as MONITORING_AGENT_TOKEN; it is not shown again):"
echo "$TOK"
