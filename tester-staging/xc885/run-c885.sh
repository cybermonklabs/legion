#!/usr/bin/env bash
set -uo pipefail
mkdir -p /work/out
t() { (cd packages/envoy && GOWORK=off go test -count=1 -v -timeout "$4" -run "$3" "$2") >/work/out/$1.log 2>&1; echo "RC $1=$?"; grep -E -- '^\s*--- (PASS|FAIL|SKIP)|^(ok|FAIL)\s|_test\.go:[0-9]+: ' /work/out/$1.log | grep -vE 'storetest:|cloned from' | cut -c1-300 | head -${5:-12}; }
t missing-head ./internal/dispatch/api '^TestAV2ProjectReadOfAMissingProjectAnswersProjectNotFound$' 20m
git apply zz-tester-controls/projroute-check.patch && echo "CONTROL projroute-check applied" && { t missing-ctl ./internal/dispatch/api '^TestAV2ProjectReadOfAMissingProjectAnswersProjectNotFound$' 20m; git apply -R zz-tester-controls/projroute-check.patch; }
echo "pg_dump: $(command -v pg_dump || echo missing); git depth: $(git rev-list --count HEAD 2>/dev/null)"
git fetch -q --unshallow origin 2>/dev/null || git fetch -q origin main 2>/dev/null || true
echo "after fetch, commits: $(git rev-list --count HEAD 2>/dev/null)"
t baseline ./internal/dispatch/store/cmd/baseline '^TestTheBaselineUpgradesADatabaseThePreBaselineSetMigrated$' 50m 30
exit 0
