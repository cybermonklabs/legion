#!/usr/bin/env bash
# Runs each W2-E4 mutant: apply, test, revert.
set -u
D=$(cd "$(dirname "$0")" && pwd)
cd "$(git rev-parse --show-toplevel)"
summary=()
run_mutant() {
  local id=$1 pkg=$2 test=$3 tags=$4 out
  out=$(mktemp)
  echo "=== $id"
  if ! git apply "$D/$id.patch"; then summary+=("$id PATCH-FAILED"); return; fi
  ( cd packages/envoy && go test ${tags:+-tags $tags} -count=1 -run "$test" "$pkg" ) > "$out" 2>&1; local rc=$?
  tail -25 "$out"
  local v
  if [ $rc -eq 0 ]; then v=SURVIVED; elif grep -q -- '--- FAIL' "$out"; then v=CAUGHT; else v=BUILD-OR-RUN-FAILED; fi
  echo "$id $v"; summary+=("$id $v")
  git apply -R "$D/$id.patch"
}
run_mutant 'S01-rule-only-after-first-activation' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S02-cover-of-any-activation' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S03-cold-list-ends-at-held-contexts' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S04-statuses-only-covers' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S05-cover-after-ten-page-cut' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S06-eleventh-page' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S07-rule-time-from-first-activation' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S08-status-apply-time-as-source' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S09-no-margin' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S10-heads-held-at-activation' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S11-full-run-reads-no-row-heads-only' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S12-statuses-only-skips-gapped-head' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S13-full-run-reads-whole-head' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S14-merged-31-days-read' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S15-merge-group-heads-listed' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S16-full-run-skips-lane-gap-only-heads' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S17-equal-answer-ends-no-gap' './cmd/dispatch' '^TestTheBackfillStep$' ''
run_mutant 'S18-no-rule-at-merge-group-head' './cmd/dispatch' '^TestTheBackfillStep$' ''
echo '=== summary'
printf '%s\n' "${summary[@]}"
