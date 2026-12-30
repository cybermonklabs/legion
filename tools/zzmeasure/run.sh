set -euo pipefail
scale=$1
out=/work/out/measure
mkdir -p "$out"
export PGHOST_URL="${DISPATCH_TEST_DATABASE_URL:?}"
psql "$PGHOST_URL" -Atc 'select version()'
admin=$(printf '%s' "$PGHOST_URL" | sed -E 's#(postgres(ql)?://[^/]+)/[^?]*#\1/postgres#')
url() { printf '%s' "$PGHOST_URL" | sed -E "s#(postgres(ql)?://[^/]+)/[^?]*#\\1/$1#"; }
psql "$admin" -c 'create database measure_seed'
date -u +%T
(cd packages/envoy && go run ./cmd/dispatch-seed --database-url "$(url measure_seed)" --scale "$scale") 2>&1 | while IFS= read -r line; do printf '%s %s\n' "$(date -u +%T)" "$line"; done | tee "$out/seed.log"
date -u +%T
psql "$(url measure_seed)" -Atc 'vacuum (analyze)' -c "select pg_size_pretty(pg_database_size(current_database()))" \
  -c "select relname, reltuples::bigint from pg_class where relkind='r' and relnamespace='public'::regnamespace order by 2 desc limit 14"
cp packages/envoy/internal/dispatch/api/tests/graph/zz_measure_test.go "$RT_SECOND_ROOT"/packages/envoy/internal/dispatch/api/tests/graph/
for round in 1 2; do
  for side in base ours; do
    case $side in base) dir=$RT_SECOND_ROOT ;; ours) dir=$PWD ;; esac
    db=measure_${side}_$round
    psql "$admin" -qc "create database $db template measure_seed"
    echo "=== $side round $round $(date -u +%T)"
    (cd "$dir/packages/envoy" && MEASURE_DSN="$(url "$db")" MEASURE_OUT="$out/$side-$round.jsonl" go test -tags 'testhooks measure' -count=1 -timeout 60m -run '^TestMeasure$' -v ./internal/dispatch/api/tests/graph/) 2>&1 | grep -E 'median|no target|^(---|FAIL|ok)|panic|zz_measure' | cut -c1-420 || true
    psql "$admin" -qc "drop database $db with (force)"
  done
done
echo "=== nodeEdges $(date -u +%T)"
(cd packages/envoy && MEASURE_DSN="$(url measure_seed)" go test -tags 'testhooks measure' -count=1 -timeout 60m -run '^TestMeasureNodeEdges$' -v ./internal/dispatch/refs/) > "$out/edges.log" 2>&1 || true
grep -E 'rows|^(---|FAIL|ok)|panic' "$out/edges.log" | cut -c1-300
date -u +%T
