#!/usr/bin/env bash
set -euo pipefail

launcher=$1 postgres=$2 locale=$3 clock=$4 snapshot=$5
clock_reader=$6 tar=$7 builder=$8 workspace=$9 archive=${10} fingerprint=${11}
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
  -c autovacuum=off -c checkpoint_timeout=1d -c max_wal_size=16GB -c wal_level=minimal -c max_wal_senders=0 \
  -c max_parallel_maintenance_workers=0 -c max_parallel_workers_per_gather=0 \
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
  DISPATCH_FLAT_COST_BUILD_FINGERPRINT="$PWD/$fingerprint" DISPATCH_FLAT_COST_BUILD_TIME=$fixed \
  TMPDIR=$work TEST_TMPDIR=$work TEST_SRCDIR=$runfiles TEST_WORKSPACE=$workspace RUNFILES_DIR=$runfiles \
  PATH="$PWD/$bin:$PATH" \
  "$builder" -test.v -test.timeout=5m -test.run='^TestThePrioritiesReadCostDoesNotGrowWithTheIssues$'

"$bin/pg_ctl" -D "$data" -w -m fast stop

# The stopped cluster does not need the old WAL or files containing process-local state.
FIXED_CLOCK=$fixed LD_PRELOAD=$PWD/$clock "$bin/pg_resetwal" -D "$data"
(cd "$data" && find . -mindepth 1 ! -name postmaster.opts ! -name pgstat.stat ! -name pg_internal.init -print0) |
  LC_ALL=C sort -z |
  "$tar" --zstd -cf "$archive" --null --no-recursion -T - --format=ustar --mtime=@0 \
    --uid=0 --gid=0 --uname='' --gname='' -C "$data"
