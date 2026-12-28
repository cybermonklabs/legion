#!/usr/bin/env bash
# Every part runs, whatever the one before it answered. "=== END <part> exit <n>" gives each answer.
root=$(cd "$(dirname "$0")/.." && pwd); cd "$root/packages/envoy" || exit 1
part() { local name=$1; shift; echo "=== BEGIN $name $(date -u +%T)"; "$@"; echo "=== END $name exit $? $(date -u +%T)"; }
wanted=" $* "
has() { [[ $wanted == "  " || $wanted == *" $1 "* ]]; }
t() { go test -count=1 -v -timeout 60m "$@"; }
has vet && part vet go vet ./internal/contracts/ ./internal/dispatch/... ./cmd/listener/ ./cmd/dispatch/
has new && part new go test -count=1 -v -timeout 60m -run '^(TestAFollowerThatOnlyItsHiddenEntryMadeIsFoundNowhere|TestAVisibleEntryShowsAFollowerFromItsTimeOn|TestAThreadsFollowIsFoundByWhoMadeIt|TestAThreadWriteTellsNothingOfAHiddenReply|TestFollowersCostNoStatementMoreWhileNothingIsHidden|TestOnlyAFullMemberOfEveryProjectSeesEveryWriter|TestAnEventsFollowerIsFoundByAnyEntryButItsOwnHiddenOnes)$' ./internal/dispatch/api/
has cost && part cost go test -count=1 -v -timeout 60m -run '^TestFollowsReadTheirEventsByTime$' ./internal/dispatch/api/
times() { local f=internal/dispatch/api/follower_times_test.go; cp "$root/scratch-controls/follower_times_test.go.txt" $f; t -run '^TestFollowerTimes$' ./internal/dispatch/api/; local code=$?; rm $f; return $code; }
has times && part times times
on_base() { local b; b=$(mktemp -d) && git -C "$root" worktree add -q --detach "$b/base" HEAD~1 && (cd "$b/base/packages/envoy" && t -run '^(TestOwnerAnsweredDeliveryRecordsItsStoredHiddenSession|TestTextDerivesReferencesAndExcerptsAcrossProjectPolicies)$' ./internal/dispatch/api/); }
has base && part base on_base
has old && part old go test -count=1 -v -timeout 60m -run 'Follow|Approval|Thread|References|Edges|Inbox|HiddenSession|NamesNoHidden|EventsProject|EventReader' ./internal/dispatch/api/
has near && part near go test -count=1 -v -timeout 60m ./internal/contracts/ ./internal/dispatch/asks/ ./internal/dispatch/asof/ ./internal/dispatch/outbox/... ./internal/dispatch/sessionanswers/
has listener && part listener go test -count=1 -v -timeout 60m -run 'Follower|Frame|Edge|Payload' ./cmd/listener/
schemas() { go run ./cmd/dispatch openapi || return; go run ./cmd/dispatch openapi --check || return; echo "SCHEMA DIFF"; git -C "$root" --no-optional-locks diff -- packages/contracts/schemas | cat; echo "SCHEMA END"; }
has openapi && part openapi schemas
has controls && part controls python3 "$root/scratch-controls/controls.py"
has anchor && part anchor go test -count=1 -v -timeout 60m -run '^TestAnEditShowsNothingHiddenOfTheAnchorsItRefreshes$' ./internal/dispatch/api/
has owner && part owner go test -count=1 -v -timeout 60m -run 'Owner|Import|Hidden|Attribut|Reopen|Anchor|External' ./internal/dispatch/api/
has around && part around go test -count=1 -v -timeout 60m ./internal/dispatch/docs/ ./internal/dispatch/refs/ ./internal/dispatch/delivery/ ./internal/dispatch/asks/ ./internal/dispatch/boardrank/ ./internal/dispatch/graphstore/ ./internal/dispatch/goingrun/ ./internal/dispatch/prclose/ ./internal/dispatch/access/ ./internal/dispatch/podview/ ./internal/dispatch/privacyanswer/ ./internal/dispatch/events/
reached() { # <name> <packages> <pattern>: the owner steps that the named tests open for a request
  local at; at=$(mktemp -d); OWNER_PLACES=$at/places go test -count=1 -timeout 60m -run "$3" $2 > $at/out 2>&1; echo "=== TESTS $1 exit $? $(grep -cE '^(ok|FAIL)' $at/out)"; grep -E '^(--- FAIL|ok|FAIL|panic)' $at/out | sed -n 1,30p; sort -u $at/places | sed "s/^/PLACE $1 | /"
}
has reach && { echo "=== BEGIN reach $(date -u +%T)"
  reached readwalk ./internal/dispatch/api/ '^(TestNoAnswerNamesAHiddenProjectsAgent|TestTheMountedServerHoldsAHiddenViewerOnEveryRow|TestNoAnswerTellsOfAHiddenSessionThatOnlyTheRosterLists)$'
  reached writewalk ./internal/dispatch/api/ '^(TestNoWriteAnswerNamesAHiddenProjectsAgent[0-9]+|TestAWritesAnswerNamesHiddenToWhoMaySeeIt[0-9]+)$'
  reached seven ./internal/dispatch/api/ '^(TestAnEditShowsNothingHiddenOfTheAnchorsItRefreshes|TestOwnerIssueReopenRepairsAHiddenAncestor|TestOwnerHeadPersistenceDoesNotUseItsReadersAttribution)$'
  reached compare ./internal/dispatch/api/ '^(TestAllPublicDeploymentUnchanged|TestEveryWriteRouteAnswersAsWithEveryProjectPublic.*|TestEverySessionActorWriteRouteAnswersAsWithEveryProjectPublic.*)$'
  reached owner ./internal/dispatch/api/ 'Owner|Hidden|Private|Access'
  echo "=== END reach exit 0 $(date -u +%T)"; }
on_bare() { local b; b=$(mktemp -d) && git -C "$root" worktree add -q --detach "$b/bare" HEAD~4 && git -C "$b/bare" log -1 --format='BARE %h %s' && (cd "$b/bare/packages/envoy" &&
  t -run '^(TestTheHistoricalApprovalReadReadsOnlyMatchingAsks|TestADirectThreadRefusesAHiddenParticipantAsAnUnknownOne|TestEachReferencesAnswerToTheSecondReaderIsItsAnswerWithoutTheRowsItMayNotRead|TestAReferencesReadOfANodeTheReaderMayNotReadAnswersAsOneNoNodeHolds|TestACheckStateNamesNoHiddenResult|TestAnOwedBlockOfAHiddenDocumentAnswersAsAnAddressNobodyHolds|TestTheMountedServerHoldsAHiddenViewerOnEveryRow|TestNoAnswerNamesAHiddenProjectsAgent)$' ./internal/dispatch/api/
  t -run '^(TestAReadThatSeesEveryRowBindsNoAccessRule|TestEachLoaderReadsThroughAnIndexAndTheStoreOncePerList)$' ./internal/dispatch/docs/ ./internal/dispatch/refs/ ./internal/dispatch/asks/ ./internal/dispatch/graphstore/ ./internal/dispatch/access/); }
has bare && part bare on_bare
exit 0
