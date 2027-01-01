#!/usr/bin/env bash
# people-eo-go.sh LABEL 'RUN' PACKAGE...: the named tests of each package, verbose, and each line that says something
set -uo pipefail
label=$1 run=$2; shift 2
go -C packages/envoy vet -tags testhooks "$@" 2>&1 | tail -20; echo "EO_${label}_VET_EXIT ${PIPESTATUS[0]}"
go -C packages/envoy test -tags testhooks -count="${COUNT:-1}" -timeout 15m -v -run "$run" "$@" 2>&1 | grep -aE '^(--- |ok|FAIL|panic|#)|^ +--- |_test\.go:[0-9]+:|Error:|expected|actual|Messages' | grep -av 'cloned from\|CONNECT' | cut -c1-420
rc=${PIPESTATUS[0]}; echo "EO_${label}_EXIT $rc"; exit "$rc"
