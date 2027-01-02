set -u
T='^TestAFurtherChangeQuestionNamesASecondWriteOnlyWithAQuarterOfTheFirstsShare$'
P=internal/dispatch/changeplan
cp $P/operations.go /tmp/ops-new.go
cp redbase/s3-operations.go.txt $P/operations.go
echo red3-start
go test -tags testhooks -count=1 -run "$T" ./$P 2>&1 | grep -v 'go: downloading'
echo red3-end
cp /tmp/ops-new.go $P/operations.go
go vet -tags testhooks ./$P && echo vet3-ok
go test -tags testhooks -count=1 ./$P 2>&1 | grep -v 'go: downloading' | tail -5
go test -tags testhooks -count=1 -v -run "$T|^TestANearEvenQuestionNamesEachWriteOnce$|^TestEveryShareOfAFurtherChangeLikelierThanNothingMoreIsARowOrAQuestion$|^TestANearEvenFurtherChangeIsAskedBesideTheRowsThePlanHas$" ./$P 2>&1 | grep -E '^(--- |ok|FAIL)'
