#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

sql() { return 1; }
expect 'a failed read of the source decides nothing' "$(source_kept db t operator)" null
expect 'a failed read of the stop decides nothing' "$(stop_kept db t)" null
source_store() {
  sql() {
    case $2 in
      *information_schema.columns*) echo "$store_column" ;;
      *jsonb_build_object*retired_at_write_mark*) echo "$store_stop_row" ;;
      *suspended_by*) echo "$store_by" ;;
      *to_regclass*) echo "$store_holds_table" ;;
      *"->>'class' = '"[a-z]*) if [[ $2 == *consumed_at* ]]; then echo "$store_class_rows"; else echo "$((store_class_rows + store_consumed_rows))"; fi ;;
      *"->>'class' = ''"*) if [[ $2 == *consumed_at* ]]; then echo "$store_any_rows"; else echo "$((store_any_rows + store_consumed_rows))"; fi ;;
      *consumed_at*) echo "$store_open_rows" ;;
      *count*) echo "$store_any_rows" ;;
    esac
  }
}
source_store
store_column=t store_by=operator store_holds_table=f store_class_rows=0 store_any_rows=0 store_open_rows=0 store_consumed_rows=0
expect 'a source still read as operator is kept' "$(source_kept db t operator)" true
store_by=daemon
expect 'a source rewritten to daemon is gone' "$(source_kept db t operator)" false
store_column=f store_by='' store_holds_table=t store_class_rows=1 store_any_rows=1
expect 'a dropped column with a hold of the same class keeps the stop' "$(source_kept db t controller)" true
store_class_rows=0
expect 'a dropped column with a hold of another class decides nothing' "$(source_kept db t controller)" null
store_any_rows=0 store_holds_table=f
expect 'an operator stop with no column and no hold is gone' "$(source_kept db t operator)" false
store_holds_table=t store_consumed_rows=1
expect 'a dropped column with only a consumed hold of the same class keeps no stop' "$(source_kept db t operator)" false
store_holds_table=f store_consumed_rows=0
store_stop_row='{"state":"retired","retired":true,"retired_at_write_mark":7}'
expect 'a retired claim with its mark keeps the stop' "$(stop_kept db t)" true
store_stop_row='{"state":"queued","retired":true,"retired_at_write_mark":7}'
expect 'a queued claim that reads retired = true with a mark keeps no stop' "$(stop_kept db t)" false
store_stop_row='{"state":"queued","retired":null,"retired_at_write_mark":null,"last_start_row":0,"stopped_start_row":1,"outbox_position":1}'
expect 'a stop fence the conversion carried keeps the stop' "$(stop_kept db t)" true
store_stop_row='{"state":"queued","retired":null,"retired_at_write_mark":null,"last_start_row":0,"stopped_start_row":0,"outbox_position":1}'
expect 'a converted claim whose fence row is missing keeps no stop' "$(stop_kept db t)" false
store_stop_row='{"state":"queued","retired":null,"retired_at_write_mark":null,"last_start_row":0,"outbox_position":1}'
expect 'a store with no fence column keeps no stop on a plain queued claim' "$(stop_kept db t)" false
store_stop_row='{"state":"queued","retired":null,"retired_at_write_mark":null,"last_start_row":2,"stopped_start_row":1,"outbox_position":2}'
expect 'a fence a start was handed past keeps no stop' "$(stop_kept db t)" false
store_stop_row='{"state":"queued","retired":null,"retired_at_write_mark":null,"last_start_row":0,"stopped_start_row":5,"outbox_position":4}'
expect 'a fence above the outbox ids handed out keeps no stop' "$(stop_kept db t)" false
store_stop_row='{"state":"queued","retired":null,"retired_at_write_mark":null,"last_start_row":0,"stopped_start_row":1,"outbox_position":null}'
expect 'a fence whose outbox position was not read keeps no stop' "$(stop_kept db t)" false
store_stop_row='{"state":"retired","retired":true,"retired_at_write_mark":0}'
expect 'a retired claim with no mark and no hold keeps no stop' "$(stop_kept db t)" false
store_holds_table=t store_any_rows=1 store_open_rows=1
expect 'a claim hold keeps the stop of a claim whose mark is gone' "$(stop_kept db t)" true
store_open_rows=0
expect 'a claim hold the boot consumed keeps no stop' "$(stop_kept db t)" false
store_stop_row=null
expect 'no claim row decides nothing about the stop' "$(stop_kept db t)" null
unset -f sql
expect 'a quote in SQL text is doubled' "$(sql_text "a'b")" "a''b"

