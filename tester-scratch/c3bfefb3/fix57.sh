N=$(cat /legion/scratch/tmp/infra9586-tester-current); F=$N/clone/packages/envoy; cd $F; export GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
for m in c05 c07; do python3 - $N/mutfix/$m $F <<'PY'
import json,sys
d,c=sys.argv[1:]; json.dump({'Replace':{c+'/'+x:d+'/'+x for x in json.load(open(d+'/files.json'))['files']}},open(d+'/overlay.json','w'))
PY
echo "== $m"; go test -count=1 -overlay=$N/mutfix/$m/overlay.json -run '^TestALaneWindowKeepsItsOrderThroughAFailedSend$' ./internal/dispatch/outbox/ 2>&1 | grep -E '_test\.go:[0-9]+:|^(ok|FAIL|---)|--- (FAIL|PASS)|declared|undefined|\.go:[0-9]+:[0-9]+' | grep -v 'cloned from' | cut -c1-300; done
