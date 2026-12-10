#!/usr/bin/env bash
# Creates deployments/server/secrets/* with random values (mode 0600) when
# missing. Never overwrites. Prints how to register agent tokens.
set -euo pipefail
D="$(cd "$(dirname "$0")/../deployments/server" && pwd)/secrets"
mkdir -p "$D"; chmod 700 "$D"
rnd() { head -c 32 /dev/urandom | base64 | tr -d '/+=' | head -c 40; }
# Host protection is the 0700 secrets DIRECTORY (owned by the deploying admin).
# The files themselves are 0644 because docker compose (non-swarm) bind-mounts
# file secrets with their host mode and owner, and the containers run as
# different uids (grafana 472, monitor 10001, postgres 70, ...).
mk() { [ -f "$D/$1" ] || { printf '%s' "$2" > "$D/$1"; echo "created $1"; }; chmod 644 "$D/$1"; }
mk postgres_password "$(rnd)"
mk grafana_ro_password "$(rnd)"
mk mon_api_password "$(rnd)"
mk homer_db_password "$(rnd)"
mk homer_admin_password "$(rnd)"
mk grafana_admin_password "$(rnd)"
mk number_hash_key "$(rnd)$(rnd)"
mk alert_smtp_password "change-me"
mk alert_webhook_url "http://127.0.0.1:9/disabled"
mk monitoring_dsn "postgres://monitoring:$(cat "$D/postgres_password")@postgres:5432/monitoring?sslmode=disable"
mk api_dsn "postgres://mon_api:$(cat "$D/mon_api_password")@postgres:5432/monitoring?sslmode=disable"
mk homer_dsn "postgres://homer:$(cat "$D/homer_db_password")@homer-db:5432/homer_data?sslmode=disable"
mk ingest_tokens.yaml "agents: []
"
mk api_tokens.yaml "tokens: []
"
if [ ! -f "$D/hep_tls.crt" ]; then
  echo "NOTE: put the HEP TLS certificate/key for \$MONITORING_DOMAIN in $D/hep_tls.crt and hep_tls.key"
  echo "      (self-signed for testing: scripts/make-test-ca.sh)"
fi
echo "add an agent: scripts/new-agent-token.sh <node_id>"
