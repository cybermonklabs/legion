# moved.sh : TestZZMoved in the pod, on the code of round1/
cd $TMPDIR/tester10598/round1/packages/envoy; export DISPATCH_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:55671/postgres?sslmode=disable' GOMAXPROCS=3
go test -v -tags testhooks -count=1 -timeout 20m ./internal/dispatch/store/cmd/baseline -run "^TestZZMoved\$${1:+/$1}" > $TMPDIR/tester10598/runs/zz-moved.log 2>&1; echo "exit $?"
grep -aE '^ZZ|^ok|^FAIL|^#|^ +--- FAIL' $TMPDIR/tester10598/runs/zz-moved.log | cut -c1-430