claims_json() {
  printf '%s\n' '[{"token":"a","state":"suspended","suspended_by":"operator"},{"token":"b","state":"suspended","suspended_by":"controller"},
    {"token":"c","state":"suspended","suspended_by":"project_release"},{"token":"d","state":"suspended","suspended_by":"released"},
    {"token":"e","state":"suspended","suspended_by":"exit"},{"token":"f","state":"suspended","suspended_by":"daemon"},
    {"token":"g","state":"suspended","suspended_by":"oper"},{"token":"h","state":"ready","suspended_by":"operator"}]'
}
expect 'operator and controller are the deliberate stops' "$(stopped_claims db | jq -r '[.[].token] | join(",")')" a,b
expect 'project_release, released, exit, daemon and an unknown source are not' "$(automatic_claims db | jq -r '[.[].token] | join(",")')" c,d,e,f,g
expect 'each released claim gets an UNKNOWN released-hold, and no other source does' \
  "$(checks_of released_hold_checks s "$(automatic_claims db)")" '[["released-hold s d",null]]'
expect 'the released-hold reason says the driver does not read the records, not that they are absent' \
  "$(: >"$checks_file"; released_hold_checks s "$(automatic_claims db)" >/dev/null 2>&1; jq -r '.detail | test("reads neither") and (test("is in this store") | not)' "$checks_file")" true
unset -f claims_json
expect 'false and then undecided stays false' "$(all_held "$(all_held true false)" null)" false
expect 'undecided and then true stays undecided' "$(all_held "$(all_held true null)" true)" null
expect 'every stop kept is kept' "$(all_held true true)" true
expect 'a released claim gets an UNKNOWN released-loss, and a store of release stops only an UNKNOWN release-stops-only' \
  "$(checks_of release_stop_checks s '[{"token":"d","suspended_by":"released"},{"token":"c","suspended_by":"project_release"}]')" \
  '[["released-loss s d",null],["release-stops-only s",null]]'
expect 'a store with an operator stop beside a released one is not release-stops-only' \
  "$(checks_of release_stop_checks s '[{"token":"a","suspended_by":"operator"},{"token":"d","suspended_by":"released"}]')" '[["released-loss s d",null]]'
expect 'a store of operator stops adds no release check' "$(checks_of release_stop_checks s '[{"token":"a","suspended_by":"operator"}]')" '[]'

expect 'the outlived start is read from the workflow manifest' \
  "$(work=$scratch/starts evidence=$scratch/starts; mkdir -p "$work/fixtures"
    jq -n '{project: "PROOF", classes: {start_outlived: {issue: "PROOF-4", startRow: 212}}}' >"$work/fixtures/workflow.manifest.json"
    start_fixture outlived | cut -f2-)" "$(printf 'PROOF\tlegion-proof-proof-4-implementer\tPROOF-4\t212')"
expect 'the ordinary start is the producer row with id start, not another row with a start row' \
  "$(evidence=$scratch/starts; mkdir -p "$evidence/fixtures"
    jq -n '{project: "ORDER", dump: {file: "ordinary-start.dump"}, rows: [
      {id: "exit-wake", issue: "ORDER-2", tokens: ["w"], control: {startRow: 9}},
      {id: "start", issue: "ORDER-1", tokens: ["s"], control: {startRow: 7}}]}' >"$evidence/fixtures/ordinary-start.manifest.json"
    start_fixture ordinary | cut -f2-)" "$(printf 'ORDER\ts\tORDER-1\t7')"
expect 'an ordinary-start manifest with no start row of id start names nothing to watch' \
  "$(evidence=$scratch/starts
    jq -n '{project: "ORDER", dump: {file: "x"}, rows: [{id: "start", issue: "ORDER-1", tokens: ["s"], detail: {startRow: 7}}]}' >"$evidence/fixtures/ordinary-start.manifest.json"
    start_fixture ordinary)" ''
expect 'a producer row is read by its id' \
  "$(evidence=$scratch/starts; jq -n '{rows: [{id: "operator", issue: "SAVED-2"}, {id: "controller", issue: "SAVED-3"}]}' >"$evidence/fixtures/saved-work.manifest.json"
    ext_row saved-work controller | jq -r .issue)" SAVED-3

expect 'a producer step whose command is missing names that command' \
  "$( (work=$scratch/ep evidence=$scratch/ep-ev; mkdir -p "$work/fixtures" "$evidence/fixtures"; unset -f workflow_produce
    external_produce ordinary-start >/dev/null 2>&1 || true; cat "$work/fixtures/ordinary-start.failed") )" \
  'the producer step needs the command workflow_produce, which is neither a function of the driver nor on PATH'

judges_wrong
