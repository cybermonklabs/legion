#!/usr/bin/env bash
# c01ten.sh: control 1 ten times on the two repaired lane tests at clone2's head: each case must reach its check, not a wait that gives up.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); cd $N/clone2/packages/envoy; git rev-parse --short=8 HEAD; export GOWORK=off GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
python3 -c "
import json;n='$N';print(json.dumps({'Replace':{n+'/clone2/packages/envoy/'+f:n+'/mut-0fcddb6c/c01/'+f for f in json.load(open(n+'/mut-0fcddb6c/c01/files.json'))['files']}}))" > $N/repro/c01ten.json
GOFLAGS="-p=2 -overlay=$N/repro/c01ten.json" go test -count=10 -v -timeout 900s -run '^(TestALaneWindowKeepsItsOrderThroughAFailedSend|TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches)$/^(refused|the_lane_in_one_run|the_lane_in_two_runs)$' ./internal/dispatch/outbox/ > $N/repro/c01ten.log 2>&1
grep -E '^ *--- (PASS|FAIL)' $N/repro/c01ten.log | sed -E 's/ \([0-9.]+s\)//' | sort | uniq -c; grep -E '_test\.go:[0-9]+: ' $N/repro/c01ten.log | grep -vE 'cloned from|storetest' | cut -c1-240 | sort | uniq -c | sort -rn | head -6; echo C01 DONE
