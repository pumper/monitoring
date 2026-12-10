#!/bin/sh
# Renders the provisioned dashboards with the HOMER public URL, then starts
# Grafana. Grafana does not expand environment variables inside dashboard
# JSON, so the deep-link base is substituted here. The source directory is
# read-only; the rendered copy lives on a tmpfs and is rebuilt on every start.
set -eu
src=/etc/grafana/dashboards-src
dst=/run/grafana-dashboards
url="${HOMER_PUBLIC_URL:-}"
case "$url" in
  https://*|http://*) ;;
  *) echo "grafana-entrypoint: HOMER_PUBLIC_URL must be an http(s) URL" >&2; exit 1 ;;
esac
# The URL lands inside a SQL string literal ('...'); refuse quotes and backslashes.
case "$url" in
  *\'*|*\\*|*\"*|*'|'*) echo "grafana-entrypoint: HOMER_PUBLIC_URL contains forbidden characters" >&2; exit 1 ;;
esac
hours="${HOMER_RETENTION_HOURS:-72}"
case "$hours" in
  ''|*[!0-9]*) echo "grafana-entrypoint: HOMER_RETENTION_HOURS must be a whole number" >&2; exit 1 ;;
esac
mkdir -p "$dst"
rm -f "$dst"/*.json
for f in "$src"/*.json; do
  sed -e "s|__HOMER_PUBLIC_URL__|${url%/}|g" -e "s|__HOMER_RETENTION_HOURS__|${hours}|g" "$f" > "$dst/$(basename "$f")"
done
exec /run.sh "$@"
