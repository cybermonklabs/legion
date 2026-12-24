#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

scratch="${COVERAGE_SCALE_SCRATCH:-/scratch}"
server='postgres://legion_test@127.0.0.1:5433'
export LEGION_TESTPG_DIR="$scratch/testpg"
export LEGION_TEST_PG_DSN="$server/legion_test?sslmode=disable"
export GOCACHE="$scratch/go-build"
export GOTMPDIR="$scratch/go-tmp"
export GOMODCACHE="$scratch/go-mod"
mkdir -p "$LEGION_TESTPG_DIR" "$GOCACHE" "$GOTMPDIR" "$GOMODCACHE"
log="$scratch/coverage-scale.log"

if pg_isready -q -h 127.0.0.1 -p 5433; then
  echo "coverage-scale.sh: a Postgres already answers on 127.0.0.1:5433; this script starts its own there, in a Job, never beside another server (an issue pod's own)" >&2
  exit 1
fi
legion-testpg ensure
psql "$LEGION_TEST_PG_DSN" -X -A -t -c 'select version()'
psql "$LEGION_TEST_PG_DSN" -X -A -t -c "select name || ' = ' || current_setting(name) from pg_settings
  where name in ('shared_buffers', 'work_mem', 'maintenance_work_mem', 'jit', 'max_parallel_workers_per_gather', 'effective_cache_size')
  order by name"

set +e
env -u COVERAGE_SCALE_SERVE DISPATCH_COVERAGE_SCALE_URL="$LEGION_TEST_PG_DSN" \
  go test -count=1 -v -tags testhooks -timeout 3h -run '^TestCoverageStatementScale$' ./internal/dispatch/embedqueue/ 2>&1 | tee "$log"
status=${PIPESTATUS[0]}
set -e

if summary="$(grep '^coverage-scale: ' "$log")"; then
  printf '%s\n' "$summary"
else
  echo "coverage-scale.sh: the test printed no coverage-scale: line, so there is no result to judge; $log holds its output" >&2
  if [ "$status" -eq 0 ]; then
    status=1
  fi
fi
exit "$status"
