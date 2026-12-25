#!/bin/bash
# run-merged.sh <merged head>: #12513's merge of main (with #11217): #11217's three Verification rows
# by name, then every tester attack and the guard rows against 7c891f37. Logs in send/r<head8>/ and
# send/r<head8>-v/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=$1
V=$S/r${HEAD:0:8}-v; rm -rf $V; mkdir -p $V
D=$S/t-${HEAD:0:8}
[ -d "$D/packages/envoy" ] || { mkdir -p "$D"; git -C "$REPO" archive "$HEAD" packages/envoy go.work go.work.sum packages/daemon tools | tar -x -C "$D"; }
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
for name in TestAHeldInterestRowSkipsNoFollowedMessageOnAnyRebuild TestASessionThatFollowsNothingOrIsGoneIsNeverHeld TestAMissingPrincipalRecordKeepsTheHandoverPendingUntilAVerifiedLink; do
  echo "command: cd $D/packages/envoy && go test -race -count=1 -v -timeout 30m -run '^$name\$' ./cmd/listener" > $V/$name.log
  (cd $D/packages/envoy && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 30m -run "^$name\$" ./cmd/listener) >> $V/$name.log 2>&1
  echo "$name exit=$? $(date -u +%T)" >> $V/results.txt
done
echo "command: cd $D/packages/envoy && go test -race -count=1 -v -run '^TestOnlyARegistrationCreatesAKnownSessionRecord\$' ./internal/session" > $V/TestOnlyARegistrationCreatesAKnownSessionRecord.log
(cd $D/packages/envoy && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 20m -run '^TestOnlyARegistrationCreatesAKnownSessionRecord$' ./internal/session) >> $V/TestOnlyARegistrationCreatesAKnownSessionRecord.log 2>&1
echo "TestOnlyARegistrationCreatesAKnownSessionRecord exit=$? $(date -u +%T)" >> $V/results.txt
bash $S/run-12513-guard2.sh "$HEAD" 7c891f37c4308cc6ee08fdc395dc797a77badb3b 7c891f37c4308cc6ee08fdc395dc797a77badb3b
echo "ended $(date -u +%T)" >> $V/results.txt
