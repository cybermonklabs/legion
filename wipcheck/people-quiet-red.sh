#!/usr/bin/env bash
# people-quiet-red.sh PACKAGE TEST...: the named tests once, without -race, with each line of a failure
set -uo pipefail
p=$1; shift; IFS='|'; go -C packages/envoy test -tags testhooks -count=1 -v -timeout 10m -run "^($*)\$" "$p" 2>&1 | grep -E '^ *--- |^ok|^FAIL|^panic|_test\.go:|Error|expected|actual|Messages|undefined|cannot' | cut -c1-600; printf 'QUIET_RED_EXIT %d\n' "${PIPESTATUS[0]}"
