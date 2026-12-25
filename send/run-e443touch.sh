#!/bin/bash
# run-e443touch.sh: the tester's internal/session attacks at e443618b, with RecordWithin's removed flag
# (send/e443-session/). Logs in send/re443touch/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/re443touch; rm -rf $R; mkdir -p $R
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
H=$S/t-e443618b/packages/envoy
cp $S/e443-session/*.go $H/internal/session/
echo "command: cd $H && go test -race -count=1 -v -timeout 30m -run '^(TestTesterAttack|TestTesterObserve)' ./internal/session" > $R/touch-head.log
(cd $H && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 30m -run '^(TestTesterAttack|TestTesterObserve)' ./internal/session) >> $R/touch-head.log 2>&1
echo "touch-head exit=$? $(date -u +%T)" >> $R/results.txt
