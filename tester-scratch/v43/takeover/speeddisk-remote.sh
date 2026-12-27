#!/usr/bin/env bash
# speeddisk-remote.sh: c-burst's pod case at a window of 1, at two commits in turns on one machine: 3 rounds quiet, 3 beside three busy loops for each CPU, 8 beside writers that flush to the test's own disk. Each line gives the seconds some task of the machine and of the container waited for the disk during the run; then the medians by load.
set -uo pipefail
proof=/work/tester-proof; mkdir -p $proof; export GOWORK=off CGO_ENABLED=1 DISPATCH_TEST_LAZY_TEMPLATES=1
A=$(git -C $RT_SECOND_ROOT rev-parse --short=8 HEAD); B=$(git -C $RT_ROOT rev-parse --short=8 HEAD); declare -A root=([$A]=$RT_SECOND_ROOT [$B]=$RT_ROOT); T='^TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond$'
for l in $A $B; do d=${root[$l]}/packages/envoy; f=$d/internal/dispatch/outbox/lane_window_fixture_test.go; [ "$(grep -c 'LaneWindow = 200$' $f)" = 1 ] || { echo "no single window of 200 at $l"; exit 65; }
  sed 's/LaneWindow = 200$/LaneWindow = 1/' $f > /work/tmp/fixture-$l.go; printf '{"Replace":{"%s":"%s"}}' $f /work/tmp/fixture-$l.go > /work/tmp/w1-$l.json
  for w in 1; do o=(); [ $w = 1 ] && o=(-overlay=/work/tmp/w1-$l.json); (cd $d && go test -c "${o[@]}" -ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1 -o /work/tmp/speed-$l-$w.test ./internal/dispatch/outbox) || { echo "build of $l at $w failed"; exit 1; }; done; done
echo "cpus $(nproc) commits $A $B"; sleep 10
tot() { sed -n 's/^some .*total=//p' "$1" 2>/dev/null || echo 0; }
one() { local f=$proof/$4-$1-r$3.log m c s=$SECONDS; m=$(tot /proc/pressure/io); c=$(tot /sys/fs/cgroup/io.pressure); (cd ${root[$1]}/packages/envoy/internal/dispatch/outbox && /work/tmp/speed-$1-$2.test -test.run "$T" -test.v -test.timeout 300s > $f 2>&1); echo "SPEED $4 $1 round=$3 secs=$((SECONDS-s)) disk_wait_machine=$(( ($(tot /proc/pressure/io)-${m:-0})/1000 ))ms disk_wait_container=$(( ($(tot /sys/fs/cgroup/io.pressure)-${c:-0})/1000 ))ms $(grep -oE 'T\(1\)=[^ ]+ T\(50\)=[^ ]+ T\(200\)=[^ ]+' $f | tail -1)"; }
rounds() { local k=$1 r o l; for r in $(seq 1 $2); do if [ $((r%2)) = 1 ]; then o="$A $B"; else o="$B $A"; fi; for l in $o; do one $l 1 $r $k; done; done; }
echo "tmp ${TMPDIR:-/tmp} on $(df --output=source,target ${TMPDIR:-/tmp} | tail -1)"
{ rounds quiet 3
L=(); for _ in $(seq 1 $(( $(nproc) * 3 ))); do (while :; do :; done) & L+=($!); done; rounds cpu 3; kill "${L[@]}"; wait "${L[@]}" 2>/dev/null
W=${TMPDIR:-/tmp}/zz-disk; mkdir -p $W; L=(); for i in 1 2 3 4 5 6; do (while :; do dd if=/dev/zero of=$W/big$i bs=1M count=512 conv=fdatasync 2>/dev/null; for k in $(seq 1 200); do dd if=/dev/zero of=$W/small$i bs=4k count=1 conv=fsync 2>/dev/null; done; done) & L+=($!); done; sleep 15; rounds disk 8; kill "${L[@]}"; wait "${L[@]}" 2>/dev/null; rm -rf $W; } 2>&1 | grep --line-buffered SPEED | tee $proof/speed.txt
python3 - $proof/speed.txt <<'PY'
import re,statistics as st,sys,collections
u={'ms':1,'s':1000,'µs':.001}; d=collections.defaultdict(list)
for l in open(sys.argv[1]):
    m=re.match(r'SPEED (\w+) (\w+) ',l)
    for k,v,x in re.findall(r'T\((\d+)\)=([\d.]+)(ms|s|µs)',l): d[(m[1],int(k),m[2])].append(float(v)*u[x])
for k in sorted(d): v=sorted(d[k]); print(f'MEDIAN {k[0]} events={k[1]} {k[2]}: {st.median(v):.0f} ms, {v[0]:.0f} to {v[-1]:.0f}, n={len(v)}')
PY
echo SPEED DONE
