#!/usr/bin/env bash
# bigwave.sh CASE SESSIONS ROUNDS [BASELINE]: the follower's load driver, with its machine's peak of memory beside it
set -uo pipefail
export GOMAXPROCS=8; d=/work/follower-evidence; mkdir -p $d; printf 'BIG_HEAD %s\n' "$(git rev-parse HEAD)"
( while sleep 10; do printf '%s %s\n' "$(date -u +%T)" "$(awk '/MemAvailable/{print $2}' /proc/meminfo)"; cat /sys/fs/cgroup/memory.current 2>/dev/null; done > $d/memory.txt ) & w=$!
bash scripts/e2e/login-dispatch-follower.sh --case "$1" --sessions "$2" --rounds "$3" --baseline "${4:-46d9861aafd4a40639ace02ec74444978f6b0b79}" --evidence-dir $d/$1 > $d/command.log 2>&1; rc=$?; kill $w
grep -aE '^(FOLLOWER |\{"binding"|--- (PASS|FAIL):|FAIL|PASS|panic:|login-dispatch-follower:|fatal error)' $d/command.log; tail -5 $d/command.log | cut -c1-600
printf 'BIG_PEAK_BYTES %s\n' "$(cat /sys/fs/cgroup/memory.peak 2>/dev/null)"; printf 'BIG_EXIT %d\n' "$rc"; exit "$rc"
