#!/usr/bin/env bash
set -euo pipefail
scale=$1 links=$2 runs=$3
out=/work/out/measure
mkdir -p "$out"
dsn="${DISPATCH_TEST_DATABASE_URL:?}"
psql "$dsn" -Atc 'select version()'
admin=$(printf '%s' "$dsn" | sed -E 's#(postgres(ql)?://[^/]+)/[^?]*#\1/postgres#')
url() { printf '%s' "$dsn" | sed -E "s#(postgres(ql)?://[^/]+)/[^?]*#\\1/$1#"; }
api=packages/envoy/internal/dispatch/api
work=$(mktemp -d /work/tmp/measure.XXXXXX)
names=$work/names
mkdir -p "$names"
tar -C "$PWD" --exclude=.git --exclude=node_modules -cf - . | tar -C "$names" -xf -
if command -v patch >/dev/null; then patch -d "$names" -p1 --no-backup-if-mismatch -s < tools/zzmeasure/names-only.patch; else (cd "$names" && git apply tools/zzmeasure/names-only.patch); fi
rm "$names/$api/zz_measure_lean_test.go" "$names/packages/envoy/internal/dispatch/refs/zz_closure_summary.go"
cp "$api/zz_measure_test.go" "$RT_SECOND_ROOT/$api/"
declare -A tree=([before]=$RT_SECOND_ROOT [names]=$names [summary]=$PWD)
for side in before names summary; do
  sed -i 's/err := s\.queryListing(ctx, statement/err := s.queryListingAtCut(ctx, statement/' "${tree[$side]}/$api/issue_list_equality_test.go"
  (cd "${tree[$side]}/packages/envoy" && go test -c -tags 'testhooks measure' -o "$work/$side.test" ./internal/dispatch/api/) || { echo "SETUP: $side does not compile"; exit 9; }
  echo "built $side $(date -u +%T)"
done
psql "$admin" -qc 'create database measure_seed'
(cd packages/envoy && go run ./cmd/dispatch-seed --database-url "$(url measure_seed)" --scale "$scale") > "$out/seed.log" 2>&1 || { tail -5 "$out/seed.log"; exit 9; }
echo "seeded $(date -u +%T)"
export MEASURE_HUB=$out/hub
(cd "$RT_SECOND_ROOT/$api" && MEASURE_DSN="$(url measure_seed)" MEASURE_LINKS_IN=$links $work/before.test -test.run '^TestMeasureSeed$' -test.v -test.timeout 60m) > "$out/hub.log" 2>&1 || { grep -v INFO "$out/hub.log" | tail -20; exit 9; }
grep zz_measure "$out/hub.log"
psql "$(url measure_seed)" -Atc 'vacuum (analyze)' -c 'select pg_size_pretty(pg_database_size(current_database()))' \
  -c "select relname, reltuples::bigint from pg_class where relkind='r' and relnamespace='public'::regnamespace order by 2 desc limit 10"
for round in 1 2; do
  for side in before names summary; do
    echo "=== $side round $round $(date -u +%T)"
    summary=; [[ $side == summary ]] && summary=1
    (cd "${tree[$side]}/$api" && MEASURE_EXPLAIN=1 MEASURE_SUMMARY=$summary MEASURE_RUNS=$runs MEASURE_DSN="$(url measure_seed)" MEASURE_OUT="$out/$side-$round" \
      "$work/$side.test" -test.run '^TestMeasure$' -test.v -test.timeout 60m) > "$out/$side-$round.log" 2>&1 || echo "FAILED $side $round"
    grep -E 'zz_measure|panic|^--- ' "$out/$side-$round.log" | sed -E 's/^ *zz_measure_test.go:[0-9]+: //' | cut -c1-300
  done
done
for file in summary summary-lean-prototype; do sed 's/"also_references":true/"also_references":false/g' "$out/summary-2-$file.json" > "$work/$file.json"; done
cmp $work/summary.json $work/summary-lean-prototype.json && echo "the prototype answers the summary's rows, but also_references"
for profile in "$out"/summary-2-*.pprof; do echo "--- $profile"; go tool pprof -top -cum -nodecount=45 $work/summary.test "$profile" 2>/dev/null | cut -c1-170; done
date -u +%T
