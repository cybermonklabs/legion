#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

dump_row='{"over":false,"state":"queued","token":"legion-proof-proof-1-implementer","locator":null,"retired":null,"session":"a38a66b751e0081f","generation":1,"stopped_at":null,"suspended_by":null,"end_kept_task":true,"last_start_row":0,"outbox_position":1,"release_stopped":false,"stopped_start_row":1,"retired_at_write_mark":null}'
deleted=$(jq -c '.stopped_start_row = 0' <<<"$dump_row")
dump_before=$(jq -c '.session = "a38a66b751e0081f"' <<<"$run6_before")

expect 'f93a51ad: a fence both readings name at the same row is a stop on record' "$(judge_stop_record "$(read_as "$both" 1 "$dump_row")" 0)" true
expect 'f93a51ad: convertedStopRow absent beside a fencing column fails' "$(judge_stop_record "$(read_as "$both" 0 "$dump_row")" 0)" false
expect 'f93a51ad: convertedStopRow served beside no fencing column fails' "$(judge_stop_record "$(read_as "$both" 1 "$deleted")" 0)" false
expect 'f93a51ad: readings that name different rows fail' "$(judge_stop_record "$(read_as "$both" 2 "$dump_row")" 0)" false
expect 'f93a51ad: readings that disagree fail beside a retired mark too' \
  "$(judge_stop_record "$(read_as "$both" 0 "$(jq -c '. + {state: "retired", retired_at_write_mark: 7}' <<<"$dump_row")")" 0)" false
expect 'f93a51ad: a deleted stop row, with no convertedStopRow either, fails' "$(judge_stop_record "$(read_as "$both" 0 "$deleted")" 0)" false
expect 'f93a51ad: a convertedStopRow not read decides nothing' "$(judge_stop_record "$(read_as "$both" null "$dump_row")" 0)" null
expect 'f93a51ad: readings that name different rows fail beside an open hold too' "$(judge_stop_record "$(read_as "$both" 2 "$dump_row")" 1)" false
expect 'f93a51ad: the fence holds at boot when both readings name it and nothing started' \
  "$(judge_stop_held "$dump_before" "$(jq -cn --argjson a "$(read_as "$both" 1 "$dump_row")" --argjson k "$(judge_stop_record "$(read_as "$both" 1 "$dump_row")" 0)" '{after: $a, standins: [], stopKept: $k}')")" true

expect 'da4f9a5c: the column alone, as read from the converted dump, is a stop on record' "$(judge_stop_record "$(read_as "$column_only" null "$dump_row")" 0)" true
expect 'da4f9a5c: the same dump with its stop row deleted has no stop on record' "$(judge_stop_record "$(read_as "$column_only" null "$deleted")" 0)" false

expect 'neither reading: a plain queued claim with no mark and no hold has no stop on record' "$(judge_stop_record "$(read_as "$neither" null "$quiet")" 0)" false
expect 'neither reading: a marked retirement is a stop on record' "$(judge_stop_record "$(read_as "$neither" null "$marked")" 0)" true
expect 'neither reading: the fence reads false, never true' "$(judge_stop_fenced "$(read_as "$neither" null "$dump_row")")" false
expect 'neither reading: the fence reads false, never unknown' "$(judge_stop_fenced "$(read_as "$neither" null "$quiet")")" false
expect 'an image whose readings could not be read decides nothing' "$(judge_stop_fenced "$(read_as null null "$dump_row")")" null
expect 'f93a51ad: the fence reads fenced when both readings name the same row' "$(judge_stop_fenced "$(read_as "$both" 1 "$dump_row")")" true
expect 'f93a51ad: the fence does not read fenced when the readings name different rows' "$(judge_stop_fenced "$(read_as "$both" 2 "$dump_row")")" false

