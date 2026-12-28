#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

expect 'a refusal counts when the copy of clean served' "$(arm_of refused null true)" refuse
expect 'a refusal is undecided when the copy of clean did not serve' "$(arm_of refused null false)" undecided
expect 'a served boot that kept every stop converts' "$(arm_of served true '')" convert
expect 'a served boot that lost a stop is the loss' "$(arm_of served false '')" loss
expect 'a served boot with no stop judged is undecided' "$(arm_of served null '')" undecided
expect 'a served boot kept at boot and under retry converts' "$(served_arm true true)" convert
expect 'a served boot that lost a stop under retry is the loss' "$(served_arm true false)" loss
expect 'a loss stays a loss beside an undecided check' "$(served_arm false null)" loss
expect 'an undecided check beside kept ones is undecided' "$(served_arm true null)" undecided
expect 'a third check that fails makes the loss' "$(served_arm true true false)" loss
for e in refuse convert loss; do
  for a in refuse convert loss; do
    want=false
    [ "$e" != "$a" ] || want=true
    expect "expecting $e, observing $a" "$(judge_expected_arm "$e" "$a" true)" "$want"
  done
  expect "expecting $e, an undecided arm decides nothing" "$(judge_expected_arm "$e" undecided true)" null
  expect "expecting $e, an exit naming nothing fails once clean served" \
    "$(judge_expected_arm "$e" exited-before-any-schema-change-naming-nothing true)" false
  expect "expecting $e, an exit naming nothing decides nothing when clean did not serve" \
    "$(judge_expected_arm "$e" exited-before-any-schema-change-naming-nothing false)" null
done

expect 'never-serves holds on a refusal when the uncontested copy served' "$(judge_never_serves true no)" true
expect 'never-serves decides nothing when the uncontested copy did not serve' "$(judge_never_serves false no)" null
expect 'never-serves fails on a served boot' "$(judge_never_serves true served)" false
expect 'exits-non-zero holds on a non-zero exit when the uncontested copy served' "$(judge_exits_non_zero true 1)" true
expect 'exits-non-zero decides nothing when the uncontested copy did not serve' "$(judge_exits_non_zero false 1)" null
expect 'exits-non-zero fails on a daemon still running' "$(judge_exits_non_zero true running)" false
expect 'exits-non-zero fails on exit 0' "$(judge_exits_non_zero true 0)" false
expect 'OTHER leader row unchanged holds' "$(judge_leader_unchanged '[{"project":"OTHER","epoch":2}]' '[{"project":"OTHER","epoch":2}]')" true
expect 'OTHER leader row with a new epoch fails' "$(judge_leader_unchanged '[{"project":"OTHER","epoch":2}]' '[{"project":"OTHER","epoch":3}]')" false
expect 'no single OTHER leader row before decides nothing' "$(judge_leader_unchanged '[]' '[]')" null
expect 'other-serves holds when OTHER answers /healthz' \
  "$(healthz() { printf '{"status":"ok"}\n'; }; checks_of other_serves_check shared_other "$scratch/hz")" '[["other-serves",true]]'
expect 'other-serves fails when OTHER does not answer /healthz' \
  "$(healthz() { return 1; }; checks_of other_serves_check shared_other "$scratch/hz")" '[["other-serves",false]]'

judges_wrong
