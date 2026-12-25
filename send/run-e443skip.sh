#!/bin/bash
# run-e443skip.sh: the three skip-path session attacks (catch-up, order B, lagging copy) at e443618b with
# RecordWithin's removed flag false, the path where the write may skip (send/e443-session-skip/).
set -u
S=/legion/scratch/tmp/infra9352-tester/send; R=$S/re443skip; rm -rf $R; mkdir -p $R
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2
H=$S/t-e443618b/packages/envoy
cp $S/e443-session-skip/*.go $H/internal/session/
RE='^(TestTesterAttackACopyCatchingUpDuringTheLeaderReadDoesNotSkipTheWrite|TestTesterAttackACopyHoldingAnotherRecordAtTheLeadersRevisionDoesNotSkipTheWrite|TestTesterAttackALaggingCopyDoesNotSkipTheInterestWriteBeforeAHeldRegistration)$'
echo "command: cd $H && go test -race -count=1 -v -timeout 20m -run '$RE' ./internal/session" > $R/skip-head.log
(cd $H && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 20m -run "$RE" ./internal/session) >> $R/skip-head.log 2>&1
echo "skip-head exit=$? $(date -u +%T)" >> $R/results.txt
cp $S/e443-session/*.go $H/internal/session/
