#!/bin/bash
# sum.sh <output file of a run>: what its tests answered
f=$1; log=$(grep -oE 'full log: \S+' "$f" | tail -1 | cut -d' ' -f3); [ -n "$log" ] || log=$(grep -oE 'following the log into \S+' "$f" | tail -1 | awk '{print $NF}')
echo "== $(basename "$f") $log"
grep -aE '^(FAIL|TIMEOUT|FAILED TO BUILD|FLAKY): ?//|^//.*(PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)' "$log" | sed 's/(see.*//' | sort -u | cut -c1-170 | head -${2:-60}
grep -aoE -- '--- FAIL.*' "$log" | sort -u | cut -c1-200 | head -40
grep -aE '^Executed|^ERROR|exit status|BUILD FAILED|refused' "$log" | tail -5 | cut -c1-250
