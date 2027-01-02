#!/usr/bin/env bash
set -uo pipefail
work=$(mktemp -d)
base=$1 rounds=$2 tests=$3
here=$(git rev-parse --show-toplevel)
env | grep -E '^(DISPATCH_TEST_DATABASE_URL|.*NATS.*|.*PG.*)=' | sed 's/:[^:@/]*@/:…@/'
git -C "$here" worktree add -q --detach $work/main "$base" || exit 70
nproc
build() { (cd "$2/packages/envoy" && go test -c -tags 'multiprocess testhooks' -o "$work/$1.test" ./cmd/dispatch) || exit 70; echo "built $1"; }
build fix "$here"; build main $work/main
TIMEFORMAT='%R %U %S'
run() {
  cd "$2/packages/envoy/cmd/dispatch" || exit 70
  { time "$work/$1.test" -test.run "$tests" -test.count=1 -test.timeout 900s -test.v > $work/log 2>&1; } 2> $work/t
  echo "AB $3 $1 $(cat $work/t) pass $(grep -c -- '^--- PASS' $work/log) fail $(grep -c -- '^--- FAIL' $work/log) skip $(grep -c -- '^--- SKIP' $work/log)"
  grep -E -- '^--- (PASS|FAIL|SKIP)' $work/log | sed "s/^/ABT $3 $1 /"
  if grep -q -- '^--- FAIL' $work/log; then tail -40 $work/log; fi
}
for i in $(seq 0 "$rounds"); do
  if ((i % 2)); then run fix "$here" "$i"; run main $work/main "$i"; else run main $work/main "$i"; run fix "$here" "$i"; fi
done
