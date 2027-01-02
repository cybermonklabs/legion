#!/usr/bin/env bash
cd "$TMPDIR/t2"; export PLANT_HEAD=$1 CASES=$TMPDIR/t2/lock/cases.txz
work/start19.sh "$TMPDIR/t2/lock/run-${1:0:8}.log" 'git apply /work/tmp/lock.patch; git diff --stat; L=$(for i in $(seq 1 30); do echo //packages/envoy/internal/dispatch/store:store_test_shard_$i; done | tr "\n" " "); echo "targets: $L"; $BZL test --config=ci --nocache_test_results --keep_going --test_output=all --test_arg=-test.v --test_arg=-test.run=TestALockFormWaitsForOneRelationOrTakesSeveralAtOnce $L || echo "bazel exit $?"' > /dev/null
sed 's/\x1b\[[0-9;]*m//g' "lock/run-${1:0:8}.log" | grep -aE -- '--- (PASS|FAIL).*(GUIDE|TestALockForm|busy)|the probe says|bazel exit|^targets' | cut -c1-260
