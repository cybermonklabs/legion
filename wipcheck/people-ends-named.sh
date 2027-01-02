#!/usr/bin/env bash
# people-ends-named.sh 'REGEX' PACKAGE...: the named tests of the packages, with what each failure says
set -uo pipefail; export GOMAXPROCS=10
run=$1; shift
go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -v -run "$run" "$@" 2>&1 | grep -E '^ *--- (FAIL|SKIP)|^--- PASS|^ok|^FAIL|^panic|Error:|Messages:|expected|actual|_test\.go:[0-9]+:|^#|^[a-z/]+[a-z_0-9]*\.go:[0-9]+:[0-9]+|^ +(want|got)' | grep -v 'storetest: ' | cut -c1-600; rc=${PIPESTATUS[0]}
printf 'ENDS_NAMED_EXIT %d\n' "$rc"; exit "$rc"
