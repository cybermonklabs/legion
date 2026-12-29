#!/usr/bin/env bash
# mem-remote.sh <head> <older head or -> <rounds alone> <rounds in the group> <control rounds>: c-burst's pod test with NATS's file store on a memory file system: the head (and the older one in turn), alone and in the outbox group right after its template is built, and the control, the lane's window set to 1.
set -uo pipefail
H=$1 O=$2 A=$3 B=$4 C=$5 F=${RT_ROOT:?} P=/work/tester-proof M=/dev/shm/nats; mkdir -p $P /work/tmp/bin $M /work/tmp/ov
[ "$(git -C $F rev-parse HEAD)" = "$H" ] || exit 65
export GOWORK=off CGO_ENABLED=1 DISPATCH_TEST_LAZY_TEMPLATES=1 GOMEMLIMIT=10GiB; unset ENVOY_TEST_BINARIES DISPATCH_CURRENT_COMMIT
D=packages/envoy; K=internal/dispatch/outbox; L=-ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1; X=$F/$D/$K/lane_window_fixture_test.go
[ "$(grep -c 'box.deps.LaneWindow = 200$' $X)" = 1 ] || exit 68; sed 's/box.deps.LaneWindow = 200$/box.deps.LaneWindow = 1/' $X > /work/tmp/ov/f.go; echo "{\"Replace\":{\"$X\":\"/work/tmp/ov/f.go\"}}" > /work/tmp/ov/o.json
build() { local s=$SECONDS; (cd $2/$D && go test -race -c $L ${3:-} -o /work/tmp/bin/$1 ./$K) || exit 67; echo "built $1 secs=$((SECONDS-s)) $(sha256sum /work/tmp/bin/$1 | cut -c1-12)"; }
build new $F; build ctl $F -overlay=/work/tmp/ov/o.json; if [ $O != - ]; then mkdir -p /work/tmp/old; git -C $F cat-file -e $O^{commit} 2>/dev/null || git -C $F fetch -q --depth 1 origin $O; git -C $F archive $O | tar x -C /work/tmp/old || exit 66; build old /work/tmp/old; fi
df -T $M | tail -1; U=$DISPATCH_TEST_DATABASE_URL
R=$(python3 -c "import json;p=json.load(open('$RT_INPUTS/plan45.json'))['positive'];print('|'.join(next(x for x in p if x['label']=='pos-outbox-order')['roots']))")
python3 - $P/jitter.txt <<'PY' & S=$!
import os,sys,time,threading
o=open(sys.argv[1],'w',buffering=1); st=lambda t:time.strftime('%H:%M:%S',time.gmtime(t))+'.%03d'%(t%1*1000)
def sync(kind,path):
    f=os.open(path,os.O_CREAT|os.O_WRONLY)
    while True:
        a=time.time(); os.pwrite(f,os.urandom(4096),0); os.fsync(f); d=time.time()-a
        if d>.1: print(st(a),kind,round(d*1000),file=o)
        time.sleep(.05)
def sleep():
    while True:
        a=time.time(); time.sleep(.01); d=time.time()-a
        if d>.1: print(st(a),'sleep',round(d*1000),file=o)
threading.Thread(target=sleep,daemon=True).start(); threading.Thread(target=sync,args=('shm','/dev/shm/probe'),daemon=True).start(); sync('fsync','/work/tmp/probe')
PY
: > $P/pg-slow.txt; T='TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond'
one() { local d=$F; [ $1 = old ] && d=/work/tmp/old; local f=$P/$2-$4-$1.txt a; a=$(date -u +%T.%3N)
  (cd $d/$D/$K && TMPDIR=$M TEST_TMPDIR=$M /work/tmp/bin/$1 -test.count=1 -test.v -test.timeout 900s -test.run "^($3)\$" > $f 2>&1); local c=$?
  echo "$2 $4 $1 exit=$c at=$a $(grep -oE 'T\(1\)=.*T\(200\)-T\(50\)=[^ ]+' $f | tail -1) pass=$(grep -cE '^--- PASS' $f) failed=$(grep -cE '^--- FAIL' $f)"; rm -rf ${M:?}/*; }
sides() { if [ $O = - ]; then echo new; elif [ $(($1%2)) = 1 ]; then echo new old; else echo old new; fi; }
echo "== alone"; for i in $(seq 1 $A); do for x in $(sides $i); do one $x alone "$T" $i; done; done
echo "== control, a window of 1"; for i in $(seq 1 $C); do one ctl control "$T" $i; done
echo "== group"; for i in $(seq 1 $B); do for x in $(sides $i); do
  for d in $(psql "$U" -AtXc "select datname from pg_database where datname like 'dispatch_shared%'"); do psql "$U" -qXc "alter database \"$d\" is_template false" -c "drop database \"$d\" with (force)" 2>&1 | head -2; done
  one $x group "$R" $i; done; done
kill $S 2>/dev/null; echo "== probes over 100 ms: disk $(grep -c fsync $P/jitter.txt) memory $(grep -c shm $P/jitter.txt) process $(grep -c sleep $P/jitter.txt)"; grep -hE '_test.go:[0-9]+: T\(200\)' $P/control-1-ctl.txt | cut -c1-160; echo "MEM DONE"
