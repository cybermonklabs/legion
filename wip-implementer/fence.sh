#!/bin/bash
# usage: fence.sh <name> <commit> <count>: runs the fence test of dispatch_test part 19 <count> times at a pushed commit
cd "$(dirname "$0")"; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; f=rt-fence-$1
"$LEGION_REMOTE_TEST" --ref $2 --bazel //packages/envoy/cmd/dispatch:dispatch_test_shard_19 --test-arg '-test.run=^TestTheServedFenceRefusesADeposedDaemonsWrites$' --test-arg -test.count=$3 --test-arg -test.v --out $f.log > $f.log.client 2>&1; r=$?
echo "$1 exit $r $(grep -aoE 'out/legion/[0-9TZ]+-[0-9a-f-]+' $f.log.client | head -1 | cut -d/ -f3): $(tr -d '\026' < $f.log | grep -acE '^--- PASS: TestTheServedFence[A-Za-z]+ ') passed, $(tr -d '\026' < $f.log | grep -acE '^--- FAIL: TestTheServedFence[A-Za-z]+ ') failed" | tee -a fence.sum
