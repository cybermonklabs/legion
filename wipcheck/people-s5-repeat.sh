#!/usr/bin/env bash
# people-s5-repeat.sh GROUPS: the whole proxy package, three times alone and then GROUPS times three side by side; each with its open tests where it hangs
set -uo pipefail; groups=$1; for i in 1 2 3; do bash wipcheck/people-s5-hang.sh . 150; done
cd packages/envoy/internal/cipher/proxy || exit 1
for ((i = 1; i <= groups; i++)); do for j in 1 2 3; do (GOMAXPROCS=4 /tmp/s5hang.test -test.timeout 200s >/tmp/q$i$j.log 2>&1; echo "S5_QUIET_EXIT $i$j $?") & done; wait; done
for q in /tmp/q??.log; do grep -A8 "running tests:" $q; grep -E "^\s*--- FAIL|^\s+\w+_test.go:[0-9]+: " $q | grep -v "measured alone\|run of this test" | cut -c1-300 | head -12; done
