#!/usr/bin/env bash
# packages/envoy/scripts/coverage-scale.sh
#
# Times the search coverage counts' fill and recount, the statements of the counts that read every
# row they count, on a synthetic corpus at production's size and a larger scale, the recount in
# each of six states of embeddings (freshly vacuumed; about a third of its pages not all-visible
# after an ANALYZE; none all-visible after an ANALYZE; none all-visible while the statistics still
# record about half of them all-visible; and after an embedder change has dropped every vector,
# first with those statistics and then after an ANALYZE), times the builds of the two window
# indexes by their migrations' own statements, and fails when four times the fill at the largest
# scale passes coverageFillTimeout or four times the longest whole recount there passes
# coverageRecountTimeout, stating the corpus size at which the recount would reach its bound.
# It runs the Bazel coverage-measure command on a Postgres of its own. The worker needs Bazel
# (or Bazelisk as bazel), the PostgreSQL 18 server with pgvector, and legion-testpg.
# An issue pod already uses 127.0.0.1:5433 and lacks the disk for a production-sized corpus.
# The script refuses to start wherever a server already answers on that port.
#
# COVERAGE_SCALE_SCRATCH (default /scratch) holds the server's data, Bazel's output and the logs.
# DISPATCH_COVERAGE_SCALES (default "1 2") lists the scales, space-separated.
#
# COVERAGE_SCALE_SERVE=1 passes --serve to coverage-measure, which copies the largest corpus
# with done_at unset and prints its name on a line starting `coverage-scale-database:`.
# The script runs dispatch-measure on that copy, even when the scale measurement fails its
# timing verdict. Dispatch starts twice: once to fill and once to recount. The command prints
# `fill-length:` results, and the script drops the copy afterward. For a negative control, set
# DISPATCH_TEST_COVERAGE_FILL_TIMEOUT to pass a shorter --fill-timeout to both starts.
# While the largest scale runs, its copy needs as much disk as its original database.
#
# It repeats the `coverage-scale:` and `fill-length:` lines at the end. It exits with the scale
# command's status, or with the Dispatch measurement's status if the scale command succeeded.
# Missing results or a copy that could not be dropped also make the script fail.
set -euo pipefail

cd "$(dirname "$0")/../../.."

scratch="${COVERAGE_SCALE_SCRATCH:-/scratch}"
server='postgres://legion_test@127.0.0.1:5433'
export LEGION_TESTPG_DIR="$scratch/testpg"
export LEGION_TEST_PG_DSN="$server/legion_test?sslmode=disable"
mkdir -p "$LEGION_TESTPG_DIR"
bazel_command=(bazel "--output_user_root=$scratch/bazel" run)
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

scale_args=(scale --database-url "$LEGION_TEST_PG_DSN" --repo-root "$PWD" --scales "${DISPATCH_COVERAGE_SCALES:-1 2}")
if [ "$serve" = 1 ]; then
  scale_args+=(--serve)
fi

set +e
"${bazel_command[@]}" //packages/envoy/internal/dispatch/embedqueue/cmd/coverage-measure -- "${scale_args[@]}" 2>&1 | tee "$log"
statuses=("${PIPESTATUS[@]}")
status=${statuses[0]}
if [ "$status" -eq 0 ]; then
  status=${statuses[1]}
fi
set -e

serve_status=0
copy=''
if [ "$serve" = 1 ]; then
  copy="$(sed -n 's/^coverage-scale-database: //p' "$log" | tail -n 1)"
  if [ -z "$copy" ]; then
    echo "coverage-scale.sh: COVERAGE_SCALE_SERVE=1, but coverage-measure printed no coverage-scale-database: line; $log holds its output" >&2
    serve_status=1
  else
    fill_args=(--database-url "$server/$copy?sslmode=disable")
    if [ -n "${DISPATCH_TEST_COVERAGE_FILL_TIMEOUT:-}" ]; then
      fill_args+=(--fill-timeout "$DISPATCH_TEST_COVERAGE_FILL_TIMEOUT")
    fi
    set +e
    "${bazel_command[@]}" //packages/envoy/cmd/dispatch/cmd/dispatch-measure -- "${fill_args[@]}" 2>&1 | tee "$fill_log"
    statuses=("${PIPESTATUS[@]}")
    serve_status=${statuses[0]}
    if [ "$serve_status" -eq 0 ]; then
      serve_status=${statuses[1]}
    fi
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
  echo "coverage-scale.sh: coverage-measure printed no coverage-scale: line; $log holds its output" >&2
  if [ "$status" -eq 0 ]; then
    status=1
  fi
fi
if [ -n "$copy" ]; then
  if lines="$(grep '^fill-length: ' "$fill_log")"; then
    printf '%s\n' "$lines"
  else
    echo "coverage-scale.sh: dispatch-measure printed no fill-length: line; $fill_log holds its output" >&2
    if [ "$serve_status" -eq 0 ]; then
      serve_status=1
    fi
  fi
fi
if [ "$status" -eq 0 ]; then
  status=$serve_status
fi
exit "$status"
