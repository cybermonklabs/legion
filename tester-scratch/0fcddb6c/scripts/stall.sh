#!/usr/bin/env bash
# stall.sh: the three timed outbox tests at clone2's head, each with a planted stall: st1 30 ms before a batch's 11th message, st2 300 ms before the proxy freezes the server's replies.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); cd $N/clone2/packages/envoy; git rev-parse --short=8 HEAD; export GOWORK=off GOMEMLIMIT=3GiB DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
t() { echo "== $1: $2"; GOFLAGS="-p=2 -overlay=$N/mut-stall/$1.json" go test -count=5 -v -timeout 400s -run "$2" ./internal/dispatch/outbox/ > $N/repro/stall-$1.log 2>&1; grep -E '^ *--- (PASS|FAIL)' $N/repro/stall-$1.log | sed -E 's/ \([0-9.]+s\)//' | sort | uniq -c; grep -E '_test\.go:[0-9]+: ' $N/repro/stall-$1.log | grep -vE 'cloned from|storetest' | sed -E 's/0x[0-9a-f]+/X/g' | cut -c1-260 | sort | uniq -c | sort -rn | head -4; }
t st1 '^(TestALaneWindowKeepsItsOrderThroughAFailedSend|TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches)$/^(refused|the_lane_in_one_run|the_lane_in_two_runs)$'
t st2 '^TestABatchCutOffInFlightKeepsItsOrder$'
git status --short | head -3; echo STALL DONE
