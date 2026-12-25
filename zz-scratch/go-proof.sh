#!/usr/bin/env bash
set -uo pipefail
export LC_ALL=C
R=$PWD
export DISPATCH_TEST_DATABASE_URL=${LEGION_TEST_PG_DSN:?LEGION_TEST_PG_DSN required}
failed=0
run() {
  local name=$1; shift
  local status=0
  echo "=== GO-CHECK $name ==="
  (cd "$R/packages/envoy" && "$@") || status=$?
  echo "GO-CHECK $name exit=$status"
  [ "$status" = 0 ] || failed=1
}
run vet go vet ./internal/dispatch/refs/
run named go test -count=1 -timeout=5m -v -run '^(TestAPassWaitsOnlyForTheFirstIssueItLeaves|TestTheMarkLoopCountsAFreshMarkOnceItHasWaited|TestTwoMarksInsideTheMarkDelayMakeOneCount|TestEveryRestoreScriptMarksEveryIssue|TestEveryRestoreScriptRunsOnASchemaWithoutTheMark|TestTheCorpusCopyEndsByMarkingEveryIssue)$' ./internal/dispatch/refs
run issue-links-mixed go test -count=1 -timeout=3m -v -run '^TestEveryCountedWriteLeavesItsMark$/^issue_links$/^a_link_to_an_issue_beside_another$' ./internal/dispatch/refs
run relation-splits go test -count=1 -timeout=10m -v -run '^TestTheWorkerKeepsQOf(Artifacts|AskBlockRefs|AskBlocks|BlockRefs|CommentBlockRefs|CommentBlocks|DocumentBlocks|GraphNodes|GraphTuples|IssueLinks|Issues|MessageBlockRefs|MessageBlocks|Refs|OtherWrites)$' ./internal/dispatch/refs
run race go test -race -count=1 -timeout=5m -v -run '^(TestAPassWaitsOnlyForTheFirstIssueItLeaves|TestTheMarkLoopCountsAFreshMarkOnceItHasWaited)$' ./internal/dispatch/refs
echo "=== GO-CONTROLS ==="
controls_status=0
python3 "$R/zz-scratch/go-controls.py" || controls_status=$?
echo "GO-CONTROLS exit=$controls_status"
[ "$controls_status" = 0 ] || failed=1
echo "GO-DONE failed=$failed"
exit "$failed"
