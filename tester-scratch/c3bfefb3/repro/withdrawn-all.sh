#!/usr/bin/env bash
# withdrawn-all.sh: my two whole-Dispatch cases at the clone's head, then with control 30 and with control 31 in the server they start. The edits travel in GOFLAGS, so that the server a test compiles holds them.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); F=$N/clone/packages/envoy; cd $F; S=$(git rev-parse --short=8 HEAD); echo $S
export GOWORK=off GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
for x in head c30 c31; do python3 - $N $S $x <<'PY'
import json,sys
n,s,x=sys.argv[1:4]; f=n+'/clone/packages/envoy/'; r=json.load(open(n+'/repro/withdrawn.json'))['Replace']
if x!='head': r.update({f+k:f'{n}/mut-{s}/{x}/{k}' for k in json.load(open(f'{n}/mut-{s}/{x}/files.json'))['files'] if not k.endswith('_test.go')})
json.dump({'Replace':r},open(f'{n}/repro/withdrawn-{x}.json','w'))
PY
echo "== $x"; GOFLAGS="-p=2 -overlay=$N/repro/withdrawn-$x.json" go test -count=1 -v -timeout 400s -run '^(TestAWholeDispatchKeepsServingWhenItsConfirmedRowIsWithdrawn|TestAWholeDispatchRefusedAtItsStartStaysNotReadyWithoutItsConnection)$' ./cmd/dispatch/ 2>&1 | grep -E 'zz_tester|^(ok|FAIL|---|panic)|\.go:[0-9]+:[0-9]+' | grep -v 'cloned from' | cut -c1-420; done
[ -z "$(git status --short)" ] && echo "checkout clean"; echo WITHDRAWN DONE
