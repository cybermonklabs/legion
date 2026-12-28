#!/usr/bin/env bash
# speed-remote.sh <new> <old> <rounds>: c-burst's pod test at two commits, each with the race detector and without, in turn on one machine, NATS's files in memory.
set -uo pipefail
H=$1 O=$2 N=$3 F=${RT_ROOT:?} P=/work/tester-proof M=/dev/shm/nats; mkdir -p $P /work/tmp/bin $M /work/tmp/old
[ "$(git -C $F rev-parse HEAD)" = "$H" ] || exit 65
git -C $F archive $O | tar x -C /work/tmp/old || exit 66
export GOWORK=off CGO_ENABLED=1 DISPATCH_TEST_LAZY_TEMPLATES=1 GOMEMLIMIT=10GiB; unset ENVOY_TEST_BINARIES DISPATCH_CURRENT_COMMIT
D=packages/envoy; K=internal/dispatch/outbox; L=-ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1
b() { local s=$SECONDS; (cd $2/$D && go test ${3:-} -c $L -o /work/tmp/bin/$1 ./$K) || exit 67; echo "built $1 secs=$((SECONDS-s)) $(sha256sum /work/tmp/bin/$1 | cut -c1-12)"; }
b new-race $F -race; b old-race /work/tmp/old -race; b new-plain $F; b old-plain /work/tmp/old
grep -m1 'model name' /proc/cpuinfo; nproc; T='TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond'
one() { local d=$F; [[ $1 = old* ]] && d=/work/tmp/old; local f=$P/$1-$2.txt; (cd $d/$D/$K && TMPDIR=$M TEST_TMPDIR=$M /work/tmp/bin/$1 -test.count=1 -test.v -test.timeout 300s -test.run "^$T\$" > $f 2>&1); local c=$?
  echo "$1 $2 exit=$c $(grep -oE 'T\(1\)=.*T\(200\)-T\(50\)=[^ ]+' $f | tail -1) load=$(cut -d' ' -f1 /proc/loadavg)"; rm -rf ${M:?}/*; }
echo "== warm, not counted"; for x in new-plain old-plain; do one $x 0; done
A=(new-race old-race new-plain old-plain); echo "== rounds"; for i in $(seq 1 $N); do for k in 0 1 2 3; do one ${A[$(((k+i)%4))]} $i; done; done
echo "SPEED DONE"
