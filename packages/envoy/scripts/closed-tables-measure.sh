#!/usr/bin/env bash
# closed-tables-measure.sh: a measurement for INFRA-8556's closed search tables, not a check. In a build Job
# (legion-remote-test.sh --sh), it seeds a corpus with cmd/dispatch-seed at SCALE (default 0.25) into a new database
# of the PostgreSQL sidecar and runs TestClosedSearchTablesTimes on it. CLOSED_BENCH_* reach the test.
set -euo pipefail
scale=${SCALE:-0.25}
cd "$(dirname "$0")/.."
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/nats-server.sh
. ../../scripts/e2e/lib/nats-server.sh
work=$(mktemp -d)
echo "closed-tables: compile the test at $(date -u +%H:%M:%SZ)"
go test -c $(nats_server_stamp .) -tags testhooks -o "$work/search.test" ./internal/dispatch/api/tests/search
base=${DISPATCH_TEST_DATABASE_URL:-postgres://postgres:ci@127.0.0.1:5432/postgres?sslmode=disable}
url=$(python3 -I -c 'import sys, urllib.parse as u; p = u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/closed_bench")))' "$base")
psql "$base" -Atc "select version(), current_setting('shared_buffers'), current_setting('work_mem'), current_setting('max_parallel_workers_per_gather')"
psql "$base" -c 'drop database if exists closed_bench' -c 'create database closed_bench'
echo "closed-tables: seed at scale $scale from $(date -u +%H:%M:%SZ)"
started=$SECONDS
go run ./cmd/dispatch-seed --database-url "$url" --scale "$scale" > "$work/seed.log" 2>&1 || { tail -40 "$work/seed.log"; exit 1; }
tail -15 "$work/seed.log"
echo "closed-tables: seeded in $((SECONDS - started)) s; measure from $(date -u +%H:%M:%SZ)"
status=0
(cd internal/dispatch/api/tests/search && DISPATCH_BENCH_DATABASE_URL="$url" "$work/search.test" -test.run '^TestClosedSearchTablesTimes$' -test.v -test.timeout 180m -test.count 1) || status=$?
echo "closed-tables: test exit $status at $(date -u +%H:%M:%SZ)"
exit "$status"
