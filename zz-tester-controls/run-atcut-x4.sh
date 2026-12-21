#!/usr/bin/env bash
set -uo pipefail
root=$(git rev-parse --show-toplevel)
out=/work/repair-proof; mkdir -p "$out"
printf 'REPAIR_PARENT=%s\n' "$(git rev-parse HEAD^)"
git apply zz-tester-controls/atcut-lateral-reads-more-x4.patch || { echo PATCH_FAILED; exit 3; }
rc=0; (cd "$root/packages/envoy" && GOWORK=off go test -count=1 -v -timeout 25m -run '^TestNoListingTextAtACutReadsMoreThanMains$' ./internal/dispatch/api) > "$out/atcut-reads-more-x4.log" 2>&1 || rc=$?
echo "CASE atcut-reads-more-x4 exit=$rc"
grep -E 'issue_list_as_of_plan_test\.go:[0-9]+: .*(shared blocks|answered [0-9]+ rows|counts its rows)' "$out/atcut-reads-more-x4.log" | sed 's/^ *//' | cut -c1-240
grep -E '^--- (PASS|FAIL)' "$out/atcut-reads-more-x4.log"
exit 0
