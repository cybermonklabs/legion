d=internal/dispatch/changeplan
r=redbase
t1='^(TestANearEvenFurtherChangeIsAskedBesideTheRowsThePlanHas|TestEveryShareOfAFurtherChangeLikelierThanNothingMoreIsARowOrAQuestion)$'
t2='^TestAFurtherChangeThePlanAlreadyHoldsIsNotAskedAndOneItLacksIs$'
t3='^(TestANearEvenFurtherChangeIsAskedBesideTheRowsThePlanHas|TestEveryShareOfAFurtherChangeLikelierThanNothingMoreIsARowOrAQuestion|TestAFurtherChangeThePlanAlreadyHoldsIsNotAskedAndOneItLacksIs|TestAWriteIsHeldOnlyWhenARowOfEveryIssueTheRequestNamesHoldsWhatItSets|TestANearEvenQuestionNamesEachWriteOnce)$'
fix=$(mktemp -d)
go vet -tags testhooks ./$d && echo vet-ok
for f in operations.go chosen.go operations_test.go chosen_test.go; do cp $d/$f $fix/$f; done
for f in operations.go chosen.go operations_test.go; do cp $r/s2-$f.txt $d/$f; done
awk '/^func TestAWriteIsHeldOnlyWhenARowOfEveryIssueTheRequestNamesHoldsWhatItSets/{skip=1} skip&&/^}/{skip=0;next} /going\/agentwire"$/{next} !skip' $fix/chosen_test.go > $d/chosen_test.go
echo red2-start
go test -tags testhooks -count=1 -v -run "$t2" ./$d 2>&1 | grep -E '^\s*(--- |ok|FAIL)|_test\.go:' | head -20 || true
echo red2-end
for f in operations.go chosen.go operations_test.go chosen_test.go; do cp $fix/$f $d/$f; done
go vet -tags testhooks ./$d && echo vet2-ok
go test -tags testhooks -count=1 ./$d
go test -tags testhooks -count=1 -v -run "$t3" ./$d 2>&1 | grep -E '^\s*(--- |ok|FAIL)'
