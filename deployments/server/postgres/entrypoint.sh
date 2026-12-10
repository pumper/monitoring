#!/bin/sh
# Runs as root before the official entrypoint drops privileges: copy the role
# passwords into a postgres-readable tmpfs file used by the init script once.
set -eu
install -d -m 0700 -o postgres -g postgres /run/monitoring-init
for s in grafana_ro_password mon_api_password; do
  install -m 0400 -o postgres -g postgres "/run/secrets/$s" "/run/monitoring-init/$s"
done
exec docker-entrypoint.sh "$@"
