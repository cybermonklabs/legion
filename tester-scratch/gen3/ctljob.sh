#!/usr/bin/env bash
# ctljob.sh <plan part>: the named tests on the unchanged head, then each patch alone with its tests.
set -u
cd "$RT_ROOT"; here=/work/tmp/ctl; proof=/work/tester-proof; mkdir -p $proof; export CGO_ENABLED=1 GOWORK=off GOFLAGS=''
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${LEGION_TEST_PG_DSN:-}}" LEGION_TEST_PG_DSN="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"
echo "tester: head $(git rev-parse HEAD) tree $(git rev-parse 'HEAD^{tree}')"
run() { # label pkg tests race
  local b=$SECONDS code; (cd packages/envoy && go test -tags testhooks ${4:+-race} -count=${COUNT:-1} -timeout 300s -v -run "$3" "./$2") > $proof/$1.log 2>&1; code=$?
  echo "tester: $1 exit=$code $((SECONDS-b))s $2 $3"
  grep -E '^\s*--- (FAIL|PASS|SKIP)' $proof/$1.log | sed -E 's/ \([0-9.]+s\)//' | awk '{k=$2; n[k]++; if(k!="PASS:") print "tester:    " $0} END{for(k in n) print "tester:    " n[k], k}' | head -24
  [ $code = 0 ] || grep -E '_test\.go:[0-9]+: |gave up waiting|^panic|\.go:[0-9]+:[0-9]+: |build failed|DATA RACE' $proof/$1.log | grep -vE 'storetest:|seeded rows|solo template|stores are in memory' | cut -c1-420 | awk '!s[$0]++' | head -8 | sed 's/^/tester:      /'
}
while IFS=$'\t' read -r pkg tests; do [ -n "$pkg" ] && run "head-$(echo $pkg | tr / -)" "$pkg" "$tests" ""; done < $here/heads
while IFS=$'\t' read -r label number pkg tests race; do
  [ -n "$label" ] || continue
  git apply "$here/$label.patch" || { echo "tester: $label DOES NOT APPLY"; continue; }
  echo "tester: control ($number) $label"; run "$label" "$pkg" "$tests" "$race"
  git apply -R "$here/$label.patch"
done < $here/part
[ -z "$(git status --porcelain -- packages)" ] && echo "tester: CONTROLS DONE, tree clean" || { echo "tester: TREE NOT CLEAN"; git status --porcelain | head; }
