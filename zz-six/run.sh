#!/usr/bin/env bash
set -uo pipefail
root=$(git rev-parse --show-toplevel); cd "$root"
out=/work/out/six; bin=$(mktemp -d); mkdir -p "$out"; bad=0
grep -m1 'model name' /proc/cpuinfo; echo "processors of the machine = $(nproc --all)"
api=./internal/dispatch/api/tests
build() { (cd packages/envoy && for p in graph issues; do CGO_ENABLED=1 go test -race -c -tags testhooks -o "$bin/$1-$p" "$api/$p" || exit 1; done) || { echo "BAD: $1 does not build"; exit 1; }; }
build ours
git apply -R zz-six/ours.patch || { echo "BAD: ours.patch does not come off"; exit 1; }
git diff --stat | tail -1
build main
git apply zz-six/ours.patch; cmp -s "$bin/ours-graph" "$bin/main-graph" && { echo "BAD: both trees build the same tests"; bad=1; }
graph='^(TestEveryReadAnswersTheSameWithAndWithoutABlocksOwnValues|TestEveryReadOfBlocksWithoutTheirOwnValuesAnswersTheSameOnARestoredCopy)$'
issues='^(TestThePicksSetStatementRunsThePlanForItsValuesOnEveryRun|TestTheNearCopyGateScoresWithThePlanForItsValuesOnEveryRun|TestTheIssueListContinuationRefusesInTheSpecsOrder|TestWithProvenSessionsOnlyAPersonOrTheControllerDefersLegionWork)$'
n=0
for tree in warm ours main main ours ours main; do
  n=$((n + 1)); use=$tree; [[ $tree != warm ]] || use=ours
  for p in graph issues; do
    (cd "packages/envoy/$api/$p" && "$bin/$use-$p" -test.v -test.timeout 20m -test.run "${!p}" </dev/null) >"$out/$n-$tree-$p.log" 2>&1; code=$?
    grep -aE '^--- (PASS|FAIL|SKIP)' "$out/$n-$tree-$p.log" | sed "s/^/SIX $n $tree /"
    ((code == 0)) || { echo "BAD: $n $tree $p exit=$code"; bad=1; tail -n 15 "$out/$n-$tree-$p.log" | cut -c1-300; }
  done
done
echo "SIX done, bad=$bad"; exit $bad
