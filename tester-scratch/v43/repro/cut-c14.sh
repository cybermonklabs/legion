#!/usr/bin/env bash
# cut-c14.sh: my reconnect case with control 14 in (the outbox asks the reply path once per scan).
N=$(cat /legion/scratch/tmp/infra9586-tester-current); F=$N/clone/packages/envoy; python3 - $N $F <<'PY'
import json,sys
n,f=sys.argv[1:]; r={f+'/cmd/dispatch/zz_tester_withdrawn_cut_test.go':n+'/repro/zz_tester_withdrawn_cut_test.go'}
r.update({f+'/'+k:f'{n}/mut-78f76d80/c14/{k}' for k in json.load(open(n+'/mut-78f76d80/c14/files.json'))['files']}); print(list(r)[1:]); json.dump({'Replace':r},open(n+'/repro/cut-c14.json','w'))
PY
cd $F; GOWORK=off GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" GOFLAGS="-p=2 -overlay=$N/repro/cut-c14.json" go test -count=2 -v -timeout 200s -run '^TestTesterAGrantWithdrawnMidScanThenAReconnectSendsNothingMore$' ./cmd/dispatch/ 2>&1 | grep -E '^(ok|FAIL|---|panic)|_test\.go:[0-9]+|\.go:[0-9]+:[0-9]+' | grep -v 'cloned from' | cut -c1-400
