#!/usr/bin/env bash
set -euo pipefail

launcher=$1 postgres=$2 locale=$3 clock=$4 snapshot=$5
clock_reader=$6 tar=$7 builder=$8 workspace=$9 small=${10} large=${11} fingerprint=${12}
work=$(mktemp -d /tmp/dispatch-flat-cost.XXXXXXXX)
data=$work/pg-5432
log=$work/postgres.log
bin=$(dirname -- "$postgres")
trap '[[ ! -f $data/postmaster.pid ]] || "$bin/pg_ctl" -D "$data" -w -m immediate stop >&2 || true; rm -rf -- "$work"' EXIT

fixed=$("$clock_reader" clock)
FIXED_CLOCK=$fixed LD_PRELOAD=$PWD/$clock RUNFILES_DIR=$PWD \
  POSTGRES=$postgres LOCALE_CTYPE=$locale PORT=5432 TEST_TMPDIR=$work \
  PG_SNAPSHOT_ARCHIVE=$snapshot PG_SNAPSHOT_TAR=$tar \
  bash "$launcher" -c listen_addresses= -c unix_socket_directories="$work" \
  >"$log" 2>&1 &
server=$!
end=$((SECONDS + 120))
until "$bin/pg_isready" -q -h "$work" -p 5432; do
  if ! kill -0 "$server" 2>/dev/null || ((SECONDS >= end)); then
    cat "$log" >&2
    exit 1
  fi
  sleep 0.05
done

url="postgres://postgres@localhost/postgres?host=$work&sslmode=disable"
runfiles=$PWD/$builder.runfiles
DISPATCH_TEST_DATABASE_URL=$url BROKER_TEST_DATABASE_URL=$url DISPATCH_TEST_BAZEL_TEMPLATE=1 \
  DISPATCH_FLAT_COST_BUILD_SMALL="$PWD/$small" DISPATCH_FLAT_COST_BUILD_LARGE="$PWD/$large" \
  DISPATCH_FLAT_COST_BUILD_FINGERPRINT="$PWD/$fingerprint" DISPATCH_FLAT_COST_BUILD_TIME=$fixed \
  DISPATCH_FLAT_COST_POSTGRES="$PWD/$postgres" \
  TMPDIR=$work TEST_TMPDIR=$work TEST_SRCDIR=$runfiles TEST_WORKSPACE=$workspace RUNFILES_DIR=$runfiles \
  PATH="$PWD/$bin:$PATH" \
  "$builder" -test.v -test.timeout=5m -test.run='^TestThePrioritiesReadCostDoesNotGrowWithTheIssues$'

"$bin/pg_ctl" -D "$data" -w -m fast stop
