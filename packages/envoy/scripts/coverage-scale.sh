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
# coverageRecountTimeout, stating the corpus size at which the recount would reach its bound: it runs
# TestCoverageStatementScale (internal/dispatch/embedqueue) on a Postgres of its own. It is what a
# Job in the cluster's builds namespace runs, from packages/envoy of a clone, on the worker image,
# which carries Go, the PostgreSQL 18 server with pgvector and legion-testpg. Never run it in an
# issue pod: the pod's own test server already holds 127.0.0.1:5433, and a corpus of production's
# size is more disk than the pod may use, so the script refuses to start where a server already
# answers there.
#
# COVERAGE_SCALE_SCRATCH (default /scratch) is the Job's scratch disk: the server's data directory
# (LEGION_TESTPG_DIR), GOCACHE, GOTMPDIR, GOMODCACHE and the tests' logs go under it.
# DISPATCH_COVERAGE_SCALES (the test's default is "1 2") reaches the test as it is.
#
# It exits with the scale test's status, and fails when the test prints no coverage-scale result.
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

# Each test's own status, read from PIPESTATUS: tee's would say only that the log was written.
set +e
env -u COVERAGE_SCALE_SERVE DISPATCH_COVERAGE_SCALE_URL="$LEGION_TEST_PG_DSN" \
  go test -count=1 -v -timeout 3h -run '^TestCoverageStatementScale$' ./internal/dispatch/embedqueue/ 2>&1 | tee "$log"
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
