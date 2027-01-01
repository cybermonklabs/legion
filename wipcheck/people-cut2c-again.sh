#!/usr/bin/env bash
# people-cut2c-again.sh TIMES FAULT...: each fault TIMES times, one after the other
set -uo pipefail; n=$1; shift
for i in $(seq "$n"); do bash wipcheck/people-sets-faults.sh "$@" >/tmp/again.log 2>&1; echo "ROUND $i EXIT $?"; grep -aE '^(PASS|FAIL|UNKNOWN|WHY)' /tmp/again.log | cut -c1-330; done
