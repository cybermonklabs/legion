#!/usr/bin/env bash
# watch-red.sh <8 digits>: ends when a label not seen before is red, also while its part still runs, a part ended otherwise than 0, 70 or 143, or every part of the order has ended.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane/$1; S=$L/seen-red; touch $S
while :; do N=$( { grep -haoE '^(FAIL|TIMEOUT): //[^ ]+' $L/logs/*.log 2>/dev/null; for f in $L/logs/*.launch; do e=$(tail -1 $f | grep -oE '^exit [0-9]+' | grep -vE ' (0|70|143)$'); [ -n "$e" ] && echo "ended $(basename $f .launch) $e"; done; } | sort -u | grep -vxFf $S)
  [ -n "$N" ] && { date -u +%T; echo "$N"; echo "$N" >> $S; exit 0; }
  n=0; for p in $(cat $L/order); do tail -1 $L/logs/$p.launch 2>/dev/null | grep -qE '^exit [0-9]+' && ! tail -1 $L/logs/$p.launch | grep -qE '^exit (70|143)' && n=$((n+1)); done
  [ $n -ge $(wc -l < $L/order) ] && { date -u +%T; echo "ALL $n PARTS ENDED"; exit 0; }; sleep 6; done
