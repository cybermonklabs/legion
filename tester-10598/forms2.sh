# forms2.sh : TestZZArgumentForms in the pod
cd $TMPDIR/tester10598/round1/packages/envoy; export DISPATCH_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:55671/postgres?sslmode=disable' GOMAXPROCS=3
go test -v -tags testhooks -count=1 -timeout 20m ./internal/dispatch/store/cmd/baseline -run '^TestZZArgumentForms(Gone)?$' > $TMPDIR/tester10598/runs/zz-forms2.log 2>&1; echo "exit $?"
grep -aE '^ZZ|^--- |^ *--- |^ok|^FAIL|^#|\.go:[0-9]+:[0-9]+|ERROR' $TMPDIR/tester10598/runs/zz-forms2.log | grep -avE "cut: varying|assertion: ok" | cut -c1-330
