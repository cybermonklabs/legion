#!/usr/bin/env bash
# usage: read.sh <log name>   the verdicts, the findings and the longest requests of a run
f=/legion/scratch/tmp/fd-tester7/$1.log
tr -d '\026' < $f > /legion/scratch/tmp/fd-tester7/w/$1.txt; f=/legion/scratch/tmp/fd-tester7/w/$1.txt
grep -aE '^//.*(PASSED|FAILED|TIMEOUT)|^ *--- (FAIL|PASS)' $f | awk '!s[$0]++' | cut -c1-170
echo "-- longest requests (s):"; grep -aoE 'longest [0-9.]+(ms|s)\b' $f | sed 's/longest //' | awk '/ms$/{sub("ms","");print $0/1000;next}{sub("s","");print}' | sort -n | tail -2 | tr '\n' ' '; echo; echo "-- refused or over the bound: $(grep -acE 'REFUSED|over 3s' $f)"
