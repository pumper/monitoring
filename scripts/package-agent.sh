#!/usr/bin/env bash
# Builds the agent release tarball (agent + optional heplify) with SHA256SUMS.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="${1:-dev}"
OUT="$ROOT/dist/monitoring-agent-$VERSION-linux-amd64"
rm -rf "$OUT"; mkdir -p "$OUT"
MOD="$(cd "$ROOT" && go list -m)"
(cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X $MOD/internal/agent.Version=$VERSION" -o "$OUT/monitoring-agent" ./cmd/monitoring-agent)
cp "$ROOT"/deployments/agent/{monitoring-agent.service,agent.yaml.example,agent.env.example,install.sh,uninstall.sh} "$OUT/"
mkdir -p "$OUT/docs"
for d in install.md config-reference.md tls-auth.md known-limitations.md; do
  [ -f "$ROOT/docs/$d" ] && cp "$ROOT/docs/$d" "$OUT/docs/"
done
if [ -d "$ROOT/deployments/heplify" ]; then cp -r "$ROOT/deployments/heplify" "$OUT/heplify"; fi
(cd "$OUT" && sha256sum monitoring-agent > SHA256SUMS)
tar -C "$ROOT/dist" -czf "$OUT.tar.gz" "$(basename "$OUT")"
echo "$OUT.tar.gz"
