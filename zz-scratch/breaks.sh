#!/usr/bin/env bash
# breaks.sh: runs the refs tests the last change touched on the tree as it stands, then once under
# each patch of zz-scratch/breaks. Run from the repository root in a scratch Job.
set -u
root=$PWD
cd packages/envoy || exit 1
MARKS='TestEveryCountedWriteLeavesItsMark|TestTriggerInventoryFromIssueStatement'
DELAY='TestTheMarkLoopCountsAFreshMarkOnceItHasWaited|TestTwoMarksInsideTheMarkDelayMakeOneCount|TestAPassWaitsOnlyForTheFirstIssueItLeaves'
RESTORE='TestEveryRestoreScriptMarksEveryIssue|TestEveryRestoreScriptRunsOnASchemaWithoutTheMark|TestTheCorpusCopyEndsByMarkingEveryIssue'
READS='TestADepartedDefinitionIsNotRescannedByTheCurrentWorker|TestTwoDefinitionsKeepTheirOwnRowsAndMarks|TestALateLowerMarkIDIsCounted|TestRegisterDuringDistribution|TestEachStopOnTheWayToTheIssueMarksKeepsTheMark'

run() {
  local name=$1 tests=$2 out
  out=$(go test -count=1 -v -run "^($tests)\$" ./internal/dispatch/refs/ 2>&1)
  echo "BREAK-RUN $name exit $?"
  if [ "$name" = whole ] || [ "$name" = slow-steps ]; then
    grep -E '^ *--- |^(ok|FAIL|PASS)' <<<"$out"
  else
    grep -E '^ *--- (FAIL|SKIP)|^--- PASS|^(ok|FAIL)' <<<"$out"
    grep -E '^ +backlink_[a-z_]+_test\.go:[0-9]+: ' <<<"$out" | grep -v 'storetest: ' | cut -c1-260 | sort -u | sed -n 1,14p
  fi
  grep -E 'panic:|build failed|\[setup failed\]' <<<"$out"
}

echo "gofmt -l: [$(gofmt -l internal/dispatch/refs infra/aws)]"
go vet ./internal/dispatch/refs/; echo "go vet refs exit $?"
run whole "$MARKS|$DELAY|$RESTORE|$READS|TestSweep"
for patch in "$root"/zz-scratch/breaks/*.patch; do
  name=$(basename "$patch" .patch)
  case $name in
    m*) tests=$MARKS ;;
    w* | slow-steps) tests=$DELAY ;;
    s1*) tests=TestSweep ;;
    r*) tests=$RESTORE ;;
    t1*) continue ;;
    c-*) tests=$READS ;;
  esac
  (cd "$root" && git apply "$patch") || { echo "BREAK-RUN $name did not apply"; continue; }
  # The breaks of a bounded read run the five calls of the head, to compare the kept one with the rest.
  [[ $name != c-* ]] || { cp internal/dispatch/refs/backlink_collection_test.go /tmp/kept_collection && cp "$root/zz-scratch/head_collection_test.go.txt" internal/dispatch/refs/backlink_collection_test.go; }
  run "$name" "$tests"
  [[ $name != c-* ]] || cp /tmp/kept_collection internal/dispatch/refs/backlink_collection_test.go
  (cd "$root" && git apply -R "$patch") || { echo "$name did not revert"; exit 1; }
done
exit 0
