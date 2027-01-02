set -uo pipefail
export DISPATCH_TEST_LAZY_TEMPLATES=1
git fetch --quiet --filter=blob:none --unshallow origin 2>/dev/null || git fetch --quiet --filter=blob:none origin
head=$(git rev-parse HEAD)
git cat-file -e "$BASE^{commit}" || git fetch --quiet --filter=blob:none origin "$BASE"
mkdir -p /work/tmp/reds
for c in $BASE $head; do
  git checkout --quiet $c || exit 3
  (cd packages/envoy && go test -c -tags testhooks -o /work/tmp/reds/dispatch.$c ./cmd/dispatch) || { echo "RED-SET none: $c did not compile"; exit 1; }
done
name=TestASecondDispatchDoesNotReadRepositoryBranchesWhileTheFirstHoldsTheLease
burn() { pids=(); for i in $(seq 1 $1); do (while :; do :; done) >/dev/null 2>&1 & pids+=($!); done; }
one() { c=$1 burners=$2 count=$3 out=/work/tmp/reds/out.$4; mkdir -p $out; git checkout --quiet $c
  burn $burners
  (cd packages/envoy/cmd/dispatch && TEST_UNDECLARED_OUTPUTS_DIR=$out timeout 900 /work/tmp/reds/dispatch.$c -test.v -test.timeout 14m -test.count $count -test.run "^$name\$") > $out/log 2>&1; rc=$?
  kill "${pids[@]}" 2>/dev/null; wait "${pids[@]}" 2>/dev/null
  echo "RED-SET lease at $(git rev-parse --short=10 HEAD) burners=$burners count=$count exit=$rc pass=$(grep -cE '^--- PASS' $out/log) fail=$(grep -cE '^--- FAIL' $out/log) skip=$(grep -cE '^--- SKIP' $out/log) slowest=$(grep -oE '^--- (PASS|FAIL).*\([0-9.]+s\)' $out/log | grep -oE '[0-9.]+s' | sort -n | tail -1)"
  grep -E '_test.go:[0-9]+: ' $out/log | grep -vE 'zero repository reads|output kept' | cut -c1-240 | sort | uniq -c | head -8
  for f in $(ls $out/dispatch-output-* 2>/dev/null | head -4); do echo "RED-OUT $(basename $f | tail -c 16)"; grep -aE 'lease|repositor|branch|reconcile|project|server closed|terminat|reset by peer|deadline|WARN|ERROR' $f | cut -c1-300 | head -40; done; }
n=0
for round in 1 2 3; do for burners in 24 60; do for c in $BASE $head; do n=$((n+1)); one $c $burners 12 $n; done; done; done
echo "RED-SETS END"
