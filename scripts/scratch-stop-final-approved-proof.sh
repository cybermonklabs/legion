#!/usr/bin/env bash
set -euo pipefail
export GOMAXPROCS=4 GOMEMLIMIT=5GiB GOFLAGS=-p=2
roots='TestANativeHoldWithNoRecordedEventIsProvenFromTheIssuesOwnLog|TestALateHiddenNoticeDoesNotShareTheManagingParentParksFence|TestAHiddenStopNoticeWakesEveryRecordedDescendant|TestANativeSessionTodoKeepsTheAncestorStopThatReachedItsOwnPark'
go -C packages/daemon test ./internal/daemon -vet=off -count=1 -v -timeout=5m -run "^($roots)\$"
roots='TestAStopThatReachesAnIssueAtDoneNamesItsSourceInTheSessionsEnd|TestAStopNoticeKeepsAnAlreadyHeldIssueWithoutEndingItsSessionAgain|TestALegacyResumeClearsOnlyTheIssuesOwnAuthorizedStop'
go -C packages/daemon test ./internal/workflow -vet=off -count=1 -v -timeout=3m -run "^($roots)\$"
