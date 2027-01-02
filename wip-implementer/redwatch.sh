#!/bin/bash
# usage: redwatch.sh <HH:MM> <seen file> <names...>: returns at the first failed test in a running log that is not in <seen file>
cd "$(dirname "$0")"; end=$1 seen=$2; shift 2; touch $seen
while [[ $(date -u +%H:%M) < $end ]]; do
  for n in "$@"; do tr -d '\026' < rt-one-$n.log 2>/dev/null | grep -aoE '^(FAIL|TIMEOUT|FLAKY|NO STATUS): //[^ ]+|^ERROR: .{0,200}' | sed "s/^/$n /"; done | sort -u | grep -vxFf $seen > $seen.new
  if [ -s $seen.new ]; then cat $seen.new; cat $seen.new >> $seen; date -u +%T; exit; fi; sleep 10
done; echo "no red until $end"
