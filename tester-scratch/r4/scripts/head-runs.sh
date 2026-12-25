#!/usr/bin/env bash
# At the head in $T/fullclone: step 1's tables, the named sets, the real drive, the two-build roll.
T=/legion/scratch/tmp/infra9586-tester; H=$(git -C $T/fullclone rev-parse HEAD); S=${H:0:8}; B=$1
$T/r4/step1.sh $H > $T/r4/step1-$S.out 2>&1; echo "== step1"; cat $T/r4/step1-$S.out | cut -c1-400
$B > $T/r4/batch-$S.out 2>&1; echo "== batch"; cut -c1-300 $T/r4/batch-$S.out
$T/r4/real-drive.sh > $T/r4/real-drive-$S.out 2>&1; echo "== drive"; grep -v '^go: downloading\|Failed to connect to 127.0.0.1\|^ connect to server\|^o server' $T/r4/real-drive-$S.out | cut -c1-300
cd $T/fullclone/packages/envoy && env -u ENVOY_TEST_BINARIES -u DISPATCH_CURRENT_COMMIT DISPATCH_TEST_LAZY_TEMPLATES=1 DISPATCH_PREVIOUS_BUILD=$T/base-59eefbc5 SRC=$T/fullclone $T/row.sh r4-$S-twobuild ./cmd/dispatch/ '^(TestATwoBuildRollSendsEachTopicSendUnderOneID)$' -tags twobuild -parallel 1 -v -timeout 30m
echo HEAD-RUNS DONE
