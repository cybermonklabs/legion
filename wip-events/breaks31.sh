export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${LEGION_TEST_PG_DSN:-}}"
echo "EV db ${DISPATCH_TEST_DATABASE_URL:+given}"
S=$(mktemp -d); T=./internal/dispatch/api/tests
run() { # <tree> <package> <tests>
  cd $S/$1/packages/envoy || return
  go test -tags testhooks -count=1 -timeout 20m -run "^($3)\$" $T/$2 > $S/$1.${2//\//_}.txt 2>&1; echo "EV $1 $2 exit=$?"
  grep -aE '^(---|\s+---) |^(ok|FAIL|panic)|_test.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' $S/$1.${2//\//_}.txt | grep -av -- '--- PASS' | cut -c1-420 | sed "s#^#EV $1 $2 | #" | sed -n 1,60p
}
R='TestV2LogPositions|TestTheListOfEventsRefusesWhatItCannotTake|TestAnOpenWriteHoldsTheWholeLogBackAndNoListOfAnotherIssue|TestEachListOfEventsAnswersAPastTime|TestTheEventListOfAnOwnerAnswersItsTagUntilAnEventIsWritten|TestTheReadersOfTheWholeLogReadItAsBefore|TestTheEventsOfAnOwnerAreReadByItsOwnIndex|TestTheEventsOfAnOwnerHaveOneOrderByIDAndBySeq|TestTheRecordsOfAPlanAndAStepStandInTheWholeLogAlone|TestEachRouteThatAnswersARestrictedMemberSaysWhy|TestTheV2LogsStopAtTheCut|TestEachRouteRunsOnTheRequestPoolOrIsListed|TestEachRefusalOfAV2RouteFollowsTheCases'
I='TestTheEventsOfAnOwnerAreTheSameAtBothAddresses|TestTheEventListOfAnOwnerKeepsTheTypesThatItNames|TestTheWholeLogKeepsTheEventsThatItsIDsName|TestAListOfEventsDoesNotMixOldAccessWithNewEvents|TestTheLogAtAPastTimeGoesByTodaysAccess|TestAnEventReadAtAPastTimeIsOneAnswer|TestTheEventLogLeavesOutTheEventsOfAHiddenProject|TestAnIssuesEventsKeepWhatAHiddenIssueRecordedToThemselves|TestTheAccessCasesReadAsTheLedgerSays'
P='TestEachListOfEventsIsReadWholeByItsNextPages|TestASecondReadOfTheEventsOfAnIssueReadsNoEvent|TestANewIssueUnderARecycledKeyIsNeverAnsweredTheOldIssuesLists'
for t in whole $BREAKS; do
  git worktree add -q --detach $S/$t HEAD
  [ $t = whole ] || python3 -I scratch-sbs/breaks31.py $S/$t $t | sed 's/^/EV /'
done
for t in $BREAKS; do case $t in d|e|f) (T=./internal/dispatch; run $t app/humaconfig Test.*; run $t platform/routing Test.*);; esac; done
BREAKS=$(echo " $BREAKS " | sed 's/ [def]\b//g')
for t in whole $BREAKS; do (run $t routes "$R"); (run $t sight "$I"); (run $t rest "$P"); done
if [ -n "$KIT" ]; then
  cd $S/whole/packages/envoy
  go test -tags testhooks -count=1 -timeout 20m ./internal/dispatch/app/... ./internal/dispatch/platform/routing/... ./internal/dispatch/accesslog/... ./internal/dispatch/api/humaserve/... ./internal/dispatch/asof/ > $S/kit.txt 2>&1; echo "EV kit exit=$?"
  grep -aE '^(---|\s+---) |^(ok|FAIL|panic)|_test.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' $S/kit.txt | grep -av -- '--- PASS' | cut -c1-500 | sed "s/^/EV kit | /" | sed -n 1,80p
  go test -tags testhooks -count=1 -run '^TestTheAbsentFieldsFixtureIsTheDeclarations$' ./internal/dispatch/app -update > /dev/null 2>&1; echo "EV absent update $?"
  git add -A -N .; git diff --stat | sed 's/^/EV f /'; git diff --binary | gzip -9 | base64 -w 1000 | sed 's/^/OUT /'
fi
echo "EV done"
