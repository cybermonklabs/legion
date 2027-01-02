#!/bin/bash
# neg_runs.sh: command 1 of the check on each control commit
set -uo pipefail
cd "$LEGION_WORKSPACE"
while read -r w c; do
  ( "$LEGION_REMOTE_TEST" --ref "$c" --owner infra --project infra --bazel //packages/envoy/internal/dispatch/api/tests/dependencies:dependency_unrelated_trees_test --test-arg '-test.run=^(TestNoWriteWaitsForTheOldDependencyLock|TestACreateUnderAParentCommitsWhileAReparentInAnotherTreeIsHeldInItsRecompute|TestAMarkedRecomputeRefusesAStatusOrEventWriterBeforeCopyingItsFields|TestAMarkedRecomputeStoresNoRowOfATreeItDoesNotHold)$' > "$TMPDIR/new/neg-$w.txt" 2>&1 </dev/null
    echo "$w $c exit $? $(grep -oE 'full log: \S+' "$TMPDIR/new/neg-$w.txt" | cut -d' ' -f3 | tail -1)" ) &
done < "$TMPDIR/new/neg_commits.txt"
wait
for w in key trees rows; do f=$(grep -oE 'full log: \S+' "$TMPDIR/new/neg-$w.txt" | cut -d' ' -f3 | tail -1); echo "== $w"; grep -aoE -- '--- (FAIL|PASS): Test.*' "$f" | sort -u | cut -c1-180; done
