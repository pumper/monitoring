#!/usr/bin/env bash
# TEST ONLY: creates a private CA and a server certificate for HEP TLS
# (deployments/server/secrets/hep_tls.{crt,key}, ca.pem for heplify).
set -euo pipefail
NAME="${1:?server name, e.g. monitor.example.com}"
D="$(cd "$(dirname "$0")/../deployments/server" && pwd)/secrets"
cd "$D"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 825 -subj "/CN=monitoring-test-ca" -keyout ca.key -out ca.pem 2>/dev/null
openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=$NAME" -keyout hep_tls.key -out hep.csr 2>/dev/null
printf 'subjectAltName=DNS:%s\nextendedKeyUsage=serverAuth\n' "$NAME" > ext.cnf
openssl x509 -req -in hep.csr -CA ca.pem -CAkey ca.key -CAcreateserial -days 825 -extfile ext.cnf -out hep_tls.crt 2>/dev/null
rm -f hep.csr ext.cnf ca.srl; chmod 600 ca.key; chmod 644 hep_tls.key; chmod 644 ca.pem hep_tls.crt
echo "created ca.pem (copy to /etc/heplify/ca.pem on PBX hosts), hep_tls.crt, hep_tls.key"