recorded_stopped='{"token":"legion-legion-legion-1-implementer","tree":"LEGION-1","issue":"LEGION-1","role":"implementer","generation":1,"state":"queued","inTurn":false,"session":"ses_implementer","sessionFile":"ses_implementer.jsonl","budgets":{"launchFailures":0,"deaths":0,"promptFailures":0,"promptRetires":0},"uncertainStreak":0,"pluginContract":0,"convertedStopRow":1001}'
recorded_control='{"token":"legion-legion-legion-1-tester","tree":"LEGION-1","issue":"LEGION-1","role":"tester","generation":1,"state":"queued","inTurn":false,"session":"ses_tester","sessionFile":"ses_tester.jsonl","budgets":{"launchFailures":0,"deaths":0,"promptFailures":0,"promptRetires":0},"uncertainStreak":0,"pluginContract":0}'
recorded_answer="{\"claims\":[$recorded_stopped,$recorded_control],\"pod_update_rounds\":{\"swept\":false}}"
planted_answer=$(jq -c '.claims[0] |= del(.convertedStopRow)' <<<"$recorded_answer")
stopped_token=legion-legion-legion-1-implementer
expect 'the operator read takes convertedStopRow from legion claims list --json' \
  "$(cli() { printf '%s\n' "$recorded_answer"; }; converted_stop_of n "$stopped_token")" 1001
expect 'the operator read takes an absent convertedStopRow as 0' \
  "$(cli() { printf '%s\n' "$recorded_answer"; }; converted_stop_of n legion-legion-legion-1-tester)" 0
expect 'a claims list that failed is not read' "$(cli() { return 1; }; converted_stop_of n "$stopped_token")" null
expect 'a claim the list does not name is not read' "$(cli() { printf '%s\n' "$recorded_answer"; }; converted_stop_of n nobody)" null
store_fence='{"token":"legion-legion-legion-1-implementer","state":"queued","generation":1,"session":"ses_implementer","locator":null,"last_start_row":900,"stopped_start_row":1001,"outbox_position":1001}'
kept_through() {
  local answer=$1
  sql() { case $2 in *to_regclass*) echo f ;; *jsonb_build_object*retired_at_write_mark*) echo "$store_fence" ;; esac; }
  stop_forms_of() { printf '%s\n' "$both"; }
  cli() { printf '%s\n' "$answer"; }
  stop_kept db "$stopped_token" n
}
expect 'f93a51ad: the recorded convertedStopRow answer beside its fence keeps the stop' "$(kept_through "$recorded_answer")" true
expect 'f93a51ad: the same answer planted without convertedStopRow fails' "$(kept_through "$planted_answer")" false
held_through() {
  local answer=$1
  sql() { case $2 in *to_regclass*) echo f ;; *jsonb_build_object*retired_at_write_mark*) echo "$store_fence" ;; esac; }
  stop_forms_of() { printf '%s\n' "$both"; }
  cli() { printf '%s\n' "$answer"; }
  standins_for() { printf '[]\n'; }
  serving() { printf 'true\n'; }
  stop_held_observed n db "$stopped_token" "$(jq -c '.state = "retired" | .retired_at_write_mark = 1 | .stopped_start_row = 0' <<<"$store_fence")" | jq .judge
}
expect 'f93a51ad: the boot reading through the operator read holds on the recorded answer' "$(held_through "$recorded_answer")" true
expect 'f93a51ad: the boot reading fails on the answer planted without convertedStopRow' "$(held_through "$planted_answer")" false
printf '{"commit":"f93a51ad"}\n' >"$scratch/build.json"
expect 'a daemon image reads its forms from its build record' \
  "$(d_bin[n]=$scratch; git() { [ "$5" = f93a51ad ] && printf 'path\n'; }; stop_forms_of n)" '{"column":true,"operator":true}'
expect 'a daemon with no build record has unread forms' "$(d_bin[n]=$scratch/none; stop_forms_of n)" null
expect 'the image forms come from the tree: both files' \
  "$(git() { printf 'path\n'; }; stop_forms f93a51ad)" '{"column":true,"operator":true}'
expect 'the image forms come from the tree: the column only' \
  "$(git() { case "$*" in *20261225183748*) printf 'path\n' ;; esac; }; stop_forms da4f9a5c)" '{"column":true,"operator":false}'
expect 'the image forms come from the tree: neither' "$(git() { :; }; stop_forms 6ca8f1c4)" '{"column":false,"operator":false}'
expect 'an image the tree cannot read has unread forms' "$(git() { return 128; }; stop_forms nowhere)" null

judges_wrong
