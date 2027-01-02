#!/usr/bin/env bash
# The breaks named by their numbers, all at once, meet whole packages, not a pattern of test names. 0 names none of them.
set -uo pipefail
src=$1 here=$2; shift 2
cd "$src/packages/envoy"
export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
D=./internal/dispatch; T=$D/api/tests
names=("" "the old build's snooze on a document names no document" "no grant of the snoozes to the reader" "no grant of the pins to the reader" "the move has no comparison" "a mention takes the part of each person again" "the older step of the fill stays open" "the triggers run as the caller")
for k in "$@"; do [ "$k" = 0 ] || python3 "$here/mutants.py" apply "${names[$k]}" || { echo "BREAK $k ${names[$k]}: not applied"; exit 3; }; done
git diff --stat | cat
began=$(psql "$LEGION_TEST_PG_DSN" -XAtc "select pg_postmaster_start_time()" 2>/dev/null || echo unknown)
for package in $D/marks $D/store $T/asks $T/inbox $T/conversations $T/rest $T/sight $T/requests $T/access $T/routes $T/search $T/issues $D/inbox/... $D/push $D/outbox $D/graphcensus $D/store/cmd/baseline ./checks/...; do
  out=$(go test -tags testhooks -count=1 -p 1 -parallel 8 -timeout 60m $package 2>&1)
  grep -E '^(ok|FAIL|panic)[[:space:]]' <<<"$out" | cut -c1-160; grep -E -A5 '^ *--- FAIL' <<<"$out" | cut -c1-420 | head -n 80; grep -q 'build failed' <<<"$out" && grep -m5 'vet:\|\.go:' <<<"$out"
done
echo "PostgreSQL started $began, and now it says $(psql "$LEGION_TEST_PG_DSN" -XAtc "select pg_postmaster_start_time()" 2>/dev/null || echo unknown)"
echo "WIDE $*: done"
