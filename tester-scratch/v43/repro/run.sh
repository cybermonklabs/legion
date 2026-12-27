N=$(cat /legion/scratch/tmp/infra9586-tester-current); F=$N/clone/packages/envoy; cd $F; export GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
printf '{"Replace":{"%s":"%s"}}' $F/internal/dispatch/outbox/zz_tester_held_back_test.go $N/repro/zz_tester_held_back_test.go > $N/repro/overlay.json
go test -count=1 -v -overlay=$N/repro/overlay.json -run '^TestEventsHeldBackBehindAFailedSingleSendGoAsOneBatch$' ./internal/dispatch/outbox/ 2>&1 | grep -E 'zz_tester|_test\.go:[0-9]+:|^(ok|FAIL|---)|\.go:[0-9]+:[0-9]+' | grep -v 'cloned from' | cut -c1-400
