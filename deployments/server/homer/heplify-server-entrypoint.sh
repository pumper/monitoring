#!/bin/sh
# Reads the DB password from the secret file (heplify-server only reads env).
set -eu
HEPLIFYSERVER_DBPASS="$(cat /run/secrets/homer_db_password)"
export HEPLIFYSERVER_DBPASS
# Discard list: comma separated in env -> heplify-server expects a list; the
# env form of a []string in koding/multiconfig is comma separated.
cd /app 2>/dev/null || true
exec ./heplify-server
