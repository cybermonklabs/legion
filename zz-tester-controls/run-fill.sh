#!/usr/bin/env bash
# Tester throwaway: the release pass issue-last-event-fill's test at the head, then with the pass's
# Run emptied (no fill, no receipt) and with its fill removed (receipt only); each control must fail it.
set -uo pipefail
mkdir -p /work/out
t='^TestAStepOnServerAnswersChangedAfterAnIssueTheReleasePassFilled$'
run() {
  (cd packages/envoy && GOWORK=off go test -count=1 -v -timeout 15m -run "$t" ./cmd/dispatch) >/work/out/fill-$1.log 2>&1
  echo "FILL_$1_RC=$?"
  grep -E -- '--- (PASS|FAIL|SKIP)|^(ok|FAIL)\s|_test\.go:[0-9]+: |^panic' /work/out/fill-$1.log | head -8 | cut -c1-300
}
run head
for v in noop nofill; do
  git apply zz-tester-controls/fill-$v.patch && echo "CONTROL fill-$v applied" || { echo "CONTROL fill-$v DOES NOT APPLY"; continue; }
  run $v
  git apply -R zz-tester-controls/fill-$v.patch
done
exit 0
