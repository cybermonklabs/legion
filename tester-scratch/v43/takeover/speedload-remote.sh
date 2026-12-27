#!/usr/bin/env bash
# speedload-remote.sh: c-burst's pod case at a window of 1, at two commits in turns on one machine, beside three busy loops for each CPU, six times each; then the medians.
set -uo pipefail
proof=/work/tester-proof; mkdir -p $proof; export GOWORK=off CGO_ENABLED=1 DISPATCH_TEST_LAZY_TEMPLATES=1
A=$(git -C $RT_SECOND_ROOT rev-parse --short=8 HEAD); B=$(git -C $RT_ROOT rev-parse --short=8 HEAD); declare -A root=([$A]=$RT_SECOND_ROOT [$B]=$RT_ROOT); T='^TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond$'
for l in $A $B; do d=${root[$l]}/packages/envoy; f=$d/internal/dispatch/outbox/lane_window_fixture_test.go; [ "$(grep -c 'LaneWindow = 200$' $f)" = 1 ] || { echo "no single window of 200 at $l"; exit 65; }
  sed 's/LaneWindow = 200$/LaneWindow = 1/' $f > /work/tmp/fixture-$l.go; printf '{"Replace":{"%s":"%s"}}' $f /work/tmp/fixture-$l.go > /work/tmp/w1-$l.json
  for w in 1; do o=(); [ $w = 1 ] && o=(-overlay=/work/tmp/w1-$l.json); (cd $d && go test -c "${o[@]}" -ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1 -o /work/tmp/speed-$l-$w.test ./internal/dispatch/outbox) || { echo "build of $l at $w failed"; exit 1; }; done; done
echo "cpus $(nproc) commits $A $B"; sleep 10
one() { local f=$proof/$1-w$2-r$3.log; (cd ${root[$1]}/packages/envoy/internal/dispatch/outbox && /work/tmp/speed-$1-$2.test -test.run "$T" -test.v -test.timeout 300s > $f 2>&1); echo "SPEED $1 window=$2 round=$3 load=$(cut -d' ' -f1 /proc/loadavg) cpu_pressure=$(head -1 /proc/pressure/cpu 2>/dev/null | cut -d' ' -f2) $(grep -oE 'T\(1\)=[^ ]+ T\(50\)=[^ ]+ T\(200\)=[^ ]+' $f | tail -1)"; }
L=(); for _ in $(seq 1 $(( $(nproc) * 3 ))); do (while :; do :; done) & L+=($!); done
for r in 1 2 3 4 5 6; do if [ $((r%2)) = 1 ]; then o="$A $B"; else o="$B $A"; fi; for w in 1; do for l in $o; do one $l $w $r; done; done; done | tee $proof/speed.txt
python3 - $proof/speed.txt <<'PY'
import re,statistics as st,sys,collections
u={'ms':1,'s':1000,'µs':.001}; d=collections.defaultdict(list)
for l in open(sys.argv[1]):
    m=re.match(r'SPEED (\w+) window=(\d+)',l)
    for k,v,x in re.findall(r'T\((\d+)\)=([\d.]+)(ms|s|µs)',l): d[(m[2],int(k),m[1])].append(float(v)*u[x])
for k in sorted(d): v=sorted(d[k]); print(f'MEDIAN window={k[0]} events={k[1]} {k[2]}: {st.median(v):.0f} ms, {v[0]:.0f} to {v[-1]:.0f}, n={len(v)}')
PY
kill "${L[@]}"; echo SPEED DONE
