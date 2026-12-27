N=$(cat /legion/scratch/tmp/infra9586-tester-current); cd $N/clone/packages/envoy; export GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
T=$(grep -oE '^func Test[A-Za-z0-9_]+' internal/dispatch/outbox/prior_sends_test.go | sed 's/func //' | paste -sd'|')
go test -count=1 -v -timeout 200s -overlay=$N/repro/fix4.json -run "^(TestEventsHeldBackBehindAFailedSingleSendGoAsOneBatch|$T)\$" ./internal/dispatch/outbox/ 2>&1 | grep -E 'zz_tester|^(ok|FAIL|---)|_test\.go:[0-9]+: [a-z].*want|\.go:[0-9]+:[0-9]+' | grep -v 'cloned from' | cut -c1-300
