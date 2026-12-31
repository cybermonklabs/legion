#!/usr/bin/env bash
set -euo pipefail

[ $# -eq 3 ] || {
  echo "usage: lastseqfault-without-fix.sh <build directory> <tests> <package>" >&2
  exit 2
}
packages/envoy/scripts/forced-order.sh -C packages/envoy -binaries "$1" -tests "$2" -timeout "${TEST_TIMEOUT}s" "$3"
