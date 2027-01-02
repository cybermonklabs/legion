# tt.sh <tree> <run regexp> <log name>
H=$TMPDIR/tester10598; export PATH=/usr/lib/postgresql/18/bin:$PATH GOMAXPROCS=3 DISPATCH_TEST_DATABASE_URL="${SRV:-postgres://postgres@127.0.0.1:55671/postgres?sslmode=disable}"
B=$H/$1/packages/envoy/internal/dispatch/store/cmd/baseline
cp $H/zz_*_test.go $B/
cd $H/$1/packages/envoy && go test -v -tags testhooks -count=1 -timeout 40m ./internal/dispatch/store/cmd/baseline -run "$2" > $H/runs/$3.log 2>&1; echo "exit $?"
grep -aE "^ZZ|^#|\.go:[0-9]+:[0-9]+: |^panic|^--- FAIL|^ok|^FAIL" $H/runs/$3.log | cut -c1-${W:-460}
