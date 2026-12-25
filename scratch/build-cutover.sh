#!/usr/bin/env bash
# Build Lean modules of this workspace's copy under the box's CPU and memory quota.
# Usage: scratch/build.sh <log-name> <module>...
set -u
ws=$(cd "$(dirname "$0")/.." && pwd)
log="$ws/scratch/$1.log"
shift
cd "$ws/scratch/cutover/packages/daemon/internal/core/lean"
export PATH="$HOME/.elan/bin:$PATH" LEAN_NUM_THREADS=3
start=$(date -u +%FT%TZ)
if ! systemd-run --user --scope -q -p MemoryMax=24G -p MemorySwapMax=0 -p CPUQuota=300% \
    env PATH="$PATH" LEAN_NUM_THREADS=3 lake build "$@" >"$log" 2>&1; then
  status=$?
  if [ "$status" -ne 1 ] && ! [ -s "$log" ]; then
    nice -n 10 lake build "$@" >"$log" 2>&1
    status=$?
  fi
else
  status=0
fi
echo "start=$start end=$(date -u +%FT%TZ) exit=$status log=$log"
grep -E "^error|error:|sorry|warning: declaration uses" "$log" | head -60
tail -5 "$log"
