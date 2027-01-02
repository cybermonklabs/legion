#!/usr/bin/env bash
set -uo pipefail
K=$(cd "$(dirname "$0")" && pwd); OUT=/work/proof; mkdir -p "$OUT" /work/tmp/bin
export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN ZZ_OUT=$OUT
D=packages/envoy/internal/dispatch/docs; P=packages/envoy/internal/dispatch/pmdoc
ls "$K"/docs_*_test.go >/dev/null 2>&1 && for f in "$K"/docs_*_test.go; do b=$(basename "$f"); cp "$f" "$D/${b#docs_}"; done
sed -i -e 's/^\t\t\tread := heldHeap(service) - closed$/&\n\t\t\tzzHeapProfile(t, document.name, "only read")/' -e 's/^\t\t\t\theld := heldHeap(service) - closed$/&\n\t\t\t\tzzHeapProfile(t, document.name, when)/' "$D/room_tree_heap_test.go"
grep -c zzHeapProfile "$D/room_tree_heap_test.go"
bad=0
go -C packages/envoy build ./internal/dispatch/docs ./internal/dispatch/pmdoc > "$OUT/build.log" 2>&1 || { bad=1; echo "BUILD without hooks failed"; tail -20 "$OUT/build.log"; }
go -C packages/envoy vet -tags testhooks ./internal/dispatch/docs ./internal/dispatch/pmdoc > "$OUT/vet.log" 2>&1 || { echo "VET"; tail -30 "$OUT/vet.log"; }
for p in docs pmdoc; do
  go -C packages/envoy test -c -tags testhooks -vet=off -o /work/tmp/bin/$p.test ./internal/dispatch/$p > "$OUT/compile-$p.log" 2>&1; rc=$?
  echo "COMPILE $p rc=$rc"; [ $rc = 0 ] || { tail -30 "$OUT/compile-$p.log"; exit 4; }
done
run() { local name=$1 dir=$2 bin=$3; shift 3; ( cd "$dir" && "/work/tmp/bin/$bin" -test.v "$@" > "$OUT/$name.log" 2>&1 ); local rc=$?; [ $rc = 0 ] || bad=1
  echo "RUN $name rc=$rc pass=$(grep -ac '^ *--- PASS' "$OUT/$name.log") fail=$(grep -ac '^ *--- FAIL' "$OUT/$name.log")"; grep -aE '^ *--- FAIL|^panic|^docs: an edit' "$OUT/$name.log" | cut -c1-240 | sed -n 1,60p; }
source "$K/steps.sh"
grep -m1 'model name' /proc/cpuinfo
exit $bad
