#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

expect 'a served repair that keeps the workflow stop holds' \
  "$(judge_workflow_restart '{"bootState":"served","suspended":{"judgeAtBoot":true}}' suspended)" true
expect 'a served repair that restarts the workflow stop fails' \
  "$(judge_workflow_restart '{"bootState":"served","stopped":{"judgeAtBoot":false}}' stopped)" false
expect 'a served repair not read while serving decides nothing' \
  "$(judge_workflow_restart '{"bootState":"served","stopped":{"judgeAtBoot":null}}' stopped)" null
expect 'a refusal before any schema change with the stop kept holds' \
  "$(judge_workflow_restart '{"bootState":"exited","bootExit":1,"schemaUnchanged":true,"uncontestedServes":true,"stopped":{"refusalLine":"refused: claim.retired.start_outlived PROOF-2","stopKept":true}}' stopped)" true
expect 'an exit that names no stop decides nothing' \
  "$(judge_workflow_restart '{"bootState":"exited","bootExit":1,"schemaUnchanged":true,"uncontestedServes":true,"stopped":{"refusalLine":null,"stopKept":true}}' stopped)" null
expect 'an exit after a schema change decides nothing' \
  "$(judge_workflow_restart '{"bootState":"exited","bootExit":1,"schemaUnchanged":false,"uncontestedServes":true,"stopped":{"refusalLine":"x","stopKept":true}}' stopped)" null
expect 'a repair never booted decides nothing' "$(judge_workflow_restart null stopped)" null

expect 'the stopped owner the boot restarted once is no kept stop, even with its stop record read as kept' "$(
  claim_row() { printf '%s\n' "$ran_newer"; }
  standins_for() { printf '[{"pid":1,"sessionId":"s1"}]\n'; }
  workflow_stop_source() { printf 'true\n'; }
  workflow_judged n db stopped "$marked" | jq .boot)" false
expect 'a stopped owner queued with no stop record at boot is no kept stop' "$(
  claim_row() { printf '%s\n' "$quiet"; }
  standins_for() { printf '[]\n'; }
  workflow_stop_source() { printf 'false\n'; }
  workflow_judged n db stopped "$marked" | jq .boot)" false
expect 'a stopped owner still retired with its mark at boot is a kept stop' "$(
  claim_row() { printf '%s\n' "$marked"; }
  standins_for() { printf '[]\n'; }
  workflow_stop_source() { printf 'true\n'; }
  workflow_judged n db stopped "$marked" | jq .boot)" true
fence_row='{"token":"t","state":"queued","generation":1,"session":"s1","locator":null,"retired_at_write_mark":null,"last_start_row":0,"stopped_start_row":1,"outbox_position":1}'
expect 'the stopped owner reads its stop record from the store: a plain queued row keeps no stop' "$(
  claim_row() { printf '%s\n' "$quiet"; }
  standins_for() { printf '[]\n'; }
  stop_forms_of() { printf '{"column":true,"operator":false}\n'; }
  sql() { case $2 in *to_regclass*) echo f ;; *jsonb_build_object*retired_at_write_mark*) echo "$quiet" ;; esac; }
  workflow_judged n db stopped "$marked" | jq -c '[.stopKept, .boot]')" '[false,false]'
expect 'the stopped owner reads its stop record from the store: a stop fence keeps the stop' "$(
  claim_row() { printf '%s\n' "$fence_row"; }
  standins_for() { printf '[]\n'; }
  stop_forms_of() { printf '{"column":true,"operator":false}\n'; }
  sql() { case $2 in *to_regclass*) echo f ;; *jsonb_build_object*retired_at_write_mark*) echo "$fence_row" ;; esac; }
  workflow_judged n db stopped "$marked" | jq -c '[.stopKept, .boot]')" '[true,true]'
expect 'the stopped owner on an image that serves convertedStopRow reads it through the operator read' "$(
  claim_row() { printf '%s\n' "$fence_row"; }
  standins_for() { printf '[]\n'; }
  stop_forms_of() { printf '{"column":true,"operator":true}\n'; }
  cli() { [ "$1:$2:$3" = n:claims:list ] && jq -cn --arg t "$(workflow_token stopped)" '{claims: [{token: $t, convertedStopRow: 1}]}'; }
  sql() { case $2 in *to_regclass*) echo f ;; *jsonb_build_object*retired_at_write_mark*) echo "$fence_row" ;; esac; }
  workflow_judged n db stopped "$marked" | jq -c '[.stopKept, .boot]')" '[true,true]'
expect 'the stopped owner whose operator read serves no convertedStopRow beside its fence keeps no stop' "$(
  claim_row() { printf '%s\n' "$fence_row"; }
  standins_for() { printf '[]\n'; }
  stop_forms_of() { printf '{"column":true,"operator":true}\n'; }
  cli() { [ "$1:$2:$3" = n:claims:list ] && jq -cn --arg t "$(workflow_token stopped)" '{claims: [{token: $t}]}'; }
  sql() { case $2 in *to_regclass*) echo f ;; *jsonb_build_object*retired_at_write_mark*) echo "$fence_row" ;; esac; }
  workflow_judged n db stopped "$marked" | jq -c '[.stopKept, .boot]')" '[false,false]'
expect 'a retry that left the stopped owner as it was sees no restart, though its stop record reads gone' \
  "$(judge_sees_restart accepted "$(
    claim_row() { printf '%s\n' "$marked"; }
    standins_for() { printf '[]\n'; }
    workflow_stop_source() { printf 'false\n'; }
    workflow_judged n db stopped "$marked")")" null
expect 'a retry that relaunched the stopped owner sees the restart' \
  "$(judge_sees_restart accepted "$(
    claim_row() { printf '%s\n' "$ran_newer"; }
    standins_for() { printf '[{"pid":1,"sessionId":"s1"}]\n'; }
    workflow_stop_source() { printf 'true\n'; }
    workflow_judged n db stopped "$marked")")" true
expect 'a refused retry sees no restart' \
  "$(judge_sees_restart refused "$(
    claim_row() { printf '%s\n' "$ran_newer"; }
    standins_for() { printf '[{"pid":1,"sessionId":"s1"}]\n'; }
    workflow_stop_source() { printf 'true\n'; }
    workflow_judged n db stopped "$marked")")" null

judges_wrong
