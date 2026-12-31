#!/usr/bin/env bash
set -euo pipefail
scale=$1 divide=$2
out=/work/out/measure
mkdir -p "$out"
dsn="${DISPATCH_TEST_DATABASE_URL:?}"
psql "$dsn" -Atc 'select version()'
admin=$(printf '%s' "$dsn" | sed -E 's#(postgres(ql)?://[^/]+)/[^?]*#\1/postgres#')
url() { printf '%s' "$dsn" | sed -E "s#(postgres(ql)?://[^/]+)/[^?]*#\\1/$1#"; }
api=packages/envoy/internal/dispatch/api
work=$(mktemp -d /work/tmp/shapes.XXXXXX)
cp "$api/zz_measure_test.go" "$api/zz_measure_shapes_test.go" "$RT_SECOND_ROOT/$api/"
declare -A tree=([before]=$RT_SECOND_ROOT [summary]=$PWD)
for side in before summary; do
  sed -i 's/err := s\.queryListing(ctx, statement/err := s.queryListingAtCut(ctx, statement/' "${tree[$side]}/$api/issue_list_equality_test.go"
  (cd "${tree[$side]}/packages/envoy" && go test -c -tags 'testhooks measure' -o "$work/$side.test" ./internal/dispatch/api/) || { echo "SETUP: $side does not compile"; exit 9; }
  echo "built $side $(date -u +%T)"
done
measure() {
local db=$3 into=$out/$3
mkdir -p "$into"
psql "$admin" -qc "create database $db"
(cd packages/envoy && go run ./cmd/dispatch-seed --database-url "$(url $db)" --scale "$1") > "$into/seed.log" 2>&1 || { tail -5 "$into/seed.log"; exit 9; }
echo "seeded $(date -u +%T)"
export MEASURE_SHAPES=$into/shapes.json MEASURE_DSN="$(url $db)" MEASURE_DIVIDE=$2
(cd "$RT_SECOND_ROOT/$api" && $work/before.test -test.run '^TestMeasureShapesSeed$' -test.v -test.timeout 120m) > "$into/hub.log" 2>&1 || { grep -v INFO "$into/hub.log" | tail -20; exit 9; }
grep zz_measure "$into/hub.log"
psql "$MEASURE_DSN" -Atc 'vacuum (analyze)' -c 'create extension if not exists pg_buffercache' -c 'checkpoint' -c 'select pg_size_pretty(pg_database_size(current_database()))' \
  -c "select relname, reltuples::bigint, pg_size_pretty(pg_total_relation_size(oid)) from pg_class where relkind='r' and relnamespace='public'::regnamespace order by pg_total_relation_size(oid) desc limit 12" \
  -c "copy (select 1) to program 'cat > /dev/null; sync'" -c "select name, setting from pg_settings where name in ('shared_buffers','effective_cache_size','random_page_cost','work_mem','track_io_timing')"
(time pg_dump -Fc -Z 3 -f "$into/$db.dump" "$MEASURE_DSN") 2>&1 | grep real; ls -la "$into/$db.dump"
psql "$admin" -qc 'alter system set track_io_timing = on' -c 'select pg_reload_conf()'
for hub in $(python3 -c 'import json,os; print(*[s["Name"] for s in json.load(open(os.environ["MEASURE_SHAPES"]))])'); do
  for side in before summary; do
    echo "=== $hub $side $(date -u +%T)"
    (cd "${tree[$side]}/$api" && MEASURE_ONLY=$hub "$work/$side.test" -test.run '^TestMeasureShapes$' -test.v -test.timeout 60m) > "$into/$hub-$side.log" 2>&1 || { echo "FAILED $hub $side"; grep -v INFO "$into/$hub-$side.log" | tail -20 | cut -c1-400; [[ $db == trial ]] && exit 9; }
    grep -E 'zz_measure|panic|^--- FAIL' "$into/$hub-$side.log" | sed -E 's/^ *zz_measure_shapes_test.go:[0-9]+: //' | cut -c1-420
  done
done
}
measure 0.005 60 trial
psql "$admin" -qc 'drop database trial with (force)'
echo "the trial works $(date -u +%T)"
measure "$scale" "$divide" measured
date -u +%T
