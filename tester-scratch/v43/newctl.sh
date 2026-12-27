#!/usr/bin/env bash
# newctl.sh <names...>: runs each control of mk43.py on its case in this pod, from the plan of mkplan43.py.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); F=$N/clone/packages/envoy; cd $F; export GOWORK=off GOFLAGS=-p=2 GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_TEST_LAZY_TEMPLATES=1
unset ENVOY_TEST_BINARIES DISPATCH_CURRENT_COMMIT; rm -rf $N/mutfix; python3 $N/mk43.py $F $N/mutfix || exit 9; mkdir -p $N/runs
python3 $N/mkplan43.py $N/clone $(git merge-base HEAD origin/main 2>/dev/null || git log --merges --format=%P -1 HEAD | awk '{print $2}') $N/jobs/plan-pod.json | grep -E 'NOT FOUND|numbers'
for m in "$@"; do python3 - $N/mutfix/$m $F <<'PY'
import json,sys
d,c=sys.argv[1:]; json.dump({'Replace':{c+'/'+x:d+'/'+x for x in json.load(open(d+'/files.json'))['files']}},open(d+'/overlay.json','w'))
PY
read -r pkg pat < <(jq -r --arg m $m '.controls[]|select(.label==$m)|.pkg+" ^("+(.roots|join("|"))+")$"' $N/jobs/plan-pod.json)
echo "== $m"; go test -count=1 -timeout 100s -overlay=$N/mutfix/$m/overlay.json -run "$pat" ./$pkg/ >$N/runs/pod-$m.out 2>&1; echo "exit $?"
grep -E '_test\.go:[0-9]+:|^(ok|FAIL)|--- FAIL|\.go:[0-9]+:[0-9]+' $N/runs/pod-$m.out | grep -vE 'cloned from|^FAIL$|solo template' | cut -c1-270 | head -7; done; rm -rf $N/mutfix; echo NEWCTL DONE
