#!/usr/bin/env bash
# people-memory-red.sh RUN PACKAGES...: the named tests, each row with its first failure
set -uo pipefail; export GOMAXPROCS=12; run=$1; shift
go -C packages/envoy test -tags testhooks -count=1 -timeout 20m -v -run "$run" "$@" >/tmp/memory.log 2>&1; rc=$?
grep -E '^\s*--- (PASS|FAIL|SKIP)|^(ok|FAIL|panic)|_test.go:[0-9]+:|^#|\.go:[0-9]+:[0-9]+:' /tmp/memory.log | cut -c1-420 | head -${LINES_MAX:-400}
echo "MEMORY_EXIT $rc"
