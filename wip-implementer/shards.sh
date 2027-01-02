#!/bin/bash
# usage: shards.sh <HH:MM> <name>: waits for the end of one run, then prints the results of its tests without the targets that have no database
cd "$(dirname "$0")"; end=$(date -u -d "$1" +%s); n=$2
while [ $(date -u +%s) -lt $end ] && ! tr -d '\026' < <(cat rt-one-$n.log 2>/dev/null) | grep -qaE 'the test command exited'; do sleep 4; done
tr -d '\026' < rt-one-$n.log | grep -aE '^//\S+ +.*(PASSED|FAILED|TIMEOUT)|the test command exited' | grep -v no_database | tr -s ' ' | cut -c1-200
tr -d '\026' < rt-one-$n.log | grep -aE '^\s*--- (PASS|FAIL)|^\s+\S+_test\.go:[0-9]+:|^\s+testwait' | grep -v 'connection refused' | grep -v '(0.00s)' | cut -c1-420 | sort | uniq -c | head -30; date -u +%T
