#!/bin/bash
# older.sh <name> <release tag>: this task's two-build cases with that release as the older build
export REF=${REF:-$(cat /legion/scratch/tmp/rq/head)}
echo "ref $REF older build $2"
exec /legion/scratch/tmp/rq/rt.sh $1 --tail 300 --two-builds-previous "$2" --bazel //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test --test-arg '-test.run=^(TestTextsThat|TestADecisionBlockThePreviousBuildAddsIsADecisionNode$)' --test-arg -test.v
