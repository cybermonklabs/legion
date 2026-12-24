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
fill_log="$scratch/coverage-fill.log"
serve="${COVERAGE_SCALE_SERVE:-}"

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
DISPATCH_COVERAGE_SCALE_URL="$LEGION_TEST_PG_DSN" \
  go test -count=1 -v -tags testhooks -timeout 3h -run '^TestCoverageStatementScale$' ./internal/dispatch/embedqueue/ 2>&1 | tee "$log"
status=${PIPESTATUS[0]}
set -e

serve_status=0
copy=''
if [ "$serve" = 1 ]; then
  copy="$(sed -n 's/^coverage-scale-database: //p' "$log" | tail -n 1)"
  if [ -z "$copy" ]; then
    echo "coverage-scale.sh: COVERAGE_SCALE_SERVE=1, but the test printed no coverage-scale-database: line, so there is no copy to start the server on; $log holds its output" >&2
    serve_status=1
  else
    set +e
    DISPATCH_COVERAGE_FILL_URL="$server/$copy?sslmode=disable" \
      go test -count=1 -v -tags testhooks -timeout 3h -run '^TestTheServerFillsTheCoverageCountsAtScale$' ./cmd/dispatch/ 2>&1 | tee "$fill_log"
    serve_status=${PIPESTATUS[0]}
    set -e
    if ! psql "$LEGION_TEST_PG_DSN" -X -q -v ON_ERROR_STOP=1 -c "drop database if exists $copy"; then
      echo "coverage-scale.sh: the copy $copy was not dropped" >&2
      if [ "$serve_status" -eq 0 ]; then
        serve_status=1
      fi
    fi
  fi
fi

if summary="$(grep '^coverage-scale: ' "$log")"; then
  printf '%s\n' "$summary"
else
  echo "coverage-scale.sh: the test printed no coverage-scale: line, so there is no result to judge; $log holds its output" >&2
  if [ "$status" -eq 0 ]; then
    status=1
  fi
fi
if [ -n "$copy" ]; then
  if lines="$(grep '^fill-length: ' "$fill_log")"; then
    printf '%s\n' "$lines"
  else
    echo "coverage-scale.sh: the server test printed no fill-length: line, so there is no start to judge; $fill_log holds its output" >&2
    if [ "$serve_status" -eq 0 ]; then
      serve_status=1
    fi
  fi
fi
if [ "$status" -eq 0 ]; then
  status=$serve_status
fi
exit "$status"
