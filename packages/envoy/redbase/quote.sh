set -u
P=internal/dispatch/changeplan
cp $P/chosen.go /tmp/q-chosen.go
cp redbase/q-chosen.go.txt $P/chosen.go
echo red-start
go test -tags testhooks -count=1 -run '^TestALeftOutLineQuotesTheWordsOfTheRequestThatNoRowMakes$' ./$P 2>&1 | grep -v 'go: downloading'
echo red-end
cp /tmp/q-chosen.go $P/chosen.go
go vet -tags testhooks ./$P && echo vet-ok
go test -tags testhooks -count=1 ./$P 2>&1 | grep -v 'go: downloading' | tail -30
go test -tags testhooks -count=1 -v -run '^(TestALeftOutLineQuotesTheWordsOfTheRequestThatNoRowMakes|TestALineThatAPartOfTheRequestIsLeftOutStandsBesideTheRows|TestAWriteTheRequestMayStillAskForIsALineWhereThePlanWouldEndWithoutAWord)$' ./$P 2>&1 | grep -E '^(--- |ok|FAIL)'
go build ./... && echo build-ok
