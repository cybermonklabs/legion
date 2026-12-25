#!/usr/bin/env bash
# rules20-job2.sh: MmRules20's second scratch job for INFRA-9512 (scratch commits only): on a
# snapshot with INFRA-9901's FanoutIdentityRecord, vet, the writer row and the rows of rule 3, the
# controls of Q2 and rule 3 with their failing lines, then CR75 scaled, under its control, and record,
# and marks-v-mail (9) scaled under rule 3's control.
set -uo pipefail
cd "$(dirname "$0")"
e=packages/envoy
c=$e/internal/fanout/controls
lines() { grep -E '^(--- |    --- |ok |FAIL|panic)|_test\.go:[0-9]+'; }
run() { (cd "$e" && go test -tags natslive -p 1 -parallel 1 -count=1 -timeout "$1" -run "$2" "$3" 2>&1 | lines); }
control() {
  echo "== control $1"
  git apply "$c/$1.patch" && git diff --stat
  run "$2" "$3" "$4"
  git apply -R "$c/$1.patch" && git diff --stat
}
case_under() {
  echo "== $2 under $1"
  git apply "$c/$1.patch" && git diff --stat
  $e/internal/fanout/markcheck/remote-case.sh "$2" ${3:-} 2>&1 | lines
  git apply -R "$c/$1.patch" && git diff --stat
}
echo "== vet"
(cd "$e" && go vet -tags natslive ./internal/fanout/marks/ ./internal/fanout/scan/ ./internal/fanout/markcheck/ && go vet -tags natslive,markcheck_scaled ./internal/fanout/markcheck/) && echo vet-ok
echo "== rows"
run 300s '^(TestTheGatesLastStepWritesFanoutIdentityUnderTheMarksIdentity|TestTheReconcileChangeDecisionTable|TestAHeldSessionsStoredChangeAgreesWithItsIdentities|TestARefusedCreateOverADeposedLiveCopyRestoresItsPrior)$' ./internal/fanout/scan/
run 120s '^(TestTheReconcileDecisionTable|TestAForwardWriteAnswersTheEndItLands)$' ./internal/fanout/marks/
echo "== writer row, verbose, for its time"
(cd "$e" && go test -tags natslive -p 1 -parallel 1 -count=1 -timeout 300s -v -run '^TestTheGatesLastStepWritesFanoutIdentityUnderTheMarksIdentity$' ./internal/fanout/scan/ 2>&1 | grep -E -- '--- |partition 0|fanout-identity|reconcile|identit|error' | cut -c1-400 | head -120)
control mm-vmail-forward-end-unanswered 120s '^(TestTheReconcileDecisionTable|TestAForwardWriteAnswersTheEndItLands)$' ./internal/fanout/marks/
echo "== CR75 scaled"
$e/internal/fanout/markcheck/remote-case.sh Copy15CR75 scaled 2>&1 | lines
case_under mm-vcopy-cr75-change-by-other-record-only Copy15CR75 scaled
case_under mm-vmail-forward-end-unanswered Mail9 scaled
echo "== CR75 record"
$e/internal/fanout/markcheck/remote-case.sh Copy15CR75 2>&1 | lines
