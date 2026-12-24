#!/bin/bash
# #12513 at 03d37dcb: the tester's attacks and the PR's new rows at the head, the earlier rows as
# guards, two mutation controls at the head (both covers checks removed together; weighsEntry back to
# answersFromEntry), and the cmd/listener attacks at bad5ab90 as the previous head's red control.
set -u
S=/legion/scratch/tmp/infra9352-tester/send
R=$S/r03d3; rm -rf "$R"; mkdir -p "$R/ov"
H=$S/t-03d3/packages/envoy; B=$S/t-bad5/packages/envoy
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
EARLIER='TestARecordBuiltAnswerShowsALegacyEntrysHeartbeatOnlyWhereThePrivateRuleShowsIt|TestAStoppedSessionIsJudgedByOneRegistrationsScope|TestAKeyedRetryAfterANarrowingTookTheLookupLaneStoresASecondHandoff|TestAKeyedRetryKeepsAHandoffStoredUnderTheOldID|TestANotFoundAnswerShowsARememberedHeartbeatOnlyWhereThePrivateRuleShowsItsRegistration|TestASendWhosePublishWasNeverAcknowledgedIsReadAsMaybeStored|TestAKeyedLookupFailureDoesNotClaimTheMessageMayBeStored|TestRecordViewsAnswerTheLastSeenOfTheSnapshotTheyAuthorized|TestRecordViewsAuthorizeTheSnapshotTheyExpose|TestAKeyedRepeatShowsOnlyAnAuthorizedStoredHandoffRecipient|TestConcurrentKeyedMarkedSendsKeepTheFirstStoredDestination|TestEveryBusUnavailableAnswerThatMayHaveStoredTheMessageSaysSo|TestRegistryPreservesAProbeLostBeforeItsBound|TestSendAnswersServiceUnavailableWhileTheBusIsUnreachable|TestASendAndAPublishAnswerABusThatStoppedAnsweringInsideTheBudget'
NEWL='TestAReapedEntrysHeartbeatReachesAKnownRecordOnlyWhereTheRecordsScopeCoversIt|TestAnInterestChangeWritesOntoAKnownRecordOnlyARegistrationItsScopeCovers|TestAMachineEntryWithNoRegistrationTimeHidesItsSessionLikeAnyEntry|TestAKeyedRetryThatAnEarlierBuildServesAfterThisBuildHandedTheKeyOffStoresASecondHandoff'
NEWS='TestAHeartbeatGoesIntoAKnownRecordOnlyWhereTheRecordsScopeCoversItsRegistration|TestATouchMovesTheLastSeenOfARecordOnlyWhereTheRecordsScopeCoversTheRegistration'
BRE='^(TestCoreProbeKeepsConnectionLossAfterItsDeadline|TestCoreProbeReturnsAQueuedReplyAfterItsDeadline)$'
run() {
  local label=$1 dir=$2 pkg=$3 re=$4 ov=${5:-}
  (cd "$dir" && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 30m ${ov:+-overlay "$ov"} -run "$re" "$pkg") > "$R/$label.log" 2>&1
  echo "$label exit=$? $(date -u +%T)" >> "$R/results.txt"
}
for f in tester_reaper_flip_attack_test.go tester_known_covers_attack_test.go tester_record_fields_attack_test.go; do cp "$S/$f" "$H/cmd/listener/"; cp "$S/$f" "$B/cmd/listener/"; done
cp "$S/tester_touch_scope_attack_test.go" "$H/internal/session/"
python3 - "$H" "$R/ov" <<'PY'
import sys
h, ov = sys.argv[1], sys.argv[2]
k = open(h + "/internal/session/known.go").read()
a = "\tif !due(record.LastSeen) || !record.covers(registration) {\n"
b = "\t\tif !leader.covers(registration) {\n\t\t\treturn nil\n\t\t}\n"
assert k.count(a) == 1 and k.count(b) == 1
open(ov + "/known-nocovers.go", "w").write(k.replace(a, "\tif !due(record.LastSeen) {\n").replace(b, ""))
p = open(h + "/cmd/listener/private_projects.go").read()
c = "\thasEntry := weighsEntry(entry)\n"
assert p.count(c) == 1
open(ov + "/private_projects-answers.go", "w").write(p.replace(c, "\thasEntry := answersFromEntry(entry)\n"))
PY
printf '{"Replace":{"%s":"%s"}}\n' "$H/internal/session/known.go" "$R/ov/known-nocovers.go" > "$R/ov-nocovers.json"
printf '{"Replace":{"%s":"%s"}}\n' "$H/cmd/listener/private_projects.go" "$R/ov/private_projects-answers.go" > "$R/ov-answers.json"
run attacks-head "$H" ./cmd/listener '^(TestTesterAttack|TestTesterObserve)'
grep -qE 'setup failed|build failed' "$R/attacks-head.log" && { echo "stopped: build failed" >> "$R/results.txt"; exit 1; }
run touch-head "$H" ./internal/session "^(TestTesterAttack.*|$NEWS)\$"
run rows-head "$H" ./cmd/listener "^($NEWL|$EARLIER)\$"
run bus-head "$H" ./internal/bus "$BRE"
run nocovers-listener "$H" ./cmd/listener "^(TestTesterAttackTheReaper|TestTesterAttackAnInterestChange|TestTesterAttackACleanStopUnder|TestAReapedEntrys|TestAnInterestChangeWrites)" "$R/ov-nocovers.json"
run nocovers-session "$H" ./internal/session "^(TestTesterAttack.*|$NEWS)\$" "$R/ov-nocovers.json"
run answers-listener "$H" ./cmd/listener '^(TestTesterAttackAMachineEntry|TestAMachineEntryWithNoRegistrationTime|TestTesterObserve)' "$R/ov-answers.json"
run attacks-bad5 "$B" ./cmd/listener '^(TestTesterAttack|TestTesterObserve)'
echo "all ended $(date -u +%T)" >> "$R/results.txt"
