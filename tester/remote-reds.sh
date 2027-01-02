set -uo pipefail
export DISPATCH_TEST_LAZY_TEMPLATES=1
git fetch --quiet --filter=blob:none --unshallow origin 2>/dev/null || git fetch --quiet --filter=blob:none origin
head=$(git rev-parse HEAD)
git cat-file -e "$BASE^{commit}" || git fetch --quiet --filter=blob:none origin "$BASE"
for c in $BASE $head; do
  git checkout --quiet $c || exit 3
  mkdir -p /work/tmp/reds
  (cd packages/envoy && go test -c -tags testhooks -o /work/tmp/reds/closes.$c ./internal/dispatch/api/tests/closes && go test -c -tags testhooks -o /work/tmp/reds/dispatch.$c ./cmd/dispatch) || { echo "RED-SET none: $c did not compile"; exit 1; }
done
one() { c=$1 name=$2 dir=$3 pattern=$4 count=$5; git checkout --quiet $c; (cd packages/envoy/$dir && /work/tmp/reds/$name.$c -test.v -test.timeout 20m -test.count $count -test.run "$pattern") > /tmp/red.log 2>&1; rc=$?
  echo "RED-SET $name at $(git rev-parse --short=10 HEAD) count=$count exit=$rc pass=$(grep -cE '^--- PASS' /tmp/red.log) fail=$(grep -cE '^--- FAIL' /tmp/red.log) skip=$(grep -cE '^--- SKIP' /tmp/red.log)"
  grep -E '^\s*--- FAIL|repository reads while|want a refusal|no tests to run' /tmp/red.log | cut -c1-240 | sort | uniq -c | head -20; }
for round in 1 2; do for c in $BASE $head; do
  one $c closes internal/dispatch/api/tests/closes '^TestACloseReadsTheJobOfACheckThatAnEditChanged$' 2
  one $c dispatch cmd/dispatch '^TestASecondDispatchDoesNotReadRepositoryBranchesWhileTheFirstHoldsTheLease$' 12
done; done
echo "RED-SETS END"
