#!/usr/bin/env bash
# The count rows of c-edit-time at this head, each negative control alone, and the rows at the base ($RT_SECOND_ROOT).
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd) second=${RT_SECOND_ROOT:?} bad=0
here=$(mktemp -d); cp -r "$root/zz-t4/." "$here/"
A=./internal/dispatch/api/tests/documents D=./internal/dispatch/docs P=./internal/dispatch/api/tests/plain
one() { # <label> <pass|fail> <checkout> <package> <test>
  local out ran skipped got=pass rc
  out=$(mktemp)
  (cd "$3/packages/envoy" && EDIT_TIME_RUNS=${ROUTE:-} go test $([[ ! -x scripts/nats-server-stamp.sh ]] || scripts/nats-server-stamp.sh) -tags testhooks -count=1 -v -timeout 25m -run "^$5\$" "$4" </dev/null) >"$out" 2>&1; rc=$?
  ((rc == 0)) || got=fail
  if grep -qE '\[(build|setup) failed\]' "$out"; then got='BUILD-FAILED'; fi
  if grep -qE '^panic:|test timed out' "$out"; then got="$got-by-panic"; fi
  ran=$(grep -c "^=== RUN   $5" "$out"); skipped=$(grep -c -- '--- SKIP' "$out")
  [[ $got == "$2" && $ran != 0 && $skipped == 0 ]] && verdict=AS-WANTED || { verdict=NOT-AS-WANTED; bad=1; }
  echo "RESULT $1 | $5 | want $2, got $got (ran $ran, skipped $skipped) | $verdict"
  grep -E '^\s*--- (PASS|FAIL|SKIP)|REWRITES|stored state|holds [0-9]+ bytes' "$out" | cut -c1-260 | awk 'NR<=24'
  [[ $got == pass ]] || grep -vE '^(=== |\s*--- |	(GET|POST|PUT|DELETE|PATCH) )' "$out" | grep -E '_test\.go:[0-9]+|\.go:[0-9]+:[0-9]+|panic|FAIL|want' | cut -c1-420 | awk 'NR<=22'
  rm -f "$out"
}
reset() { git -C "$1" checkout -q -- packages && git -C "$1" clean -fdq -- packages; }
R1=TestAnEditDecodesAndRendersBeforeItsLock R2=TestAnEditTakesOnlyTheRowsWrittenSinceItsLoad R3=TestAnEditOnAReplacedHistory
R4=TestOneCellCostsTheSameInALongTable R5W=TestFiftyRewritesByWordsKeepTheHistorySmall R5P=TestFiftyRewritesByParagraphsKeepTheHistorySmall
R6=TestPagesKeepTheirTextAfterFiftyRewrites R7D=TestAnEditPastTheDecodeCapRebuildsTheDocument R7H=TestAnEditPastTheDecodeCapAnswersOverHTTP R9=TestAnEditAsksASilentOwnerOnce
reset "$root"
echo "HEAD $(git -C "$root" rev-parse HEAD) of $(git -C "$root" rev-parse HEAD^), BASE $(git -C "$second" rev-parse HEAD)"
for t in $R1 $R2 $R3 $R4 $R9; do one head pass "$root" $A $t; done
for t in $R5W $R5P $R6 $R7D; do one head pass "$root" $D $t; done
one head pass "$root" $P $R7H
cp -r "$here/route/packages" "$root/"; ROUTE=1 one 'head, the edits route' pass "$root" $A TestFiftyRewritesThroughTheRoute; reset "$root"
control() { # <patch> then pairs of <package> <test>
  local patch=$1; shift
  git -C "$root" apply "$here/controls/$patch.patch" || { echo "RESULT $patch | does not apply"; bad=1; return; }
  while (($#)); do one "control $patch" fail "$root" "$1" "$2"; shift 2; done
  [[ $patch == 8-* ]] || reset "$root"
}
control 1-load-again-under-the-lock $A $R1 $A $R2
control 2-decode-twice-before-the-lock $A $R1
control 3-render-whole-after-another-write $A $R2
control 4-whole-table-in-one-step $A $R4
control 5-marks-after-the-text $D $R5W $D $R5P
control 6-no-merge-at-compaction $D $R5W $D $R5P
control 7-no-refusal-at-the-cap $D $R7D $P $R7H
control 9-ask-a-silent-owner-twice $A $R9
# The page test may stay green under control 8: the 6,000 trials judge that row. The control runs one set of them.
control 8-new-text-takes-the-comment-before-it $D $R6
if [[ ${TRIALS:-yes} == yes ]]; then
sed 's/^for set in first edges second; do$/for set in first; do/' "$root/packages/envoy/scripts/comment-trials.sh" >"$root/packages/envoy/scripts/one-set.sh"
grep -c '^for set in first; do$' "$root/packages/envoy/scripts/one-set.sh"
mkdir -p /work/out/control-8
OUT=/work/out/control-8 bash "$root/packages/envoy/scripts/one-set.sh" >/work/out/control-8.log 2>&1; rc=$?
echo "RESULT control 8 | the trials of the set first | want exit 1, got $rc"; ((rc == 1)) || bad=1
grep -vE '^  (worse|better) ' /work/out/control-8.log | tail -40 | cut -c1-300
fi
reset "$root"; reset "$second"
git -C "$second" apply "$here/base-counters.patch" || { echo 'RESULT base | the counters do not apply'; bad=1; }
one 'base+counters' fail "$second" $A $R1
one 'base+counters' either "$second" $A $R2
one 'base+counters' fail "$second" $A $R4
cp -r "$here/base-growth/packages" "$second/"
for t in $R5W $R5P; do one base fail "$second" $D $t; done
one base pass "$second" $D $R7D
one base pass "$second" $P $R7H
cp -r "$here/base-pages/packages" "$second/"
one base pass "$second" $D $R6
echo "CONTROLS done, bad=$bad (row 2 at the base prints NOT-AS-WANTED by design: the check names no result for it)"
exit 0
