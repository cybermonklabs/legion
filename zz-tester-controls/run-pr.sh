#!/usr/bin/env bash
set -uo pipefail
mkdir -p /work/out
cp zz-tester-controls/zz_tester_projroute_test.go packages/envoy/internal/dispatch/api/
t() { (cd packages/envoy && GOWORK=off go test -count=1 -v -timeout 20m -run '^TestZZTesterProjectRouteAnswersAMissingProject$' ./internal/dispatch/api) >/work/out/$1.log 2>&1; echo "RC $1=$?"; grep -E 'PROBE|--- (PASS|FAIL)|_test\.go:[0-9]+: GET|^(ok|FAIL)\s|cannot|undefined' /work/out/$1.log | cut -c1-300 | head -12; }
t pr-head
git apply zz-tester-controls/projroute-check.patch && echo "CONTROL projroute-check applied" && t pr-ctl
exit 0
