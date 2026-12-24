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
status=0
for build in linked without-fix; do
  "$here/forced-order.sh" -norace -build "$build" -build-only "$binaries/$build" ./internal/lastseqfault/
  for trial in "${trials[@]}"; do
    "$here/forced-order.sh" -binaries "$binaries/$build" -tests "$trial" -timeout 5m ./internal/lastseqfault/ || status=1
  done
done
exit "$status"
