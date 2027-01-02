# on the runner, at the checkout's root: cluster.sh <base commit> ; env SCALE LOAD_SECONDS WORKERS
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
base=$1
export TMPDIR=/work/tmp ROOT=$PWD WORK=/work/tmp/run BINS=/work/tmp/bin
mkdir -p "$TMPDIR" "$WORK" "$BINS" /work/tmp/base
head=$(git rev-parse HEAD)
git archive "$base" | tar -x -C /work/tmp/base
tags=$(bash packages/envoy/scripts/nats-server-stamp.sh)
go -C packages/envoy build -tags testhooks -ldflags "-X main.buildCommit=$head" -o "$BINS/dispatch-head" ./cmd/dispatch
go -C packages/envoy build $tags -o "$BINS/natsd" ./internal/testnats/cmd/natsd
[ -n "${NOBASE:-}" ] || go -C /work/tmp/base/packages/envoy build -tags testhooks -ldflags "-X main.buildCommit=$base" -o "$BINS/dispatch-base" ./cmd/dispatch
if [ -n "${MAIN:-}" ]; then
  mkdir -p /work/tmp/main && git archive "$MAIN" | tar -x -C /work/tmp/main
  go -C /work/tmp/main/packages/envoy build -tags testhooks -ldflags "-X main.buildCommit=$MAIN" -o "$BINS/dispatch-main" ./cmd/dispatch
fi
if [ -n "${OLD:-}" ]; then
  mkdir -p /work/tmp/old && git archive "$OLD" | tar -x -C /work/tmp/old
  go -C /work/tmp/old/packages/envoy build -tags testhooks -ldflags "-X main.buildCommit=$OLD" -o "$BINS/dispatch-old" ./cmd/dispatch
fi
echo "built $head and $base, and the release that still writes messages: ${OLD:-none}"
psql "$DISPATCH_TEST_DATABASE_URL" -qAtc "create extension if not exists vector" -c "drop database if exists t10504" -c "create database t10504"
url=$(printf '%s' "$DISPATCH_TEST_DATABASE_URL" | sed -E 's#/[^/?]*(\?|$)#/t10504\1#')
psql "$url" -qAtc "create extension if not exists vector" -c "show fsync" -c "show synchronous_commit" -c "show shared_buffers"
if [ -n "${DSEED:-}" ]; then
  printf '%s' "$url" >/work/tmp/url
  DATABASE_URL=$url "$BINS/dispatch-base" migrate >/work/tmp/migrate.log 2>&1
  go -C /work/tmp/base/packages/envoy run ./cmd/dispatch-seed --database-url-file /work/tmp/url --scale "$DSEED" 2>&1 | tail -5
  psql "$url" -Atc "select (select count(*) from comments), (select count(*) from asks), (select count(*) from block_refs), (select count(*) from comment_block_refs), (select count(*) from refs)"
fi
dump() { pg_dump --schema-only --no-owner "$1" | grep -vE '^(--|\\(un)?restrict|$)'; }
if [ -n "${SCHEMA:-}" ]; then
  for name in t10504_fresh t10504_prod; do
    psql "$DISPATCH_TEST_DATABASE_URL" -qAtc "drop database if exists $name" -c "create database $name"
    psql "${url/t10504/$name}" -qAtc "create extension if not exists vector"
  done
  DATABASE_URL=${url/t10504/t10504_fresh} "$BINS/dispatch-head" migrate >/work/tmp/fresh.log 2>&1
  DATABASE_URL=${url/t10504/t10504_prod} "$BINS/dispatch-base" migrate >/work/tmp/prod1.log 2>&1
  DATABASE_URL=${url/t10504/t10504_prod} "$BINS/dispatch-head" migrate >/work/tmp/prod2.log 2>&1
  dump "${url/t10504/t10504_fresh}" >/work/tmp/fresh.sql; dump "${url/t10504/t10504_prod}" >/work/tmp/prod.sql
  echo "SCHEMA fresh $(wc -l </work/tmp/fresh.sql) lines, $(psql "${url/t10504/t10504_fresh}" -Atc 'select count(*) from schema_migrations') migrations; through the build before $(psql "${url/t10504/t10504_prod}" -Atc 'select count(*) from schema_migrations') migrations; $(diff /work/tmp/fresh.sql /work/tmp/prod.sql | grep -c '^[<>]' || true) lines differ"
  diff /work/tmp/fresh.sql /work/tmp/prod.sql | head -20 || true
fi
cd "$here"
export DATABASE_URL=$url
rc=0
bun "$here/${DRIVE:-drive.ts}" || rc=$?
if [ -n "${FUZZ:-}" ]; then
  TRANSACTIONS=$FUZZ SEED=${SEED:-77} bun "$here/fuzz.ts" || rc=$?
  TRANSACTIONS=200 SEED=11 BREAK=queued bun "$here/fuzz.ts" && { echo "the control of the fuzz did not fail"; rc=1; } || true
fi
grep -h '"severity":"ERROR"' "$WORK"/logs/*.log 2>/dev/null | grep -v "ci intake" | cut -c1-400 | sort | uniq -c | sort -rn | head -12 || true
grep -h '"step":"table-copies"' "$WORK"/logs/*.log 2>/dev/null | cut -c1-300 | head -20 || true
echo "LONGHOLDS of the copies $(grep -h '"step":"table-copies"' "$WORK"/logs/*.log 2>/dev/null | wc -l)"
echo "CRASHES $(grep -hiE 'panic|goroutine [0-9]+ \[|runtime error|"aborted":true' "$WORK"/logs/*.log 2>/dev/null | wc -l) lines"
grep -hiE 'panic|runtime error|"aborted":true' "$WORK"/logs/*.log 2>/dev/null | cut -c1-500 | head -6 || true
exit $rc
