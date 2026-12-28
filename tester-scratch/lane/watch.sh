#!/usr/bin/env bash
# watch.sh <8 digits>: ends when a label not seen before is red, a part not seen before has ended, or a start is refused.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane/$1; S=$L/seen; touch $S
while :; do N=$( { grep -haoE '^//[^ ]+ +(FAILED|TIMEOUT|NO STATUS|INCOMPLETE)' $L/logs/*.log 2>/dev/null | tr -s ' '; for f in $L/logs/*.launch; do e=$(tail -1 $f | grep -oE '^exit [0-9]+' | grep -vE ' (70|143)$'); [ -n "$e" ] && echo "ended $(basename $f .launch) $e"; done; } | sort -u | grep -vxFf $S)
  [ -n "$N" ] && { echo "$(date -u +%T)"; echo "$N"; echo "$N" >> $S; exit 0; }; sleep 5; done
