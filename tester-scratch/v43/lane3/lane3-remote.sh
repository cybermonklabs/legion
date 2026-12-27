#!/usr/bin/env bash
# lane3-remote.sh: one commit of 50 and of 200 events in one lane, sent one at a time over a round trip of 10 ms, on main (the second ref), aced53b6 and the head (the ref), in turns on one machine:
# 3 rounds quiet, 3 beside three busy loops for each CPU, 8 beside writers that flush to the disk the NATS store is on; then the medians.
set -uo pipefail
proof=/work/tester-proof; mkdir -p $proof; export GOWORK=off CGO_ENABLED=1 DISPATCH_TEST_LAZY_TEMPLATES=1
OLD=aced53b6c783dffd516572d49191c9d500d350f6
git -C $RT_ROOT worktree add -q --detach /work/tmp/old $OLD || { echo "aced53b6 is not in the history"; exit 65; }
declare -A root=([main]=$RT_SECOND_ROOT [aced53b6]=/work/tmp/old [head]=$RT_ROOT)
for l in main aced53b6 head; do d=${root[$l]}/packages/envoy; o=$d/internal/dispatch/outbox; k=head; [ $l = main ] && k=main
  printf '{"Replace":{"%s/zz_tester_lane_test.go":"%s","%s/zz_tester_window_test.go":"%s"}}' $o $RT_INPUTS/zz_tester_lane_test.go.txt $o $RT_INPUTS/${k}_test.go.txt > /work/tmp/lane-$l.json
  (cd $d && go test -c -overlay=/work/tmp/lane-$l.json -ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1 -o /work/tmp/lane-$l.test ./internal/dispatch/outbox) || { echo "build of $l failed"; exit 1; }
  echo "built $l at $(git -C ${root[$l]} rev-parse --short=8 HEAD)"; done
tot() { sed -n 's/^some .*total=//p' "$1" 2>/dev/null; }
one() { local f=$proof/$1-$2-r$3.log m c M C; M=$(tot /proc/pressure/io); C=$(tot /sys/fs/cgroup/io.pressure); (cd ${root[$2]}/packages/envoy/internal/dispatch/outbox && /work/tmp/lane-$2.test -test.run '^TestTesterLaneOneAtATime$' -test.v -test.timeout 600s > $f 2>&1); local e=$?; m=$(tot /proc/pressure/io); c=$(tot /sys/fs/cgroup/io.pressure)
  echo "RUN $1 $2 round=$3 exit=$e disk_wait_machine_ms=$(( (${m:-0}-${M:-0})/1000 )) disk_wait_container_ms=$(( (${c:-0}-${C:-0})/1000 ))"; grep -oE 'LANE events=.*' $f | sed "s/^LANE/LANE $1 $2 round=$3/"; [ $e = 0 ] || grep -E '_test\.go:[0-9]+: |panic' $f | grep -v cloned | head -3 | cut -c1-300; }
rounds() { local k=$1 r l; local o=(main aced53b6 head); for r in $(seq 1 $2); do for l in "${o[@]}"; do one $k $l $r; done; o=("${o[@]:1}" "${o[0]}"); done; }
echo "cpus $(nproc) tmp ${TMPDIR:-/tmp} on $(df --output=source,target ${TMPDIR:-/tmp} | tail -1)"; sleep 10
{ rounds quiet 3
L=(); for _ in $(seq 1 $(( $(nproc) * 3 ))); do (while :; do :; done) & L+=($!); done; rounds cpu 3; kill "${L[@]}"; wait "${L[@]}" 2>/dev/null
W=${TMPDIR:-/tmp}/zz-disk; mkdir -p $W; L=(); for i in 1 2 3 4 5 6; do (while :; do dd if=/dev/zero of=$W/big$i bs=1M count=512 conv=fdatasync 2>/dev/null; for _ in $(seq 1 200); do dd if=/dev/zero of=$W/small$i bs=4k count=1 conv=fsync 2>/dev/null; done; done) & L+=($!); done; sleep 15; rounds disk 8; kill "${L[@]}"; wait "${L[@]}" 2>/dev/null; rm -rf $W; } 2>&1 | grep --line-buffered -E 'RUN|LANE|_test\.go|panic' | tee $proof/lane.txt
python3 - $proof/lane.txt <<'PY'
import re,statistics as st,sys,collections
d=collections.defaultdict(lambda: collections.defaultdict(list))
for l in open(sys.argv[1]):
    m=re.match(r'LANE (\w+) (\w+) round=\d+ events=(\d+) (.*)',l)
    if m:
        for k,v in re.findall(r'(\w+)=([\d.]+)',m[4]): d[(m[1],int(m[3]),m[2])][k].append(float(v))
for k in sorted(d):
    v=d[k]; print(f"MEDIAN {k[0]} events={k[1]} {k[2]}: T {st.median(v['T_ms']):.0f} ms ({min(v['T_ms']):.0f} to {max(v['T_ms']):.0f}), per event {st.median(v['per_event_ms']):.1f}, answers {st.median(v['answers_ms']):.0f}, between {st.median(v['between_ms']):.0f}, slowest answer {max(v['slowest_answer_ms']):.0f}, slowest gap {max(v['slowest_gap_ms']):.0f}, outstanding {max(v['outstanding']):.0f}, n={len(v['T_ms'])}")
PY
echo LANE3 DONE
