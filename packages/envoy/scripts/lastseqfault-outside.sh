#!/usr/bin/env bash
# Runs the LoadLastSeq fault trials that no Bazel target runs, since one alone takes longer than a
# small target allows: lastseqfault_tests' outside list in BUILD.bazel, which the census holds.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
trials=(
  TestLastSeqFaultTheRoleClaim/every-copy/before-reads/envoy
  TestLastSeqFaultTheRoleClaim/every-copy/before-reads/planted-success
  TestLastSeqFaultTheRoleClaimBeforeLanding/every-copy/after-reads/envoy
  TestLastSeqFaultTheRoleClaimBeforeLanding/every-copy/after-reads/planted-success
)

[ -n "${LASTSEQFAULT_REPORT:-}" ] || {
  echo "lastseqfault-outside.sh: name the report's file in LASTSEQFAULT_REPORT" >&2
  exit 2
}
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
