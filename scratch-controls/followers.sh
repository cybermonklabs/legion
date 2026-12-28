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
has steps && part steps go test -count=1 -v -timeout 60m -run '^(TestAnOwnerStepThatRestsOnTheRoleNeedsAReason|TestAFunctionThatCallsOneThatRestsOnTheRoleRestsOnItToo)$' ./internal/dispatch/store/storetest/
has anchor && part anchor go test -count=1 -v -timeout 60m -run '^TestAnEditShowsNothingHiddenOfTheAnchorsItRefreshes$' ./internal/dispatch/api/
has owner && part owner go test -count=1 -v -timeout 60m -run 'Owner|Import|Hidden|Attribut|Reopen|Anchor|External' ./internal/dispatch/api/
has around && part around go test -count=1 -v -timeout 60m ./internal/dispatch/docs/ ./internal/dispatch/refs/ ./internal/dispatch/delivery/ ./internal/dispatch/asks/ ./internal/dispatch/boardrank/ ./internal/dispatch/graphstore/ ./internal/dispatch/goingrun/ ./internal/dispatch/prclose/ ./internal/dispatch/access/ ./internal/dispatch/podview/ ./internal/dispatch/privacyanswer/ ./internal/dispatch/events/
exit 0
