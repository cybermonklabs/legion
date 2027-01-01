#!/usr/bin/env bash
# people-s5-hang.sh RUN SECONDS: runs the named proxy tests in a binary of their own, and, where they still run after SECONDS, has it print its goroutines
set -uo pipefail; export GOMAXPROCS=12; run=$1; after=${2:-60}
cd packages/envoy/internal/cipher/proxy || exit 1
go test -tags testhooks -c -o /tmp/s5hang.test . || exit 1
/tmp/s5hang.test -test.run "$run" -test.v -test.timeout 10m >/tmp/s5hang.log 2>&1 & pid=$!
for ((i = 0; i < after; i++)); do kill -0 $pid 2>/dev/null || break; sleep 1; done
kill -0 $pid 2>/dev/null && { echo "S5_HANG after $after s"; kill -QUIT $pid; }
wait $pid; echo "S5_HANG_EXIT $?"
grep -E '^\s*--- |_test.go:[0-9]+:|^(ok|FAIL|PASS)' /tmp/s5hang.log | cut -c1-500 | head -60
awk 'BEGIN{RS="";ORS="\n\n"} /^goroutine/ && /cipher\/proxy/' /tmp/s5hang.log | grep -vE '^\s+/.*(net/http|runtime|internal/poll|testing)/' | cut -c1-190 | head -420
