N=$(cat /legion/scratch/tmp/infra9586-tester-current); F=$N/clone/packages/envoy; cd $F; git rev-parse --short=8 HEAD; export GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=2GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
rm -rf $N/mutx10; python3 $N/mk43.py $F $N/mutx10 >/dev/null; python3 - $N/mutx10/x10 $F <<'PY'
import json,sys
d,c=sys.argv[1:]; json.dump({'Replace':{c+'/'+x:d+'/'+x for x in json.load(open(d+'/files.json'))['files']}},open(d+'/overlay.json','w'))
PY
echo "== the named test with the fault"; go test -count=1 -v -timeout 60s -overlay=$N/mutx10/x10/overlay.json -run '^TestASendToASessionWaitsForTheAnswerToAnEarlierTopicSendOfItsBatch$' ./internal/dispatch/outbox/ 2>&1 | grep -E '^(ok|FAIL|---)|order_test\.go:[0-9]+|\.go:[0-9]+:[0-9]+' | cut -c1-260
echo "== the rest of the outbox's order tests with the fault"; T=$(grep -hoE '^func Test[A-Za-z0-9_]+' internal/dispatch/outbox/order_test.go internal/dispatch/outbox/lane_window_test.go internal/dispatch/outbox/plan_chains_test.go 2>/dev/null | sed 's/func //' | grep -v 'WithinASecond' | paste -sd'|'); go test -count=1 -timeout 150s -overlay=$N/mutx10/x10/overlay.json -run "^($T)\$" ./internal/dispatch/outbox/ 2>&1 | grep -E '^(ok|FAIL)|--- FAIL|_test\.go:[0-9]+: .*want' | cut -c1-260 | head -8; rm -rf $N/mutx10
