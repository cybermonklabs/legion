#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

: "${DISPATCH_SESSION_TITLES_SCALE_URL:?names the Postgres server the runs create their databases on}"
: "${DISPATCH_SESSION_TITLES_SCALE_NEWEST_EVENT_ID:?is the newest event id of production, read through GET /api/v1/events/log}"
export DISPATCH_SESSION_TITLES_SCALE_URL DISPATCH_SESSION_TITLES_SCALE_NEWEST_EVENT_ID
sessions="${DISPATCH_SESSION_TITLES_SCALE_SESSIONS:-110000 11000}"
export DISPATCH_SESSION_TITLES_SCALE_SESSIONS="$sessions"

scratch="${SESSION_TITLES_SCALE_SCRATCH:-/scratch}"
export GOCACHE="$scratch/go-build"
export GOTMPDIR="$scratch/go-tmp"
mkdir -p "$GOCACHE" "$GOTMPDIR"
log="$scratch/session-titles-scale.log"

psql "$DISPATCH_SESSION_TITLES_SCALE_URL" -X -A -t -c 'select version()'
psql "$DISPATCH_SESSION_TITLES_SCALE_URL" -X -A -t -c "select name || ' = ' || current_setting(name) from pg_settings
  where name in ('shared_buffers', 'work_mem', 'maintenance_work_mem', 'effective_cache_size', 'fsync', 'synchronous_commit',
                 'full_page_writes', 'wal_level', 'max_wal_size', 'jit', 'max_parallel_workers_per_gather')
  order by name"

set +e
timeout -k 10s 3h go test -count=1 -v -tags testhooks -run '^$' -bench '^BenchmarkSessionTitlesBootScale$' -benchtime=1x ./internal/dispatch/store/ 2>&1 | tee "$log"
status=${PIPESTATUS[0]}
set -e

runs=$(wc -w <<<"$sessions")
lines=$(grep -c '^session-titles-scale: ' "$log" || true)
grep '^session-titles-scale: ' "$log" || true
if [ "$lines" -lt "$runs" ]; then
  echo "session-titles-scale.sh: the test printed $lines session-titles-scale: lines for $runs runs, so a run has no result to judge; $log holds its output" >&2
  if [ "$status" -eq 0 ]; then
    status=1
  fi
fi
exit "$status"
