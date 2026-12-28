#!/usr/bin/env bash
# lanerace.sh: how often the two lane cases that need 16 sends out within a 10 ms round trip fail, by CPU load beside them.
set -uo pipefail
P=/work/lane-proof; mkdir -p $P /work/tmp; cd "$RT_ROOT/packages/envoy/internal/dispatch/outbox"; git rev-parse HEAD
export GOWORK=off CGO_ENABLED=1 DISPATCH_TEST_LAZY_TEMPLATES=1
go test -race -c -o /work/tmp/ob.test . || exit 2
nproc; echo "db set: ${DISPATCH_TEST_DATABASE_URL:+yes}"
run() { # label busy-loops count
  pids=(); for _ in $(seq 1 $2); do (while :; do :; done) & pids+=($!); done
  s=$(date +%s); /work/tmp/ob.test -test.v -test.count=$3 -test.timeout 900s -test.run '^(TestALaneWindowKeepsItsOrderThroughAFailedSend|TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches)$/^(refused|the_lane_in_one_run|the_lane_in_two_runs)$' > $P/$1.log 2>&1; rc=$?
  for p in "${pids[@]}"; do kill $p 2>/dev/null; done; wait "${pids[@]}" 2>/dev/null
  echo "LOAD $1 loops=$2 count=$3 rc=$rc secs=$(($(date +%s)-s)) pass=$(grep -cE '^    --- PASS' $P/$1.log) fail=$(grep -cE '^    --- FAIL' $P/$1.log)"
  grep -oE 'lane_window[a-z_]*_test\.go:[0-9]+: .{0,170}' $P/$1.log | sed -E 's/0x[0-9a-f]+/X/g' | grep -v 'stopped batch: Sent' | sort | uniq -c | sort -rn | head -8
}
run quiet 0 40; run loops8 8 40; run loops24 24 40; run loops64 64 40
echo LANERACE DONE
