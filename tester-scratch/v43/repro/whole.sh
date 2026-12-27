N=$(cat /legion/scratch/tmp/infra9586-tester-current); F=$N/clone/packages/envoy; cd $F; git rev-parse --short=8 HEAD; export GOWORK=off GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_TEST_LAZY_TEMPLATES=1; unset ENVOY_TEST_BINARIES DISPATCH_CURRENT_COMMIT
rm -rf $N/mutw; python3 $N/mk43.py $F $N/mutw >/dev/null; python3 - $N $F <<'PY'
import json,sys
n,f=sys.argv[1:]; mine={f+'/cmd/dispatch/zz_tester_whole_start_test.go':n+'/repro/zz_tester_whole_start_test.go'}
json.dump({'Replace':mine},open(n+'/repro/whole.json','w'))
d=n+'/mutw/c29'; r=dict(mine); r.update({f+'/'+x:d+'/'+x for x in json.load(open(d+'/files.json'))['files'] if not x.endswith('_test.go')}); json.dump({'Replace':r},open(n+'/repro/whole29.json','w'))
PY
for x in whole whole29; do echo "== $x"; GOFLAGS="-p=2 -overlay=$N/repro/$x.json" go test -count=1 -v -timeout 200s -run '^TestAWholeDispatchWithoutItsMachineIDStartsUnderAGrantWithoutTheRow$' ./cmd/dispatch/ >$N/runs/$x.out 2>&1; echo "exit $?"; grep -E 'zz_tester_whole|^(ok|FAIL|---)|\.go:[0-9]+:[0-9]+:' $N/runs/$x.out | grep -v 'cloned from\|solo template' | cut -c1-420 | head -12; done; rm -rf $N/mutw; echo WHOLE DONE
