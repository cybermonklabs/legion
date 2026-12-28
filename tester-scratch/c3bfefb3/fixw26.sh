N=$(cat /legion/scratch/tmp/infra9586-tester-current); F=$N/clone/packages/envoy; cd $F; export GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
for x in w1:TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond c26:TestATakeThatCannotReadThePriorSendsSendsNothing; do m=${x%%:*}; python3 - $N/mutfix/$m $F <<'PY'
import json,sys
d,c=sys.argv[1:]; json.dump({'Replace':{c+'/'+x:d+'/'+x for x in json.load(open(d+'/files.json'))['files']}},open(d+'/overlay.json','w'))
PY
echo "== $m"; go test -count=1 -timeout 120s -overlay=$N/mutfix/$m/overlay.json -run "^${x#*:}\$" ./internal/dispatch/outbox/ 2>&1 | grep -E '_test\.go:[0-9]+:|^(ok|FAIL|---)|\.go:[0-9]+:[0-9]+' | grep -v 'cloned from' | cut -c1-260; done
