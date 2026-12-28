#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

work=$scratch/work
mkdir -p "$work"
: >"$work/calibration.jsonl"
: >"$checks_file"
expect 'with no stop window used, the window reads as an observation' \
  "$( (unset window; window_basis) >/dev/null 2>&1 && jq -r 'select(.key == "window") | .value' "$case_work/observed.jsonl")" 'no stop window was used: no judged store served'
expect 'a stop window with no launch measured decides nothing' "$( (window=30; window_basis) >/dev/null 2>&1 && jq -c '[.check, .holds]' "$checks_file")" '["window-measured",null]'
expect 'expected-arm fails when the observed arm is not the expectation' \
  "$(repair_expects=loss; checks_of judged_store_checks s convert served)" '[["expected-arm s",false]]'
expect 'expected-arm holds when the observed arm is the expectation' \
  "$(repair_expects=loss; checks_of judged_store_checks s loss served)" '[["expected-arm s",true]]'
expect 'expected-arm decides nothing on an undecided arm' \
  "$(repair_expects=convert; checks_of judged_store_checks s undecided served)" '[["expected-arm s",null]]'
mkdir -p "$work"
jq -n '{serves: true, log: "clean.log"}' >"$work/uncontested.json"
expect 'the refuse arm records an exit that names nothing as no refusal, with the store kept' \
  "$(bo_state=exited bo_exit=1 bo_versions_before='[1]' bo_versions_after='[1]' bo_fp_before="$fp" bo_fp_after="$fp"
    checks_of refuse_arm_checks s exited-before-any-schema-change-naming-nothing '' true)" \
  '[["boot-refused s",false],["refusal-names-stop s",false],["schema-unchanged s",true],["stop-record-kept s",true],["repair-serves-uncontested s",true]]'
expect 'the refuse arm records a named refusal' \
  "$(bo_state=exited bo_exit=1 bo_versions_before='[1]' bo_versions_after='[1]' bo_fp_before="$fp" bo_fp_after="$fp"
    checks_of refuse_arm_checks s refused "$stop_line" true | jq -c 'map(.[1])')" '[true,true,true,true,true]'

judges_wrong
