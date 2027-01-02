# gaps.sh <label> : TestZZCommentGaps, then TestZZTimeout with the real minute, in round1/ as it stands
cd $TMPDIR/tester10598/round1/packages/envoy; B=internal/dispatch/store/cmd/baseline; L=$TMPDIR/tester10598/runs/zz-gaps-$1.log
export DISPATCH_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:55671/postgres?sslmode=disable' GOMAXPROCS=3
go test -v -tags testhooks -count=1 -timeout 25m ./$B -run '^TestZZCommentGaps$' > $L 2>&1; echo "gaps exit $?"
cp $B/checkouts_test.go $TMPDIR/tester10598/checkouts.keep; sed -i 's/nextCut{noWait: true, /nextCut{/' $B/checkouts_test.go; grep -c 'nextCut{noWait' $B/checkouts_test.go
go test -v -tags testhooks -count=1 -timeout 10m ./$B -run '^TestZZTimeout$' >> $L 2>&1; echo "timeout exit $?"; cp $TMPDIR/tester10598/checkouts.keep $B/checkouts_test.go
grep -aE '^ZZ|^--- |^ok|^FAIL|^#|\.go:[0-9]+:[0-9]+|ERROR|waits one minute' $L | grep -avE "varying|assertion: ok" | cut -c1-360
git status --short | grep -v zz_
