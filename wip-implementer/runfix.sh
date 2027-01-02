#!/bin/bash
cd /legion/scratch/tmp/impl-10403
git -C held push -q -f origin $(cat held.waitonly):refs/heads/legion/INFRA-10403-held-waitonly $(cat held.twelve):refs/heads/legion/INFRA-10403-held-twelve $(cat held.full):refs/heads/legion/INFRA-10403-held-projects 2>&1 | grep -v remote:
L=//packages/envoy/internal/dispatch/api/tests/delivery:delivery_test_shard_1
./one.sh $(cat held.waitonly) waitonly --bazel $L --test-arg '-test.run=^TestHeldProjectsDoNotHoldUpTheOrderOfAnother$' --test-arg -test.v &
./one.sh $(cat held.twelve) twelve --bazel $L --test-arg '-test.run=^(TestHeldProjectsDoNotHoldUpTheOrderOfAnother|TestTwelveHeldProjectsTakeTurns|TestTheOrderOfOneProjectDoesNotWaitForAnother)$' --test-arg -test.v &
wait
