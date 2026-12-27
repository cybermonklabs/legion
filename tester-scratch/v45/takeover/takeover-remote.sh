#!/usr/bin/env bash
# takeover-remote.sh: times a standby's take of the publisher hold at two commits on one machine, in turns, quiet and then beside CPU load.
set -uo pipefail
proof=/work/tester-proof; mkdir -p $proof; export GOWORK=off CGO_ENABLED=1 DISPATCH_TEST_LAZY_TEMPLATES=1
declare -A root=([6e3a8637]=$RT_ROOT [565b5de3]=$RT_SECOND_ROOT)
for l in 6e3a8637 565b5de3; do [ "$(git -C ${root[$l]} rev-parse --short=8 HEAD)" = $l ] || { echo "wrong tree for $l"; exit 65; }
  p=${root[$l]}/packages/envoy/internal/dispatch/outbox; cp "$RT_INPUTS/takeover_test.go.txt" $p/zz_tester_takeover_test.go
  (cd ${root[$l]}/packages/envoy && go test -c -ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1 -o /work/tmp/takeover-$l.test ./internal/dispatch/outbox) || { echo "build of $l failed"; exit 1; }; done
echo "cpus $(nproc)"; run() { (cd ${root[$1]}/packages/envoy/internal/dispatch/outbox && TAKEOVER_ROUNDS=$3 TAKEOVER_LABEL="$1 $2" /work/tmp/takeover-$1.test -test.run '^TestTakeOverTimes$' -test.v -test.timeout 600s > $proof/$1-$2-$SECONDS.log 2>&1; c=$?; grep -h TAKEOVER $proof/$1-$2-*.log | tail -2; [ $c = 0 ] || { echo "$1 $2 exit $c"; grep -hE 'zz_tester|panic|gave up' $proof/$1-$2-*.log | grep -v 'cloned from' | tail -5 | cut -c1-300; exit 1; }) || exit 1; }
for l in 565b5de3 6e3a8637 6e3a8637 565b5de3 565b5de3 6e3a8637; do run $l quiet 80; done
L=(); for _ in $(seq 1 $(( $(nproc) * 3 ))); do (while :; do :; done) & L+=($!); done
for l in 6e3a8637 565b5de3 565b5de3 6e3a8637; do run $l loaded 80; done
kill "${L[@]}"; echo TAKEOVER DONE
