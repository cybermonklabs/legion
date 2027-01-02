#!/usr/bin/env bash
set -uo pipefail
base=$1 rounds=$2 tests=$3
here=$(git rev-parse --show-toplevel)
env | grep -E '^(DISPATCH_TEST_DATABASE_URL|.*NATS.*|.*PG.*)=' | sed 's/:[^:@/]*@/:…@/'
git -C "$here" worktree add -q --detach /work/ab-main "$base" || exit 70
mkdir -p /work/ab; nproc
build() { (cd "$2/packages/envoy" && go test -c -tags 'multiprocess testhooks' -o "/work/ab/$1.test" ./cmd/dispatch) || exit 70; echo "built $1"; }
build fix "$here"; build main /work/ab-main
TIMEFORMAT='%R %U %S'
run() {
  cd "$2/packages/envoy/cmd/dispatch" || exit 70
  { time "/work/ab/$1.test" -test.run "$tests" -test.count=1 -test.timeout 900s -test.v > /work/ab/log 2>&1; } 2> /work/ab/t
  echo "AB $3 $1 $(cat /work/ab/t) pass $(grep -c -- '^--- PASS' /work/ab/log) fail $(grep -c -- '^--- FAIL' /work/ab/log) skip $(grep -c -- '^--- SKIP' /work/ab/log)"
  grep -E -- '^--- (PASS|FAIL|SKIP)' /work/ab/log | sed "s/^/ABT $3 $1 /"
  if grep -q -- '^--- FAIL' /work/ab/log; then tail -40 /work/ab/log; fi
}
for i in $(seq 0 "$rounds"); do
  if ((i % 2)); then run fix "$here" "$i"; run main /work/ab-main "$i"; else run main /work/ab-main "$i"; run fix "$here" "$i"; fi
done
