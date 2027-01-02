#!/bin/bash
cd /legion/scratch/tmp/impl-10403; C=$(cat held.diag2); git -C held push -q -f origin $C:refs/heads/legion/INFRA-10403-held-diag 2>&1 | grep -v remote:
exec ./one.sh $C diag2 --bazel //packages/envoy/internal/dispatch/api/tests/closes:closes_test_shard_1 --test-arg '-test.run=^TestACloseReadsNoOrder$' --test-arg -test.v
