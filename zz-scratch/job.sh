#!/usr/bin/env bash
# job.sh, at the repository root of a build Job: the c-shaped harness's tests, each control, and the
# dry run's small inputs held by the head's seeder (RT_SECOND_ROOT) and the harness's copy gate.
set -uo pipefail
root=$PWD
export GOWORK=off
cd packages/envoy || exit 1
gofmt -l loadtest/*.go
go vet ./loadtest && echo "VET ok" || echo "VET FAILED"
go test -c -o "$root/lt.test" ./loadtest || exit 1
(cd loadtest && "$root/lt.test" -test.run '^TestCshaped' -test.count=1 -test.v -test.timeout 20m) > "$root/tests.log" 2>&1
tests=$?
grep -E '^(--- |FAIL|PASS|panic)|_test\.go:[0-9]+:' "$root/tests.log"
echo "TESTS exit=$tests pass=$(grep -c '^--- PASS' "$root/tests.log") fail=$(grep -c '^--- FAIL' "$root/tests.log") skip=$(grep -c '^--- SKIP' "$root/tests.log")"
python3 "$root/zz-scratch/controls.py" loadtest "$root/lt.test" .
controls=$?
echo "CONTROLS exit=$controls"
z=$root/zz-scratch db=cshaped_dry
url=$(python3 -c 'import sys, urllib.parse as u; p = u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/" + sys.argv[2])))' "$DISPATCH_TEST_DATABASE_URL" "$db")
psql "$DISPATCH_TEST_DATABASE_URL" -Xqc "create database $db" && psql "$url" -Xqc 'create extension if not exists vector' || exit 1
(cd "$RT_SECOND_ROOT/packages/envoy" && go test -c -o "$root/seed.test" ./internal/dispatch/cmd/seed-issue-shape) && go build -o "$root/loadgen" ./loadtest || exit 1
started=$SECONDS
(cd "$RT_SECOND_ROOT/packages/envoy/internal/dispatch/cmd/seed-issue-shape" && env -u DISPATCH_TEST_DATABASE_URL ISSUE_SHAPE_DATABASE_URL="$url" \
  ISSUE_SHAPE_FILE="$z/dry-shapes.json" ISSUE_SHAPE_LINKS_READ="$z/dry-read.jsonl" ISSUE_SHAPE_FILLER_OUT="$root/filler.json" ISSUE_SHAPE_MIGRATE_THROUGH=20261224044413 \
  "$root/seed.test" -test.run '^TestSeedIssueShape$' -test.count=1 -test.timeout 20m) > "$root/seed.log" 2>&1
seed=$?
tail -n 30 "$root/seed.log" | cut -c1-240
echo "SEED exit=$seed seconds=$((SECONDS - started)) schema=$(psql "$url" -XAtc 'select max(version) from schema_migrations')"
printf '%s\n' "$url" > "$root/copy.pg"
"$root/loadgen" issue-reads-copy-gate -pg-file "$root/copy.pg" -read "$z/dry-read.jsonl" -filler "$root/filler.json" \
  -census-sql loadtest/testdata/issue-reads/census.sql -out "$root/gate.json" -rng-seed 7290 > "$root/gate.log" 2>&1
gate=$?
grep -E 'FAIL|error|fails' "$root/gate.log" | cut -c1-240
tail -n 3 "$root/gate.log" | cut -c1-240
echo "GATE exit=$gate lines=$(wc -l < "$root/gate.log")"
exit $((tests || controls || seed || gate))
