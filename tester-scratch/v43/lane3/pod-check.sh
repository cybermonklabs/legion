#!/usr/bin/env bash
# pod-check.sh: compiles the timing case on main and on the head in the pod and runs it once on each.
N=$(cat /legion/scratch/tmp/infra9586-tester-current); exec 9>/legion/scratch/tmp/infra9586/go.lock; flock 9; export GOWORK=off CGO_ENABLED=1 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" GOFLAGS=-p=2
for l in main head; do d=$N/clone2; [ $l = main ] && d=$N/mainwt; o=$d/packages/envoy/internal/dispatch/outbox
printf '{"Replace":{"%s/zz_tester_lane_test.go":"%s","%s/zz_tester_window_test.go":"%s"}}' $o $N/lane3/zz_tester_lane_test.go $o $N/lane3/${l}_test.go > $N/lane3/$l.json
echo "== $l $(git -C $d rev-parse --short=8 HEAD)"; (cd $d/packages/envoy && go test -count=1 -v -timeout 200s -overlay=$N/lane3/$l.json -run '^TestTesterLaneOneAtATime$' ./internal/dispatch/outbox/) 2>&1 | grep -E 'LANE|^(ok|FAIL|---)|\.go:[0-9]+:[0-9]+|_test\.go:[0-9]+: |panic' | grep -v cloned | cut -c1-300; done
