#!/usr/bin/env bash
# usage: findings.sh <log name>   waits for the end of a run, then prints its verdicts and each line that can be a finding
cd /legion/scratch/tmp/fd-tester7; while ! grep -qaE "^$1 exit " $1.out 2>/dev/null; do sleep 5; done; grep -aE "^$1 exit " $1.out; bash t/read.sh $1
echo "-- missing names:"; grep -aoE 'relation \\*"[a-z_.]+\\*" does not exist|column \\*"[a-z_]+\\*"[a-z "\\]* does not exist' w/$1.txt | tr -d '\\' | sort | uniq -c
echo "-- SEED, holds, want, refused:"; awk '/^=== RUN|^=== NAME/{t=$3} /zz_tester_[a-z_]+_test.go:[0-9]+/{print t" | "$0}' w/$1.txt | grep -aE 'SEED|holds: |want |REFUSED|over 3s|waited for' | sed 's/TestZZTester//;s/zz_tester_//' | cut -c1-360 | awk '!s[$0]++' | head -20
