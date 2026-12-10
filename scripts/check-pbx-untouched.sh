#!/usr/bin/env bash
# Records (baseline) or compares (check) the state of the Hosted PBX repository.
# This project never writes to that repository; this script proves it.
# Usage: scripts/check-pbx-untouched.sh baseline|check
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PBX_REPO_DIR="${PBX_REPO_DIR:-$ROOT/../hostedpbx}"
BASE="$ROOT/.pbx-baseline"
mode="${1:-check}"

if [ ! -d "$PBX_REPO_DIR/.git" ]; then
  echo "PBX_REPO_DIR=$PBX_REPO_DIR is not a git repository; nothing to check (facts from Monitoring.MD section 1 used instead)."
  exit 0
fi

snapshot() {
  echo "HEAD $(git -C "$PBX_REPO_DIR" rev-parse HEAD)"
  echo "STATUS-BEGIN"
  git -C "$PBX_REPO_DIR" status --porcelain
  echo "STATUS-END"
}

case "$mode" in
  baseline)
    snapshot > "$BASE"
    echo "baseline recorded for $PBX_REPO_DIR:"
    cat "$BASE"
    ;;
  check)
    if [ ! -f "$BASE" ]; then echo "no baseline ($BASE); run '$0 baseline' first"; exit 2; fi
    now="$(snapshot)"
    if diff -u "$BASE" <(echo "$now"); then
      echo "OK: PBX repository unchanged ($PBX_REPO_DIR, $(head -1 "$BASE"))"
    else
      echo "CHANGED: PBX repository differs from baseline (see diff above)"
      exit 1
    fi
    ;;
  *) echo "usage: $0 baseline|check"; exit 2;;
esac
