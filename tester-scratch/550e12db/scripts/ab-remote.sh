#!/usr/bin/env bash
# ab-remote.sh <new> <old> <pairs alone> <pairs in the group>: c-burst's pod test at two commits in turn on one machine, alone and then in the outbox group right after its database template is built, with probes for stalls.
set -uo pipefail
N=$1 O=$2 A=$3 B=$4 F=${RT_ROOT:?} P=/work/tester-proof; mkdir -p $P /work/tmp/old /work/tmp/bin
[ "$(git -C $F rev-parse HEAD)" = "$N" ] || exit 65
git -C $F archive $O | tar x -C /work/tmp/old || exit 66
export GOWORK=off CGO_ENABLED=1 DISPATCH_TEST_LAZY_TEMPLATES=1 GOMEMLIMIT=10GiB; unset ENVOY_TEST_BINARIES DISPATCH_CURRENT_COMMIT
D=packages/envoy; K=internal/dispatch/outbox; L=-ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1
for x in new:$F old:/work/tmp/old; do s=$SECONDS; (cd ${x#*:}/$D && go test -race -c $L -o /work/tmp/bin/${x%%:*} ./$K) || exit 67; echo "built ${x%%:*} secs=$((SECONDS-s))"; done
U=$DISPATCH_TEST_DATABASE_URL; psql "$U" -Atc 'select version()' | cut -c1-60
R=$(python3 -c "import json;p=json.load(open('$RT_INPUTS/plan45.json'))['positive'];print('|'.join(next(x for x in p if x['label']=='pos-outbox-order')['roots']))")
( printf "select to_char(clock_timestamp(),'HH24:MI:SS.MS'), pid, coalesce(wait_event_type,'-'), coalesce(wait_event,'-'), round(extract(epoch from clock_timestamp()-query_start)*1000) ms, application_name, left(regexp_replace(query,'\\\\s+',' ','g'),90) from pg_stat_activity where state='active' and pid<>pg_backend_pid() and backend_type='client backend' and clock_timestamp()-query_start>'150 ms' \\\\watch 0.1\n" | psql "$U" -AtX > $P/pg-slow.txt 2>&1 ) & S1=$!
python3 - $P/jitter.txt <<'PY' & S2=$!
import os,sys,time,threading
o=open(sys.argv[1],'w',buffering=1); st=lambda t:time.strftime('%H:%M:%S',time.gmtime(t))+'.%03d'%(t%1*1000)
def sleep():
    while True:
        a=time.time(); time.sleep(.01); d=time.time()-a
        if d>.1: print(st(a),'sleep',round(d*1000),file=o)
def sync():
    f=os.open('/work/tmp/probe',os.O_CREAT|os.O_WRONLY)
    while True:
        a=time.time(); os.pwrite(f,os.urandom(4096),0); os.fsync(f); d=time.time()-a
        if d>.1: print(st(a),'fsync',round(d*1000),file=o)
        time.sleep(.05)
threading.Thread(target=sleep,daemon=True).start(); sync()
PY
T='TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond'
cpu() { cat /sys/fs/cgroup/cpu.stat 2>/dev/null | awk '/^nr_throttled|^throttled_usec/{printf "%s ",$2}'; }
one() { # name kind pattern index
  local d=$F; [ $1 = old ] && d=/work/tmp/old; local f=$P/$2-$4-$1.txt a b; a=$(date -u +%T.%3N); b=$(cpu)
  (cd $d/$D/$K && /work/tmp/bin/$1 -test.count=1 -test.v -test.timeout 900s -test.run "^($3)\$" > $f 2>&1); local c=$?
  echo "$2 $4 $1 exit=$c at=$a $(grep -oE 'T\(1\)=.*T\(200\)-T\(50\)=[^ ]+' $f | tail -1) load=$(cut -d' ' -f1 /proc/loadavg) throttled(n,usec)=[$b-> $(cpu)] failed=$(grep -cE '^--- FAIL' $f)"; }
echo "== alone"; for i in $(seq 1 $A); do if [ $((i%2)) = 1 ]; then o="new old"; else o="old new"; fi; for x in $o; do one $x alone "$T" $i; done; done
echo "== group, template built anew each time"
for i in $(seq 1 $B); do if [ $((i%2)) = 1 ]; then o="new old"; else o="old new"; fi; for x in $o; do
  for d in $(psql "$U" -AtXc "select datname from pg_database where datname like 'dispatch_shared%'"); do psql "$U" -qXc "alter database \"$d\" is_template false" -c "drop database \"$d\" with (force)" 2>&1 | head -2; done
  one $x group "$R" $i; done; done
kill $S1 $S2 2>/dev/null; echo "== jitter $(wc -l < $P/jitter.txt)"; sort -k3 -n -r $P/jitter.txt | head -12; echo "== slow statements $(grep -c '|' $P/pg-slow.txt)"; grep '|' $P/pg-slow.txt | awk -F'|' '{k=$3" "$4; if($5>m[k])m[k]=$5; n[k]++} END{for(k in n)print n[k],m[k]"ms",k}' | sort -rn | head -12
echo "AB DONE"
