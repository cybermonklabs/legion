#!/usr/bin/env bash
set -euo pipefail

if (($# != 6)); then
  echo 'usage: flat-cost-build.sh SOCKET_OR_CLOCK CLOCK_READER POSTGRES BUILDER WORKSPACE FINGERPRINT' >&2
  exit 2
fi
socket=$1 clock_reader=$2 postgres=$3 builder=$4 workspace=$5 fingerprint=$6
if [[ $socket == clock ]]; then
  exec "$clock_reader" clock
fi

url="postgres://postgres@localhost/postgres?host=$socket&sslmode=disable"
runfiles=$PWD/$builder.runfiles
DISPATCH_TEST_DATABASE_URL=$url BROKER_TEST_DATABASE_URL=$url DISPATCH_TEST_BAZEL_TEMPLATE=1 \
  DISPATCH_FLAT_COST_BUILD_FINGERPRINT="$PWD/$fingerprint" DISPATCH_FLAT_COST_BUILD_TIME=$FIXED_CLOCK \
  TMPDIR=$socket TEST_TMPDIR=$socket TEST_SRCDIR=$runfiles TEST_WORKSPACE=$workspace RUNFILES_DIR=$runfiles \
  PATH="$PWD/$(dirname -- "$postgres"):$PATH" \
  "$builder" -test.v -test.timeout=5m -test.run='^TestThePrioritiesReadCostDoesNotGrowWithTheIssues$'
