#!/bin/sh
# Creates the read-only Grafana role and the API role with passwords from
# secret files. Runs once on an empty data volume.
set -eu
GRO="$(cat /run/monitoring-init/grafana_ro_password)"
API="$(cat /run/monitoring-init/mon_api_password)"
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" \
  -v gro="$GRO" -v api="$API" <<'SQL'
CREATE ROLE grafana_ro LOGIN PASSWORD :'gro';
CREATE ROLE mon_api LOGIN PASSWORD :'api';
ALTER ROLE grafana_ro SET default_transaction_read_only = on;
ALTER ROLE grafana_ro SET statement_timeout = '30s';
ALTER ROLE mon_api SET statement_timeout = '30s';
SQL
