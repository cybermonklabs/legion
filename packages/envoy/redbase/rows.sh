set -u
P=internal/dispatch/changeplan
cp $P/operations.go /tmp/r-operations.go; cp $P/edits.go /tmp/r-edits.go
cp redbase/r-operations.go.txt $P/operations.go; cp redbase/r-edits.go.txt $P/edits.go
echo red-start
go test -tags testhooks -count=1 -run '^(TestTheLastYesOrNoLooksBesideTheWritesTheRowsMake|TestACommentBesideASuggestionIsACommentAndNotASecondSuggestion)$' ./$P 2>&1 | grep -v 'go: downloading'
echo red-end
cp /tmp/r-operations.go $P/operations.go; cp /tmp/r-edits.go $P/edits.go
go vet -tags testhooks ./$P && echo vet-ok
go test -tags testhooks -count=1 ./$P 2>&1 | grep -v 'go: downloading' | tail -30
go test -tags testhooks -count=1 -v -run '^(TestTheLastYesOrNoLooksBesideTheWritesTheRowsMake|TestACommentBesideASuggestionIsACommentAndNotASecondSuggestion|TestALeftOutLineQuotesTheWordsOfTheRequestThatNoRowMakes|TestAWriteTheRequestMayStillAskForIsALineWhereThePlanWouldEndWithoutAWord)$' ./$P 2>&1 | grep -E '^(--- |ok|FAIL)'
mkdir -p $OUT && go test -tags testhooks -c -o $OUT/changeplan-live-rows.test ./$P && echo bin-ok
