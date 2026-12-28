#!/usr/bin/env bash
# disk-remote.sh <head> <rounds>: c-burst's pod test at one commit, NATS's files on the disk and in memory in turn, first with the disk as it is and then under a disk load made here. Same binary, same database.
set -uo pipefail
H=$1 N=$2 F=${RT_ROOT:?} P=/work/tester-proof; mkdir -p $P /work/tmp/bin /work/tmp/ondisk /dev/shm/inmem
[ "$(git -C $F rev-parse HEAD)" = "$H" ] || exit 65
export GOWORK=off CGO_ENABLED=1 DISPATCH_TEST_LAZY_TEMPLATES=1 GOMEMLIMIT=10GiB; unset ENVOY_TEST_BINARIES DISPATCH_CURRENT_COMMIT
D=$F/packages/envoy; K=internal/dispatch/outbox
s=$SECONDS; (cd $D && go test -race -c -ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1 -o /work/tmp/bin/t ./$K) || exit 67; echo "built secs=$((SECONDS-s))"
df -T /work/tmp/ondisk /dev/shm/inmem | tail -2
python3 - $P/jitter.txt <<'PY' & S=$!
import os,sys,time,threading
o=open(sys.argv[1],'w',buffering=1); st=lambda t:time.strftime('%H:%M:%S',time.gmtime(t))+'.%03d'%(t%1*1000)
def sync(kind,path):
    f=os.open(path,os.O_CREAT|os.O_WRONLY)
    while True:
        a=time.time(); os.pwrite(f,os.urandom(4096),0); os.fsync(f); d=time.time()-a
        if d>.02: print(st(a),kind,round(d*1000),file=o)
        time.sleep(.02)
def sleep():
    while True:
        a=time.time(); time.sleep(.01); d=time.time()-a
        if d>.05: print(st(a),'sleep',round(d*1000),file=o)
threading.Thread(target=sleep,daemon=True).start(); threading.Thread(target=sync,args=('shm','/dev/shm/probe'),daemon=True).start(); sync('disk','/work/tmp/probe')
PY
T='TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond'
one() { local t=/work/tmp/ondisk; [ $2 = mem ] && t=/dev/shm/inmem; local f=$P/$1-$3-$2.txt a; a=$(date -u +%T.%3N)
  (cd $D/$K && TMPDIR=$t TEST_TMPDIR=$t /work/tmp/bin/t -test.count=1 -test.v -test.timeout 300s -test.run "^$T\$" > $f 2>&1); local c=$?
  echo "$1 $3 $2 exit=$c at=$a $(grep -oE 'T\(1\)=.*T\(200\)-T\(50\)=[^ ]+' $f | tail -1) dir=$(ls -d $t/* 2>/dev/null | wc -l)"; rm -rf ${t:?}/*; }
turns() { for i in $(seq 1 $2); do if [ $((i%2)) = 1 ]; then o="disk mem"; else o="mem disk"; fi; for x in $o; do one $1 $x $i; done; done; }
echo "== the disk as it is"; one warm disk 0; turns quiet $N
echo "== under a disk load"
L=(); for k in 1 2 3 4; do ( while :; do dd if=/dev/zero of=/work/tmp/load$k bs=1M count=256 conv=fsync 2>/dev/null; done ) & L+=($!); done; sleep 2; turns load $N
kill "${L[@]}" $S 2>/dev/null; pkill dd; rm -f /work/tmp/load?
echo "== probes over 100 ms: disk $(awk '$2=="disk"&&$3>100' $P/jitter.txt | wc -l) mem $(awk '$2=="shm"&&$3>100' $P/jitter.txt | wc -l) process $(awk '$2=="sleep"&&$3>100' $P/jitter.txt | wc -l)"; echo "DISK DONE"
