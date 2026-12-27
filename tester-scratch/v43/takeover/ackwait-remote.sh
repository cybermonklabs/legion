#!/usr/bin/env bash
# ackwait-remote.sh: the tests whose scene waits 300 ms for every answer, repeated with -race at two commits on one machine, quiet and beside CPU load.
set -uo pipefail
proof=/work/tester-proof; mkdir -p $proof; export GOWORK=off CGO_ENABLED=1 DISPATCH_TEST_LAZY_TEMPLATES=1
declare -A root=([6e3a8637]=$RT_ROOT [565b5de3]=$RT_SECOND_ROOT)
T='^(TestAnEventWhoseSinglePublishWentUnansweredGoesAlone|TestAnOldServerGetsNoFastBatch|TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch|TestEventsHeldBehindAFailedSendGoAsOneBatchAtTheNextPass|TestEventsBehindABatchsLostFirstMessageGoAsOneBatchAtTheNextPass|TestALaneWindowKeepsItsOrderThroughAFailedSend)$'
for l in 6e3a8637 565b5de3; do [ "$(git -C ${root[$l]} rev-parse --short=8 HEAD)" = $l ] || { echo "wrong tree for $l"; exit 65; }
  (cd ${root[$l]}/packages/envoy && go test -race -c -ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1 -o /work/tmp/ackwait-$l.test ./internal/dispatch/outbox) || { echo "build of $l failed"; exit 1; }; done
echo "cpus $(nproc)"
run() { local f=$proof/$1-$2.log; (cd ${root[$1]}/packages/envoy/internal/dispatch/outbox && /work/tmp/ackwait-$1.test -test.run "$T" -test.count=$3 -test.v -test.timeout 900s > $f 2>&1); echo "ACKWAIT $1 $2 exit=$? pass=$(grep -cE '^--- PASS' $f) fail=$(grep -cE '^--- FAIL' $f)"; grep -E '^--- FAIL' $f | awk '{print $3}' | sort | uniq -c; grep -E '_test\.go:[0-9]+: ' $f | grep -vE 'cloned from|T\([0-9]+\)|batch: items|stopped batch' | sed -E 's/event [0-9]+/event N/; s/0x[0-9a-f]+/PTR/g' | cut -c1-260 | sort | uniq -c | sort -rn | head -8; }
for l in 565b5de3 6e3a8637; do run $l quiet 10; done
L=(); for _ in $(seq 1 $(( $(nproc) * 3 ))); do (while :; do :; done) & L+=($!); done
for l in 6e3a8637 565b5de3; do run $l loaded 10; done
kill "${L[@]}"; echo ACKWAIT DONE
