#!/usr/bin/env bash
# status.sh <8 digits>: a line for each part.
W=$(cat /legion/scratch/tmp/infra9586-tester-current); L=$W/lane/$1
for f in $L/parts/*.txt; do p=$(basename $f .txt); g=$L/logs/$p; [ -e $g.launch ] || { echo "$p not started"; continue; }
  echo "$p labels $(wc -l < $f) | passed $(grep -aoE '^//[^ ]+ +PASSED' $g.log 2>/dev/null | sort -u | wc -l) failed $(grep -aoE '^//[^ ]+ +(FAILED|TIMEOUT|NO STATUS)' $g.log 2>/dev/null | sort -u | wc -l) | $(tail -1 $g.launch | cut -c1-110)"; done
