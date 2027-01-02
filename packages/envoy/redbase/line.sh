set -u
P=internal/dispatch/changeplan
mkdir -p /tmp/new && cp $P/*.go /tmp/new/
for f in chosen.go operations.go operations_test.go scripted_testhooks.go parts.go planner.go; do cp redbase/c-$f.txt $P/$f; done
cp redbase/c-chosen_test-red.go.txt $P/chosen_test.go
echo red-start
go test -tags testhooks -count=1 -run '^TestALineThatAPartOfTheRequestIsLeftOutStandsBesideTheRows$' ./$P 2>&1 | grep -v 'go: downloading'
echo red-end
cp /tmp/new/*.go $P/
go vet -tags testhooks ./$P && echo vet-ok
go test -tags testhooks -count=1 ./$P 2>&1 | grep -v 'go: downloading' | tail -30
go test -tags testhooks -count=1 -v -run '^(TestALineThatAPartOfTheRequestIsLeftOutStandsBesideTheRows|TestAWriteTheRequestMayStillAskForIsALineWhereThePlanWouldEndWithoutAWord|TestANearEvenFurtherChangeIsAskedBesideTheRowsThePlanHas|TestAFurtherChangeQuestionNamesASecondWriteOnlyWithAQuarterOfTheFirstsShare)$' ./$P 2>&1 | grep -E '^(--- |ok|FAIL)'
