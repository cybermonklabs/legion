#!/usr/bin/env bash
set -u
cd "$(git rev-parse --show-toplevel)/packages/envoy"
M=./internal/dispatch/mergebot/
S=./internal/dispatch/mergebot/mergebotstore/
C=./internal/dispatch/api/tests/checks/
NAMED='TestTheMergeBotWaitsWhileTheWindowReadsEveryHeadsChecksAsUnread|TestAMemberWhoseChecksTheWindowHasNotReadLeavesAfterTheBound|TestAMemberWithUnreadChecks|TestStagingHalf|TestStagingNonHoldReadiness|TestAMemberTheWindowHolds|TestALandingDoesNotKnow|TestTheMergeBotKeepsAPassedRun|TestMergeBotReady|TestMergeBotView|TestAnIssueReadThatDoesNotEnd'
STORE='TestStagingWaitStamps|TestStalledEndingRejects|TestADepartureKeepsThePullRequests|TestStagingHalfConsumption|TestSettleStageEraHalves|TestASplitIsNoResult'
GATE='TestGateFallbackKeepsGapsDistinctFromReadErrors|TestTheGatesAnswerRestsOnCI|Gate'

summary() {
  grep -E -- '^(=== RUN|--- FAIL|--- PASS|    --- FAIL|    --- PASS|FAIL|ok)|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:' "$1" | grep -v '^=== RUN' | head -${2:-200}
}

echo "### BASELINE $(git rev-parse HEAD)"
go test -tags testhooks -count=1 -v -run "$NAMED" "$M" > /tmp/base-m.log 2>&1; echo "BASELINE mergebot exit=$?"; summary /tmp/base-m.log 300
go test -tags testhooks -count=1 -v -run "$STORE" "$S" > /tmp/base-s.log 2>&1; echo "BASELINE mergebotstore exit=$?"; summary /tmp/base-s.log 100
go test -tags testhooks -count=1 -run "$GATE" "$C" > /tmp/base-c.log 2>&1; echo "BASELINE checks exit=$?"; summary /tmp/base-c.log 60

control() {
  local name=$1 pkg=$2 re=$3 file=$4 expr=$5
  perl -0pi -e "$expr" "$file"
  if git diff --quiet; then echo "### CONTROL $name: NOT PLANTED"; return; fi
  echo "### CONTROL $name"
  git diff --unified=0 | grep -E '^[-+][^-+]'
  go test -tags testhooks -count=1 -v -run "$re" "$pkg" > "/tmp/c-$name.log" 2>&1
  echo "CONTROL $name exit=$?"
  summary "/tmp/c-$name.log" 60
  git checkout -- .
}

R=internal/dispatch/mergebot
control a "$M" 'TestAMemberWhoseChecksTheWindowHasNotReadLeavesAfterTheBound' "$R/staging_readiness.go" \
  's/bases\[pr\.BaseRef\], dbNow\)/bases[pr.BaseRef], time.Time{})/'
control b "$M" 'TestAMemberWhoseChecksTheWindowHasNotReadLeavesAfterTheBound' "$R/landing_merge.go" \
  's/bases\[pr\.BaseRef\], l\.now\)/bases[pr.BaseRef], time.Time{})/'
control c "$M" 'TestAMemberWhoseChecksTheWindowHasNotReadLeavesAfterTheBound/conclusion' "$R/staging_readiness.go" \
  's/stagingLeft\(s, member, LeftNotReady, run, fact, named\)/stagingLeft(s, member, map[bool]string{true: LeftOwnFailure, false: LeftNotReady}[fact == "fact_not_read: checks"], run, fact, named)/'
perl -0pi -e 's/\t\tif two\.reason != mergebot\.LeftNotReady \{\n.*?\n\t\t\}\n//s' "$R/ci_held_test.go"
control c2 "$M" 'TestAMemberWhoseChecksTheWindowHasNotReadLeavesAfterTheBound/conclusion' "$R/staging_readiness.go" \
  's/stagingLeft\(s, member, LeftNotReady, run, fact, named\)/stagingLeft(s, member, map[bool]string{true: LeftOwnFailure, false: LeftNotReady}[fact == "fact_not_read: checks"], run, fact, named)/'
control d "$M" 'TestAMemberWithUnreadChecksAndAFailedIssueFactLeavesAtOnce' "$R/staging_readiness.go" \
  's/(\t\tresults, err := b\.readIssueResults\()/\t\tif true {\n\t\t\treturn Readiness{}, nil, errPeerReadPending\n\t\t}\n$1/'
control e "$M" 'TestAMemberWithUnreadChecksWaitsForIssueFactsThatAreNotReadAndFailed' "$R/staging_readiness.go" \
  's/(\t\t\t\t"repo", staging\.Repo, "number", member\.Number, "head", member\.Head, "error", err\)\n)/$1\t\t\treturn notRead(LeftOutFactIssueResults), nil, nil\n/; s/(\tr := issueReadiness\(claimed, results\)\n)/$1\tif true {\n\t\treturn r, !r.Ready\n\t}\n/'
control g "$M" 'TestAMemberWhoseChecksTheWindowHasNotReadLeavesAfterTheBound' "$R/staging_errors.go" \
  's/end := stagingRunEnd\(s\)/end := stagingVerdictClock(s.Pushes[len(s.Pushes)-1])/'
control h "$S" 'TestStagingHalfConsumptionIsAtomicAndNeverReadAgain' "$R/mergebotstore/staging_halves.go" \
  's/ \|\| err == nil && latest != group//'
control i "$M" 'TestAnIssueReadThatDoesNotEndHoldsNoMemberPastTheBound' "$R/staging_readiness.go" \
  's/\t\tif checksUnreadWaitOver\(staging, now\) \{\n\t\t\treturn notRead\(LeftOutFactChecks\), nil, nil\n\t\t\}\n(.*?)(\t\treturn Readiness\{\}, nil, errPeerReadPending\n)/$1\t\tif checksUnreadWaitOver(staging, now) {\n\t\t\treturn notRead(LeftOutFactChecks), nil, nil\n\t\t}\n$2/s'
control j "$M" 'TestAMemberWithUnreadChecksAndAFailedIssueFactLeavesAtOnce' "$R/staging_readiness.go" \
  's/if !results\.Read && len\(results\.ReadFailed\) > 0 \{/if false {/'
control k "$M" 'TestMergeBotReadyTakesOnlyAHeadWhereEveryFactHolds' "$R/group.go" \
  's/\t\tcase readiness\.Reason == LeftOutNotJudged && checksUnread\(pr, in\.Snapshot, bases\[pr\.BaseRef\]\):\n\t\t\treadiness = notRead\(LeftOutFactChecks\)\n//'
echo "### DONE"
