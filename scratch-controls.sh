#!/usr/bin/env bash
set -u
cd "$(git rev-parse --show-toplevel)/packages/envoy"
M=./internal/dispatch/mergebot/
S=./internal/dispatch/mergebot/mergebotstore/
NAMED='TestTheMergeBotWaitsWhileTheWindowReadsEveryHeadsChecksAsUnread|TestAMemberWhoseChecksTheWindowHasNotReadLeavesAfterTheBound|TestAMemberWithUnreadChecks|TestStagingHalf|TestAnIssueReadThatDoesNotEnd|TestMergeBotLandingReads|TestTheMergeBotKeepsAPassedRun'
RACES='TestAHalfIsNotConsumedOnAGroupThatANewerGroupReplacedMeanwhile|TestALateWaitDoesNotMoveTheStampBack'

summary() {
  grep -E -- '^(--- FAIL|--- PASS|    --- FAIL|FAIL|ok)|_test\.go:[0-9]+: [^s]|\.go:[0-9]+:[0-9]+:' "$1" | head -${2:-200}
}

echo "### BASELINE $(git rev-parse HEAD)"
go test -tags testhooks -count=1 -v "$S" > /tmp/base-s.log 2>&1; echo "BASELINE mergebotstore (whole package) exit=$?"; grep -cE '^--- PASS' /tmp/base-s.log; summary /tmp/base-s.log 40 | grep -vE '^--- PASS'
go test -tags testhooks -count=20 -v -run "$RACES" "$S" > /tmp/base-r.log 2>&1; echo "BASELINE races x20 exit=$?"; grep -cE '^--- PASS' /tmp/base-r.log; summary /tmp/base-r.log 40 | grep -vE '^--- PASS'
go test -tags testhooks -count=1 -v -run "$NAMED" "$M" > /tmp/base-m.log 2>&1; echo "BASELINE mergebot named exit=$?"; grep -cE '^--- PASS' /tmp/base-m.log; summary /tmp/base-m.log 60 | grep -vE '^--- PASS'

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
control l "$S" 'TestAHalfIsNotConsumedOnAGroupThatANewerGroupReplacedMeanwhile' "$R/mergebotstore/staging_halves.go" \
  's/\tvar marked bool\n.*?(\tvar latest uuid\.UUID\n)/$1/s'
control m "$S" 'TestALateWaitDoesNotMoveTheStampBack' "$R/mergebotstore/staging_completion.go" \
  's/waited_at=greatest\(waited_at,now\(\)\)/waited_at=now()/'
control h "$S" 'TestStagingHalfConsumptionIsAtomicAndNeverReadAgain' "$R/mergebotstore/staging_halves.go" \
  's/ \|\| err == nil && latest != group//'
control g "$M" 'TestAMemberWhoseChecksTheWindowHasNotReadLeavesAfterTheBound' "$R/staging_errors.go" \
  's/end := stagingRunEnd\(s\)/end := stagingVerdictClock(s.Pushes[len(s.Pushes)-1])/'
echo "### DONE"
