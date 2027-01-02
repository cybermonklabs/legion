cd packages/envoy; A=internal/dispatch; O=$(mktemp -d); bad=0
echo "HEAD $(git rev-parse HEAD)"
go vet -tags testhooks ./$A/api/inbox ./$A/api/tests/inbox ./$A/api/tests/rest ./$A/store ./$A/inbox/threads > $O/vet 2>&1; echo "vet exit $?"; grep -v '^#' $O/vet | head -20
go vet ./$A/store > $O/vet2 2>&1; echo "vet without tag exit $?"; grep -v '^#' $O/vet2 | head -10
run() { # name, expected exit, tests
  go test -tags testhooks -count=1 -v -timeout 300s -run "^($3)\$" ./$A/api/tests/inbox > $O/$1 2>&1; r=$?
  echo "RUN $1 exit $r, want $2"; [ $r = $2 ] || bad=1
  grep -E "^ *--- |^ok|^FAIL|^panic|_test.go:[0-9]+:" $O/$1 | grep -v "cloned from" | cut -c1-360 | head -${4:-30}; }
T='TestTheStateOfAnAgentLooksOnceForEachConversationOfThePerson|TestUnreadRepliesAreReadFromThePersonsMarkOn|TestTheStateOfAllAgentsAsksForTheWritersOfFirstPostsAtOnce|TestTheMarksOfMessagesAndAgentsAreThoseThatTheAccessRulePasses|TestEveryPageOfMarksIsItsCutOfTheWholeList|TestAPageOfMarksComesWithoutTheRestOfTheList'
run head 0 "$T"
git show HEAD~1:packages/envoy/$A/api/inbox/agent_states.go > $A/api/inbox/agent_states.go
run control-before 1 TestTheStateOfAnAgentLooksOnceForEachConversationOfThePerson 8
printf '%s' "$LEFT" | base64 -d > $A/api/inbox/agent_states.go
run with-left-join 1 TestTheStateOfAnAgentLooksOnceForEachConversationOfThePerson 8
printf '%s' "$ROWS" | base64 -d > $A/api/inbox/agent_states.go
run with-rows-first 1 TestTheStateOfAnAgentLooksOnceForEachConversationOfThePerson 8
git checkout -q -- .
go test -tags testhooks -count=1 -v -timeout 300s -run '^TestTheCountOfUnreadRepliesAsksItsRulesOfTheUnreadOnesAlone$' ./$A/api/tests/rest > $O/rest 2>&1; r=$?; echo "RUN rest exit $r, want 0"; [ $r = 0 ] || bad=1; grep -E "^--- |^ok|^FAIL|_test.go:[0-9]+:" $O/rest | grep -v "cloned from" | cut -c1-360 | head
go test -tags testhooks -count=1 -v -timeout 300s -run '^(TestDismissedConversationsMoveIntoThreads|TestACopyThatChangesADismissalStopsTheMigration|TestEachWriteOfAConversationReachesTheOtherSide|TestAReadReplyOfASecondAgentStaysReadOnBothBuilds|TestALateReplyMovesTheTimeBack|TestTheMoveOfSnoozesStopsAtOneThatItCannotMove|TestEachWriteOfASnoozeReachesTheOtherSide|TestSnoozesApart.*)$' ./$A/store > $O/store 2>&1; r=$?; echo "RUN store exit $r, want 0"; [ $r = 0 ] || bad=1; grep -E "^--- |^ok|^FAIL|_test.go:[0-9]+:" $O/store | grep -v "cloned from" | cut -c1-360 | head -30
exit $bad
