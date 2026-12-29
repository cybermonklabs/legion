#!/usr/bin/env bash
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
mapfile -t trials <"$here/lastseqfault-outside.txt"

[ -n "${LASTSEQFAULT_REPORT:-}" ] || {
  echo "lastseqfault-outside.sh: name the report's file in LASTSEQFAULT_REPORT" >&2
  exit 2
}
LASTSEQFAULT_REPORT="$(realpath -m -- "$LASTSEQFAULT_REPORT")"
export LASTSEQFAULT_REPORT
export LASTSEQFAULT_REQUIRE=1
LASTSEQFAULT_HEAD="${LASTSEQFAULT_HEAD:-$(git -C "$here" rev-parse HEAD)}"
export LASTSEQFAULT_HEAD

binaries="$(mktemp -d)"
trap 'rm -rf -- "$binaries"' EXIT
"$here/forced-order.sh" -norace -build-only "$binaries" ./internal/lastseqfault/
status=0
for trial in "${trials[@]}"; do
  "$here/forced-order.sh" -binaries "$binaries" -tests "$trial" -timeout 5m ./internal/lastseqfault/ || status=1
done
exit "$status"
