#!/usr/bin/env bash
# Step 1's tables of plan v34 task w-reply, by name, at the head checked out in $T/fullclone. Usage: step1.sh <head>
set -uo pipefail
T=/legion/scratch/tmp/infra9586-tester; F=$T/fullclone; H=$1; O=$T/r4/step1-${H:0:8}; mkdir -p $O
[ "$(git -C $F rev-parse HEAD)" = "$H" ] || { echo "HEAD mismatch: $(git -C $F rev-parse HEAD)"; exit 2; }
[ -z "$(git -C $F status --short)" ] || { echo "checkout not clean"; git -C $F status --short | head; exit 2; }
cd $F/packages/envoy; export CGO_ENABLED=1 GOWORK=off DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
row() { local n=$1 pkg=$2 pat=$3; shift 3; local s=$SECONDS
  go test -count=1 -race -json -run "$pat" "$@" $pkg > $O/$n.json 2> $O/$n.stderr; local e=$?
  echo "$n exit=$e secs=$((SECONDS-s)) $(jq -r 'select(.Test!=null and (.Action=="pass" or .Action=="fail" or .Action=="skip") and (.Test|contains("/")|not)) | .Action+":"+.Test' $O/$n.json | sort | tr '\n' ' ')"
  jq -r 'select(.Action=="output") | .Output' $O/$n.json | grep -E -- '--- FAIL|_test.go:[0-9]+:|panic|DATA RACE|build failed' | head -15; head -c 2000 $O/$n.stderr; }
row bus-tables ./internal/bus/ '^(TestTheReplyPathStateTable|TestAFlushThatReturnsBeforeTheRefusalsCallbackConfirmsNothing|TestARefusalQueuedBeforeAReconnectCountsInItsOwnLife|TestAWindowAnswerTakesOnlyWhatCameBeforeItsStop|TestEachSendIsCappedByTheReplyItCarries)$'
row bus-server ./internal/bus/ '^(TestTheFenceIsAskedBeforeEverySend|TestAStoppedWindowRefusesSendsAndStillProbes|TestAStoppedBatchKeepsTheAnswersReadBeforeTheStop)$'
row bus-flag ./internal/bus/ '^(TestTheConnectedFlagFollowsTheInstalledConnectionsLastEventInAnyOrder|TestALateEventOfAReplacedConnectionLeavesTheFlagToItsReplacement)$'
row outbox-stop ./internal/dispatch/outbox/ '^(TestAStoppedPassSettlesEachSendByWhatCameBeforeTheStop|TestAStoppedPassDrainsItsLaneBatchBeforeReturning|TestAStoppedPassRecordsEveryAnswerItsLaneBatchGives|TestALaneBatchSettlesItsOwnerWithoutWaitingForAnotherOwner)$'
row probes ./cmd/dispatch/ '^TestTheProbesFollowTheReplyPathsSettledOutcome$'
echo STEP1 DONE
