#!/usr/bin/env bash
# usage: launch23.sh   events from GitHub and the locks test (ev23), then the events control (ct23); waits for memory with builtins alone
D=/legion/scratch/tmp/fd-tester7; cd $D; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
p=//packages/envoy/cmd/dispatch:zz_tester_
[ -p w/tick ] || mkfifo w/tick; exec 9<>w/tick
free() { local k v; while read -r k v _; do [ "$k" = MemAvailable: ] && { REPLY_KB=$v; return; }; done < /proc/meminfo; REPLY_KB=0; }
placed() { local l; [ -f "$D/$1.out" ] || return 1; while IFS= read -r l; do [[ $l == *'placed the Job'* ]] && return 0; done < "$D/$1.out"; return 1; }
start() {
  local n=$1 c=$2; shift 2
  for try in 1 2 3 4 5 6; do
    while free; [ "${REPLY_KB:-0}" -lt 2000000 ]; do read -r -t 15 -u 9; done
    bash t/run.sh "$c" "$n" legion-envoy-v106.0.1 "$@" > "$n.sum" & local pid=$!
    while kill -0 $pid 2>/dev/null && ! placed "$n"; do read -r -t 5 -u 9; done
    placed "$n" && { echo "$n placed"; return; }
    wait $pid; echo "try $try of $n did not reach the cluster"; read -r -t 30 -u 9
  done
}
placed ev23 || start ev23 649623f6c702c0b3a061ce1b148c41ee03fa08de ${p}{events,locks}_test
placed ct23 || start ct23 20a36c7783dd3c46c3edca20c9d6b8f67c87345c ${p}events_test
wait
for n in ev23 ct23; do tail -1 $n.out; done
