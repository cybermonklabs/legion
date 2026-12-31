#!/usr/bin/env bash
set -uo pipefail
say() { printf 'probe: %s\n' "$*"; }
say "nproc $(nproc)"
say "cpus allowed $(awk '/^Cpus_allowed_list/ {print $2}' /proc/self/status)"
for file in /sys/fs/cgroup/cpu.max /sys/fs/cgroup/cpu.weight /sys/fs/cgroup/memory.max; do
  say "$file $(cat "$file" 2> /dev/null || echo none)"
done
cgroup=$(awk -F: '$1 == "0" {print $3}' /proc/self/cgroup 2> /dev/null)
say "cgroup ${cgroup:-none}; mounts $(awk '$3 == "cgroup2" || $3 == "cgroup" {print $2 ":" $3}' /proc/self/mounts | tr '\n' ' ')"
path=/sys/fs/cgroup${cgroup%/}
while :; do
  say "$path cpu.max $(cat "$path/cpu.max" 2> /dev/null || echo none), memory.max $(cat "$path/memory.max" 2> /dev/null || echo none)"
  [[ $path == /sys/fs/cgroup || $path != /sys/fs/cgroup/* ]] && break
  path=${path%/*}
done
say "cpu $(awk -F': ' '/^model name/ {print $2; exit}' /proc/cpuinfo) x $(grep -c '^processor' /proc/cpuinfo)"
say "memory $(awk '/^MemTotal/ {print $2 " kB"}' /proc/meminfo), load $(cat /proc/loadavg)"
say "GOMAXPROCS variable ${GOMAXPROCS:-unset}"
chain='' pid=$$
while [[ $pid =~ ^[1-9][0-9]*$ ]] && [[ -r /proc/$pid/stat ]]; do
  stat=$(< "/proc/$pid/stat")
  chain+="$pid:$(< "/proc/$pid/comm") "
  read -ra fields <<< "${stat##*)}"
  pid=${fields[1]:-}
  [[ $pid == 0 ]] && break
done
say "process chain $chain"
started=$EPOCHREALTIME
for ((i = 0; i < 1000000; i++)); do :; done
say "a million shell loop turns took $(awk -v a="$started" -v b="$EPOCHREALTIME" 'BEGIN {printf "%.3f", b - a}') s"
say "shared memory $(df -h /dev/shm 2> /dev/null | awk 'NR == 2 {print $2}')"
exit 0
