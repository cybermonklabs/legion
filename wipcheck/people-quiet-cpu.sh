#!/usr/bin/env bash
# people-quiet-cpu.sh TEST PARALLEL: one live test of the quiet migrations with the CPU time of each kind of process, the test binary's profile, and the time of each step of a row
set -uo pipefail
cd packages/envoy
go test -tags testhooks -c -o /tmp/cipherd.test ./cmd/cipherd || exit 1
cd cmd/cipherd
echo "QUIET_CPU cpus $(nproc) test $1 parallel $2"
( while :; do for s in /proc/[0-9]*/stat; do { read -r line < "$s"; } 2>/dev/null || continue; pid=${line%% *}; rest=${line##*) }; name=${line#*(}; name=${name%)*}; set -- $rest; echo "$pid $name $(( ${12} + ${13} ))"; done; sleep 1; done > /tmp/cpu.samples ) & sampler=$!
began=$(date +%s.%N)
/tmp/cipherd.test -test.run "^$1\$" -test.parallel="$2" -test.v -test.timeout 5m -test.cpuprofile=/tmp/cpu.out > /tmp/live.log 2>&1; rc=$?
echo "QUIET_CPU_SECONDS $(echo "$(date +%s.%N) - $began" | bc)"
kill $sampler
echo "-- CPU seconds by kind of process"; awk '{last[$1" "$2]=$3} END {for (k in last) {split(k,a," "); sum[a[2]]+=last[k]; n[a[2]]++} for (c in sum) printf "%8.1f s %4d %s\n", sum[c]/100, n[c], c}' /tmp/cpu.samples | sort -rn | head -12
echo "-- rows"; tr -d '\026' < /tmp/live.log | grep -E '^ *--- |sign-ins, ' | cut -c1-260
echo "-- the test binary, by function"; go tool pprof -top -cum -nodecount=45 /tmp/cipherd.test /tmp/cpu.out 2>/dev/null | head -52 | cut -c1-170
printf 'QUIET_CPU_EXIT %d\n' "$rc"; exit "$rc"
