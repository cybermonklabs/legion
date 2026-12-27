#!/usr/bin/env bash
set -euo pipefail

[ $# -eq 5 ] || {
  echo "usage: lastseqfault-without-fix.sh <secondbuild> <listing> <binaries> <tests> <package>" >&2
  exit 2
}
check=$TEST_SRCDIR/_main/$1
listing=$TEST_SRCDIR/_main/$2
binaries=$TEST_SRCDIR/_main/$3
tests=$4
package=$5

window=$("$check" inputs -build "$binaries" -listing "$listing")
if [ "$window" = closed ]; then
  echo "lastseqfault-without-fix.sh: the head is outside the two-build window, so no trial runs on build (2)" >&2
  exit 0
fi
packages/envoy/scripts/forced-order.sh -C packages/envoy -binaries "$binaries" -tests "$tests" -timeout "${TEST_TIMEOUT}s" "$package"
if [ -z "${LASTSEQFAULT_SLICES+set}" ]; then
  "$check" report -build "$binaries" -tests "$tests" -report "$TEST_UNDECLARED_OUTPUTS_DIR/lastseqfault-report.jsonl"
fi
