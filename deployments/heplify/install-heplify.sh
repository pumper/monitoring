#!/usr/bin/env bash
# Installs the pinned heplify binary as a hardened systemd service.
# Verifies the SHA256 of the binary against the pinned value below (from the
# upstream release's SHA256SUMS, recorded at pin time).
# Usage: sudo ./install-heplify.sh /path/to/heplify_linux_amd64 /path/to/heplify.env /path/to/ca.pem
set -euo pipefail
HEPLIFY_VERSION=2.1.2
HEPLIFY_SHA256="$(cat "$(dirname "$0")/heplify.sha256")"
BIN="$1"; ENVF="$2"; CA="$3"
[ "$(id -u)" -eq 0 ] || { echo "run as root"; exit 1; }
echo "$HEPLIFY_SHA256  $BIN" | sha256sum -c -
id heplify >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin heplify
install -m 0755 "$BIN" /usr/local/bin/heplify
install -d -m 0750 -o root -g heplify /etc/heplify
install -m 0640 -o root -g heplify "$CA" /etc/heplify/ca.pem
install -m 0640 -o root -g heplify "$ENVF" /etc/heplify/heplify.env
"$(dirname "$0")/render-heplify-config.sh" /etc/heplify/heplify.env "$(dirname "$0")/heplify.json.tmpl" > /etc/heplify/heplify.json
chown root:heplify /etc/heplify/heplify.json; chmod 0640 /etc/heplify/heplify.json
install -m 0644 "$(dirname "$0")/heplify.service" /etc/systemd/system/heplify.service
systemctl daemon-reload
echo "heplify $HEPLIFY_VERSION installed; review /etc/heplify/heplify.json, then: systemctl enable --now heplify"
