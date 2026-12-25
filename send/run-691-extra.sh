#!/bin/bash
set -u
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
H=/legion/scratch/tmp/infra9352-tester/send/t-691a4c3c/packages/envoy; E=/legion/scratch/tmp/infra9352-tester/send/t-096ba577/packages/envoy
FILES=$(git -C /legion/workspaces/cybermonklabs/legion/infra-9352 diff --name-only 096ba577e1413d2e2cb7e7a8656094897d1874e4 691a4c3cc1830dc04b3eff797c879811439b649a -- packages/envoy/internal/session | grep '_test.go$' | xargs -n1 basename)
for f in $FILES; do git -C /legion/workspaces/cybermonklabs/legion/infra-9352 show 691a4c3cc1830dc04b3eff797c879811439b649a:packages/envoy/internal/session/$f > $E/internal/session/$f; done
RE='^(TestAClearOfAnExpiredRecordsPrincipalKeepsItsRegistrationKeyForTheNextAdmission|TestAnUnsubscribeOfATopicTheRecordLacksStillFencesARegistrationWriteHeldBehindIt|TestAnUnsubscribeWhileARegistrationsWriteIsHeldBringsNoRecordPastTheRetentionBack|TestAStoreThatCachedAChunkedRecordAnswersNoneOnceAChunkOfItIsDeleted|TestAReapATouchAClaimAndAStopWriteNothingOverARecordPastTheRetention)$'
echo "command: cd $E && go test -race -count=1 -v -run '$RE' ./internal/session (head's changed session test files over 096ba577: $FILES)" > /legion/scratch/tmp/infra9352-tester/send/r691a4c3c/prrows-prev.log
(cd $E && go test -race -count=1 -v -timeout 20m -run "$RE" ./internal/session) >> /legion/scratch/tmp/infra9352-tester/send/r691a4c3c/prrows-prev.log 2>&1; echo "prrows-prev exit=$?" >> /legion/scratch/tmp/infra9352-tester/send/r691a4c3c/extra.txt
for f in $FILES; do git -C /legion/workspaces/cybermonklabs/legion/infra-9352 cat-file -e 096ba577e1413d2e2cb7e7a8656094897d1874e4:packages/envoy/internal/session/$f 2>/dev/null && git -C /legion/workspaces/cybermonklabs/legion/infra-9352 show 096ba577e1413d2e2cb7e7a8656094897d1874e4:packages/envoy/internal/session/$f > $E/internal/session/$f || rm -f $E/internal/session/$f; done
echo "command: cd $H && go test -race -count=1 -v ./internal/kvchunk" > /legion/scratch/tmp/infra9352-tester/send/r691a4c3c/kvchunk-head.log
(cd $H && go test -race -count=1 -v -timeout 20m ./internal/kvchunk) >> /legion/scratch/tmp/infra9352-tester/send/r691a4c3c/kvchunk-head.log 2>&1; echo "kvchunk-head exit=$?" >> /legion/scratch/tmp/infra9352-tester/send/r691a4c3c/extra.txt
echo ended >> /legion/scratch/tmp/infra9352-tester/send/r691a4c3c/extra.txt
