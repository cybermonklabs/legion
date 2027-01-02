#!/bin/bash
# usage: mark.sh <HH:MM> <seen file> <names>: returns at the first new marker, error or red in the runs' logs
cd "$(dirname "$0")"; end=$(date -u -d "$1" +%s); seen=$2; shift 2; touch $seen
while [ $(date -u +%s) -lt $end ]; do
  new=$(for n in "$@"; do [ -f rt-one-$n.log ] && tr -d '\026' < rt-one-$n.log | grep -aE '^(ENVOY|DAEMON)-(BUILT|OK)$|^[a-zA-Z_0-9/.-]+\.go:[0-9]+:[0-9]+: |^vet: |^# github|^ERROR: |^FAIL: |the test command exited|^Executed [0-9]+ out of' | sort -u | sed "s/^/$n /"; grep -E " $n exit" one.sum | tail -1; done | grep -vxFf $seen | head -20)
  [ -n "$new" ] && { echo "$new" >> $seen; echo "$new" | cut -c1-260; date -u +%T; exit; }
  sleep 4
done; echo "none until $1"
