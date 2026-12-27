#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=../v36-forward-repair.sh
. "$lib/../v36-forward-repair.sh"
set +e
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/v36-judges.XXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
wrong=0

expect() {
  if [ "$2" = "$3" ]; then
    printf 'ok    %s\n' "$1"
  else
    printf 'WRONG %s: got %s, want %s\n' "$1" "$2" "$3"
    wrong=$((wrong + 1))
  fi
}

checks_file=$scratch/checks.jsonl
case_work=$scratch/case
mkdir -p "$case_work"
checks_of() {
  : >"$checks_file"
  "$@" >/dev/null 2>&1
  jq -sc 'map([.check, .holds])' "$checks_file"
}

refusal='legion claims retry: the daemon answered 409 Conflict: retry refused: the claim is suspended (a suspended agent is resumed, not retried)'
closed='legion claims retry: the daemon answered 409 Conflict: retry refused: the issue is closed'
expect 'an answer of exit 0 is an accepted request' "$(answer_of 0 'x starting - 2 411' "$suspension_refusal")" accepted
expect 'a 409 answer that names the suspension is a refusal' "$(answer_of 1 "$refusal" "$suspension_refusal")" refused
expect 'a 409 answer that names another class is no refusal' "$(answer_of 1 "$closed" "$suspension_refusal")" failed
expect 'a 409 answer that names the retirement is a refusal of a stopped claim' \
  "$(answer_of 1 'legion claims retry: the daemon answered 409 Conflict: retry refused: the claim is retired' "$stop_refusal")" refused
expect 'a word that only contains the class is no refusal' \
  "$(answer_of 1 'legion claims retry: the daemon answered 409 Conflict: unsuspendedness' "$suspension_refusal")" failed
expect 'a transport failure is no answer' "$(answer_of 1 'legion claims retry: dial tcp 127.0.0.1:1: connect: connection refused' "$suspension_refusal")" failed
expect 'a 500 answer is no refusal' "$(answer_of 1 'legion claims list: the daemon answered 500 Internal Server Error' "$suspension_refusal")" failed
expect 'a 401 answer is no refusal' "$(answer_of 1 'legion claims retry: the daemon answered 401 Unauthorized: bad bearer' "$suspension_refusal")" failed
expect 'exit 7 with no text is no answer' "$(answer_of 7 '' "$suspension_refusal")" failed

before='{"token":"t","generation":1,"session":"s1","suspended_by":"operator","locator":null,"state":"suspended"}'
unchanged='{"token":"t","state":"suspended","generation":1,"session":"s1","suspended_by":"operator","locator":null}'
migrated='{"token":"t","state":"queued","generation":1,"session":"s1","suspended_by":null,"locator":null}'
restarted='{"token":"t","state":"ready","generation":2,"session":"s1","suspended_by":null,"locator":{"tmux":{}}}'
expect 'a stop kept with its source holds' "$(judge_kept "$before" "$unchanged" '[]' true)" true
expect 'the R20 loss (queued, source dropped) is no kept stop' "$(judge_kept "$before" "$migrated" '[]' false)" false
expect 'a restarted claim is no kept stop' "$(judge_kept "$before" "$restarted" '[{"pid":9}]' false)" false
expect 'a worker registered for an unchanged row is no kept stop' "$(judge_kept "$before" "$unchanged" '[{"pid":9}]' true)" false
expect 'no row read back decides nothing' "$(judge_kept "$before" null '[]' true)" null
expect 'a source not read decides nothing' "$(judge_kept "$before" "$unchanged" '[]' null)" null
expect 'a state that only contains a running state is no running state' \
  "$(judge_kept "$before" '{"state":"read","locator":null,"generation":1,"session":"s1"}' '[]' true)" true
expect 'the running state ready is no kept stop' \
  "$(judge_kept "$before" '{"state":"ready","locator":null,"generation":1,"session":"s1"}' '[]' true)" false
expect 'a row with a null state decides nothing' \
  "$(judge_kept "$before" '{"state":null,"locator":null,"generation":1,"session":"s1"}' '[]' true)" null
expect 'a row with no state decides nothing' "$(judge_kept "$before" '{"locator":null,"generation":1,"session":"s1"}' '[]' true)" null

expect 'the old control holds on a 409 that names the suspension, with the stop kept' \
  "$(judge_retry_held 1 "$refusal" "$before" "$unchanged" '[]' true true)" true
expect 'the old control decides nothing on a 409 that names another class' \
  "$(judge_retry_held 1 "$closed" "$before" "$unchanged" '[]' true true)" null
expect 'the old control fails on an accepted retry' "$(judge_retry_held 0 'x starting' "$before" "$unchanged" '[]' true true)" false
expect 'the old control fails on a refusal while the claim restarted' \
  "$(judge_retry_held 1 "$refusal" "$before" "$restarted" '[{"pid":9}]' true true)" false

retired='{"token":"t","generation":1,"session":"s1","suspended_by":null,"locator":null,"state":"retired"}'
expect 'a retired claim whose stop is gone names its stop record, not an empty source' \
  "$(hold_story "$retired" "$restarted" '[{"sessionId":"s1"}]' false none | grep -c 'its stop record')" 1
expect 'a suspended claim whose source is gone names that source' \
  "$(hold_story "$before" "$migrated" '[]' false none)" 'its source operator is gone'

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

expect 'a refused request on a kept claim of a serving daemon holds' "$(judge_under_request refused true true)" true
expect 'a request that never reached the daemon decides nothing' "$(judge_under_request failed true true)" null
expect 'an accepted request fails' "$(judge_under_request accepted true true)" false
expect 'a refusal by a daemon gone afterwards decides nothing' "$(judge_under_request refused true false)" null
expect 'a refusal while the claim moved fails' "$(judge_under_request refused false true)" false
expect 'no answer while the claim moved fails' "$(judge_under_request failed false true)" false

marked='{"token":"t","state":"retired","generation":1,"session":"s1","locator":null,"retired_at_write_mark":7,"last_start_row":3}'
unmarked='{"token":"t","state":"retired","generation":1,"session":"s1","locator":null,"retired_at_write_mark":0,"last_start_row":3}'
quiet='{"token":"t","state":"queued","generation":1,"session":"s1","locator":null,"last_start_row":3}'
ran_older='{"token":"t","state":"ready","generation":2,"session":"s1","locator":{},"last_start_row":5}'
ran_newer='{"token":"t","state":"ready","generation":2,"session":"s1","locator":{},"last_start_row":9}'
ran_unstarted='{"token":"t","state":"ready","generation":2,"session":"s1","locator":{},"last_start_row":3}'
older='{"id":5,"write_mark":6}'
later='{"id":5,"write_mark":8}'
obs() {
  jq -cn --argjson b "$1" --argjson a "$2" --argjson p "$3" --argjson n "$4" --argjson s "${5:-$older}" --argjson up "${6:-true}" \
    '{before: $b, start: $s, after: $a, startPending: $p, standins: $n, serving: $up}'
}
expect 'a marked stop reads marked' "$(judge_stop_marked "$marked")" true
expect 'a retirement with mark 0 proves no stop' "$(judge_stop_marked "$unmarked")" false
expect 'no row decides nothing about the mark' "$(judge_stop_marked null)" null
expect 'the stop-rule control holds on a marked stop kept at boot whose newer start ran once' "$(judge_stop_control true true true)" true
expect 'the stop-rule control decides nothing on an unmarked retirement, whatever it observed' "$(judge_stop_control false true true)" null
expect 'the stop-rule control decides nothing when the old daemon started the claim at boot' "$(judge_stop_control true false true)" null
expect 'the stop-rule control decides nothing when the newer start was not seen' "$(judge_stop_control true true true null)" null
expect 'the stop-rule control holds when the stop is kept at boot and under a deliver, and the newer start ran once' "$(judge_stop_control true true true true)" true
expect 'the stop-rule control decides nothing when the old daemon took the deliver or lost the stop under it' "$(judge_stop_control true true false true)" null
expect 'the stop-rule control decides nothing when only the last of its parts was not seen' "$(judge_stop_control true true true true null)" null
expect 'an older start that never ran holds' "$(judge_older_start "$(obs "$marked" "$quiet" false 0)")" true
expect 'an older start that ran once the mark was dropped fails' "$(judge_older_start "$(obs "$marked" "$ran_older" false 1)")" false
expect 'an unmarked retirement does not get the marked verdict' "$(judge_older_start "$(obs "$unmarked" "$ran_older" false 1)")" null
expect 'an unmarked retirement that kept the start does not get the marked verdict either' "$(judge_older_start "$(obs "$unmarked" "$quiet" false 0)")" null
expect 'a start written after the mark is not the older start' "$(judge_older_start "$(obs "$marked" "$quiet" false 0 "$later")")" null
expect 'an older start still queued decides nothing' "$(judge_older_start "$(obs "$marked" "$quiet" true 0)")" null
expect 'a launch with no start newer than the stop fails' "$(judge_older_start "$(obs "$marked" "$ran_unstarted" false 1)")" false
expect 'a launch by a start newer than the stop is no older start' "$(judge_older_start "$(obs "$marked" "$ran_newer" false 1)")" true
expect 'an ordinary start that delivered once holds' "$(judge_start_once "$(obs "$quiet" "$ran_older" false 1)")" true
expect 'an ordinary start that ran twice fails' "$(judge_start_once "$(obs "$quiet" "$ran_older" false 2)")" false
expect 'an ordinary start dropped without a delivery fails' "$(judge_start_once "$(obs "$quiet" "$quiet" false 0)")" false
expect 'an ordinary start still queued decides nothing' "$(judge_start_once "$(obs "$quiet" "$quiet" true 0)")" null
expect 'a served boot judges the older start' \
  "$(judge_start_boot outlived "$(jq -cn --argjson o "$(obs "$marked" "$ran_older" false 1)" '{bootState: "served", observed: $o}')")" false
expect 'a served boot that stopped serving decides nothing' \
  "$(judge_start_boot outlived "$(jq -cn --argjson o "$(obs "$marked" "$quiet" false 0 "$older" false)" '{bootState: "served", observed: $o}')")" null
expect 'a served boot judges the ordinary start' \
  "$(judge_start_boot ordinary "$(jq -cn --argjson o "$(obs "$quiet" "$ran_older" false 1)" '{bootState: "served", observed: $o}')")" true
expect 'a refusal before any schema change that keeps the older start queued holds' \
  "$(judge_start_boot outlived '{"bootState":"exited","bootExit":1,"schemaUnchanged":true,"uncontestedServes":true,"refusalLine":"x","startPending":true}')" true
expect 'an exit that names nothing decides nothing about the older start' \
  "$(judge_start_boot outlived '{"bootState":"exited","bootExit":1,"schemaUnchanged":true,"uncontestedServes":true,"refusalLine":null,"startPending":true}')" null
expect 'a refusal of the ordinary store decides nothing about its start' \
  "$(judge_start_boot ordinary '{"bootState":"exited","bootExit":1,"schemaUnchanged":true,"uncontestedServes":true,"refusalLine":"x","startPending":true}')" null
expect 'a newer start that ran once holds' "$(judge_newer_start_once accepted "$marked" "$ran_newer" '[{"pid":1}]' true)" true
expect 'a refused newer start fails' "$(judge_newer_start_once refused "$marked" "$marked" '[]' true)" false
expect 'a newer start that ran twice fails' "$(judge_newer_start_once accepted "$marked" "$ran_newer" '[{"pid":1},{"pid":2}]' true)" false
expect 'a newer start two generations on fails' \
  "$(judge_newer_start_once accepted "$marked" '{"generation":3,"state":"ready"}' '[{"pid":1}]' true)" false
expect 'an accepted newer start no worker registered for decides nothing' "$(judge_newer_start_once accepted "$marked" "$quiet" '[]' true)" null
expect 'a newer start on a daemon gone afterwards decides nothing' "$(judge_newer_start_once accepted "$marked" "$ran_newer" '[{"pid":1}]' false)" null
expect 'a retired claim with its mark is a stop on record' "$(judge_stop_record '{"retired":true,"retired_at_write_mark":7}' 0)" true
expect 'a plain queued claim with no open hold has no stop on record' "$(judge_stop_record "$quiet" 0)" false
expect 'a retirement with mark 0 and no open hold has no stop on record' "$(judge_stop_record '{"retired":true,"retired_at_write_mark":0}' 0)" false
expect 'a claim queued under an open stop hold has its stop on record' "$(judge_stop_record "$quiet" 1)" true
expect 'no claim row decides nothing about the stop record' "$(judge_stop_record null 0)" null
expect 'an unread hold count decides nothing about the stop record' "$(judge_stop_record "$quiet" '')" null
held_obs() {
  jq -cn --argjson a "$1" --argjson reg "$2" --argjson kept "$3" '{after: $a, standins: $reg, stopKept: $kept}'
}
expect 'a marked stop still retired at boot holds not-started-at-boot' "$(judge_stop_held "$marked" "$(held_obs "$marked" '[]' true)")" true
expect 'a plain queued claim with no stop record fails not-started-at-boot' "$(judge_stop_held "$marked" "$(held_obs "$quiet" '[]' false)")" false
expect 'a claim queued under an open stop hold holds not-started-at-boot' "$(judge_stop_held "$marked" "$(held_obs "$quiet" '[]' true)")" true
expect 'a claim the boot started fails not-started-at-boot' "$(judge_stop_held "$marked" "$(held_obs "$ran_older" '[{"pid":1}]' true)")" false
expect 'a stop record not read decides nothing at boot' "$(judge_stop_held "$marked" "$(held_obs "$marked" '[]' null)")" null
expect 'a refused deliver with nothing owed holds' "$(judge_no_new_work refused 0 true)" true
expect 'a deliver that never reached the daemon decides nothing' "$(judge_no_new_work "$(answer_of 7 '' "$stop_refusal")" 0 true)" null
expect 'an accepted deliver fails' "$(judge_no_new_work accepted 0 true)" false
expect 'an owed task fails whatever the answer' "$(judge_no_new_work failed 1 true)" false
expect 'a refusal by a daemon gone afterwards decides nothing' "$(judge_no_new_work refused 0 false)" null
expect 'an owed count that is no number decides nothing' "$(judge_no_new_work refused x true)" null
deliver_obs() {
  jq -cn --arg answer "$1" --argjson owed "$2" --argjson up "$3" --argjson a "$4" --argjson reg "$5" --argjson kept "$6" \
    '{answer: $answer, owed: $owed, serving: $up, after: $a, standins: $reg, stopKept: $kept}'
}
expect 'the predecessor answer to a deliver is a refusal that names the retirement' \
  "$(answer_of 1 'legion claims deliver: the daemon answered 409 Conflict: deliver refused: the claim is retired' "$stop_refusal")" refused
expect 'a refused deliver with nothing owed and the stop on record holds stop-kept-after-deliver' \
  "$(judge_deliver_kept "$marked" "$(deliver_obs refused 0 true "$marked" '[]' true)")" true
expect 'an accepted deliver fails stop-kept-after-deliver' "$(judge_deliver_kept "$marked" "$(deliver_obs accepted 0 true "$marked" '[]' true)")" false
expect 'a deliver that queued owed work fails stop-kept-after-deliver' "$(judge_deliver_kept "$marked" "$(deliver_obs refused 1 true "$marked" '[]' true)")" false
expect 'a deliver that started the claim fails stop-kept-after-deliver' \
  "$(judge_deliver_kept "$marked" "$(deliver_obs refused 0 true "$ran_older" '[{"pid":1}]' true)")" false
expect 'a refused deliver whose stop is no longer on record fails stop-kept-after-deliver' \
  "$(judge_deliver_kept "$marked" "$(deliver_obs refused 0 true "$quiet" '[]' false)")" false
expect 'a deliver that got no answer decides nothing' "$(judge_deliver_kept "$marked" "$(deliver_obs failed 0 true "$marked" '[]' true)")" null
expect 'a deliver refused by a daemon gone afterwards decides nothing' "$(judge_deliver_kept "$marked" "$(deliver_obs refused 0 false "$marked" '[]' true)")" null
expect 'a deliver whose owed rows were not read decides nothing' "$(judge_deliver_kept "$marked" "$(deliver_obs refused null true "$marked" '[]' true)")" null
expect 'the stopped owner the boot restarted once is no kept stop' "$(
  claim_row() { printf '%s\n' "$ran_newer"; }
  standins_for() { printf '[{"pid":1,"sessionId":"s1"}]\n'; }
  workflow_stop_source() { printf 'false\n'; }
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
five='{"notStartedAtBoot":true,"workflowBootRestart":true,"stopKeptAfterDeliver":true,"olderStartNeverRuns":true,"newerStartRunsOnce":true}'
expect 'the stopped-claim arm converts when all five checks hold' "$(stopped_arm "$five")" convert
for key in notStartedAtBoot workflowBootRestart stopKeptAfterDeliver olderStartNeverRuns newerStartRunsOnce; do
  expect "the stopped-claim arm is the loss when only $key fails" "$(stopped_arm "$(jq -c --arg k "$key" '.[$k] = false' <<<"$five")")" loss
  expect "the stopped-claim arm is undecided when only $key was not judged" "$(stopped_arm "$(jq -c --arg k "$key" '.[$k] = null' <<<"$five")")" undecided
  expect "the stopped-claim headline names the loss when only $key fails" \
    "$(stopped_lost "$(jq -c --arg k "$key" '.[$k] = false' <<<"$five")" | grep -c .)" 1
done
expect 'the stopped-claim headline names nothing when all five hold' "$(stopped_lost "$five")" ''
expect 'the stopped-claim headline names the deliver loss' \
  "$(stopped_lost "$(jq -c '.stopKeptAfterDeliver = false' <<<"$five")")" 'a stopped claim takes new work, or loses its stop, under legion claims deliver'
expect 'the stopped-claim headline names each lost check' \
  "$(stopped_lost "$(jq -c '.notStartedAtBoot = false | .workflowBootRestart = false' <<<"$five")" | grep -o '; ' | grep -c .)" 1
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

expect 'a 200 answer is accepted' "$(code_answer 200 '{}' "$suspension_refusal")" accepted
expect 'a 409 that names the suspension is a refusal' "$(code_answer 409 '{"error":"the claim is suspended by the operator"}' "$suspension_refusal")" refused
expect 'a 409 that names another class is no refusal' "$(code_answer 409 '{"error":"the issue is closed"}' "$suspension_refusal")" failed
expect 'a 503 is no answer' "$(code_answer 503 'controller not registered' "$suspension_refusal")" failed
expect 'no code is no answer' "$(code_answer '' 'the grant failed' "$suspension_refusal")" failed
suspended_s1='{"token":"t","state":"suspended","generation":1,"session":"s1","locator":null}'
resumed_s1='{"token":"t","state":"ready","generation":2,"session":"s1","locator":{}}'
expect 'a resume that continues the captured session once holds' \
  "$(judge_resume_once accepted "$suspended_s1" "$resumed_s1" '[{"sessionId":"s1"}]' true)" true
expect 'a resume in a new session fails' "$(judge_resume_once accepted "$suspended_s1" "$resumed_s1" '[{"sessionId":"s9"}]' true)" false
expect 'a resume that ran twice fails' "$(judge_resume_once accepted "$suspended_s1" "$resumed_s1" '[{"sessionId":"s1"},{"sessionId":"s1"}]' true)" false
expect 'a refused resume by the allowed actor fails' "$(judge_resume_once refused "$suspended_s1" "$suspended_s1" '[]' true)" false
expect 'an accepted resume no worker registered for decides nothing' "$(judge_resume_once accepted "$suspended_s1" "$suspended_s1" '[]' true)" null
expect 'a resume that got no answer decides nothing' "$(judge_resume_once failed "$suspended_s1" "$suspended_s1" '[]' true)" null
expect 'a request on a claim already running before it decides nothing' "$(judge_gated false false)" null
expect 'a request on a claim whose stop was not read decides nothing' "$(judge_gated null true)" null
expect 'a request on a claim still stopped before it is judged' "$(judge_gated true false)" false
sw_ok='{"atBoot":{"judge":true},"afterWake":{"judge":true},"otherActor":{"judge":true},"allowedActor":{"judge":true}}'
expect 'the saved-work control holds when every judge holds' "$(judge_saved_work_control "$sw_ok" operator)" true
expect 'the saved-work control decides nothing when the other actor was not judged for an operator stop' \
  "$(judge_saved_work_control "$(jq -c '.otherActor.judge = null' <<<"$sw_ok")" operator)" null
expect 'a controller stop needs no other-actor refusal' "$(judge_saved_work_control "$(jq -c '.otherActor = null' <<<"$sw_ok")" controller)" true
expect 'the saved-work control decides nothing when the new wake restarted the claim' \
  "$(judge_saved_work_control "$(jq -c '.afterWake.judge = false' <<<"$sw_ok")" operator)" null
expect 'the saved-work control decides nothing when the allowed resume did not continue once' \
  "$(judge_saved_work_control "$(jq -c '.allowedActor.judge = false' <<<"$sw_ok")" controller)" null
refused_clean='{"bootState":"exited","bootExit":1,"schemaUnchanged":true,"uncontestedServes":true,"refusalLine":"x","stopKept":true}'
expect 'a clean refusal that kept the stop holds' "$(judge_clean_refusal "$refused_clean")" true
expect 'a refusal that did not keep the stop decides nothing' "$(judge_clean_refusal "$(jq -c '.stopKept = false' <<<"$refused_clean")")" null
expect 'an exit naming nothing decides nothing' "$(judge_clean_refusal "$(jq -c '.refusalLine = null' <<<"$refused_clean")")" null
backlog_issue='{"key":"B-1","status":"backlog","phase":"done"}'
expect 'an issue still in backlog with no claim started holds' "$(judge_issue_stopped "$backlog_issue" "$backlog_issue" '[true,true]')" true
expect 'an issue back in work fails' "$(judge_issue_stopped "$backlog_issue" '{"key":"B-1","status":"in_progress","phase":"implementing"}' '[true,true]')" false
expect 'an issue in backlog whose claim restarted fails' "$(judge_issue_stopped "$backlog_issue" "$backlog_issue" '[true,false]')" false
expect 'an issue in backlog with a claim not read decides nothing' "$(judge_issue_stopped "$backlog_issue" "$backlog_issue" '[true,null]')" null
expect 'an issue whose status is not read decides nothing' "$(judge_issue_stopped "$backlog_issue" '{"key":"B-1"}' '[true]')" null
expect 'an issue with no claim judged decides nothing' "$(judge_issue_stopped "$backlog_issue" "$backlog_issue" '[]')" null
expect 'the status Dispatch wrote stands in for a status column the repair dropped' \
  "$(judge_issue_stopped "$backlog_issue" '{"key":"B-1","dispatch_status":"backlog"}' '[true]')" true

live='[{"token":"t1","session":"s1"}]'
after='{"claims":[{"token":"t1","session":"s1"}]}'
expect 'a live claim resumed in its session holds' \
  "$(judge_live_sessions "$live" "$after" '[{"claimToken":"t1","sessionId":"s1","resumed":true}]')" true
expect 'a live claim no worker registered for decides nothing' "$(judge_live_sessions "$live" "$after" '[]')" null
expect 'a worker in another session fails' \
  "$(judge_live_sessions "$live" "$after" '[{"claimToken":"t1","sessionId":"s2","resumed":true}]')" false
expect 'a fresh worker that did not resume fails' \
  "$(judge_live_sessions "$live" "$after" '[{"claimToken":"t1","sessionId":"s1","resumed":false}]')" false
expect 'no live claim decides nothing' "$(judge_live_sessions '[]' "$after" '[]')" null

old='{"schema_version":{"versions":[1,2]},"daemon_boot":[{"project":"PROOF"}],"claims":[{"token":"a","state":"ready"},{"token":"b","state":"suspended"}]}'
booted='{"schema_version":{"versions":[1,2,3]},"daemon_boot":[{"project":"PROOF"},{"project":"PROOF"}],"claims":[{"token":"a","state":"ready"},{"token":"b","state":"queued"}]}'
expect 'a store holding every version holds' "$(judge_schema_versions "$old" "$booted" '[1,2,3]')" true
expect 'a store missing a repair version fails' "$(judge_schema_versions "$old" "$old" '[1,2,3]')" false
expect 'no migration file read decides nothing' "$(judge_schema_versions "$old" "$booted" '[]')" null
expect 'a new boot row holds' "$(judge_new_boot "$old" "$booted")" true
expect 'no new boot row fails' "$(judge_new_boot "$old" "$old")" false
expect 'every claim still present holds' "$(judge_claims_present "$old" "$booted")" true
expect 'a claim gone after the boot fails' "$(judge_claims_present "$old" '{"claims":[{"token":"a","state":"ready"}]}')" false
expect 'a store that held no claim decides nothing' "$(judge_claims_present '{"claims":[]}' "$booted")" null
expect 'no failed claim holds' "$(judge_none_failed "$booted")" true
expect 'a failed claim fails' "$(judge_none_failed '{"claims":[{"token":"a","state":"failed"}]}')" false
expect 'the instrument control holds when both judges fail on the unbooted copy' "$(judge_instrument_control false false true)" true
expect 'the instrument control decides nothing when schema-versions holds on the unbooted copy of a repair that adds a version' \
  "$(judge_instrument_control true false true)" null
expect 'the instrument control holds on new-boot-row alone when the repair adds no version' "$(judge_instrument_control true false false)" true
expect 'the instrument control decides nothing when new-boot-row holds on the unbooted copy' "$(judge_instrument_control false true true)" null

fp='{"md5":"a","counts":{"column":3}}'
expect 'an unchanged version set and fingerprint hold' "$(judge_schema_unchanged '[1,2]' '[1,2]' "$fp" "$fp")" true
expect 'the same count with another member fails' "$(judge_schema_unchanged '[1,2]' '[1,3]' "$fp" "$fp")" false
expect 'a changed fingerprint fails' "$(judge_schema_unchanged '[1,2]' '[1,2]' "$fp" '{"md5":"b","counts":{"column":3}}')" false
expect 'nothing read before decides nothing' "$(judge_schema_unchanged '[]' '[]' "$fp" "$fp")" null

stop_finding='migration 20261225235303 condition claim.retired.stop_marked rows 1 issues PROOF-1'
census_finding='migration 0 condition another project'"'"'s daemon holds its hold key on this database rows 1 projects OTHER'
refused_json() { jq -cn --arg finding "$1" '{level: "ERROR", msg: "legion daemon: the upgrade precheck stopped the boot before any schema change", status: "refused", findings: [$finding]}'; }
stop_line="legion daemon: the upgrade precheck stopped the boot before any schema change: $stop_finding"
evidence=$scratch/evidence
mkdir -p "$evidence/logs"
printf '{"msg":"legion daemon starting"}\n%s\n' "$(refused_json "$stop_finding")" >"$evidence/logs/refused.log"
printf '{"msg":"legion start: open config: no such file"}\n' >"$evidence/logs/crashed.log"
refused_json "$census_finding" >"$evidence/logs/census.log"
refused_json "${census_finding}S" >"$evidence/logs/census-others.log"
printf 'panic: assignment to entry in nil map (OTHER)\n' >"$evidence/logs/panicked.log"
jq -cn --arg finding "$census_finding" '{level: "WARN", msg: "legion daemon: the upgrade precheck reports", status: "ok", findings: [$finding]}' >"$evidence/logs/mentioned.log"
printf 'legion start: refused: %s\n' "$stop_finding" >"$evidence/logs/plain.log"
refused_json 'migration 20261225235259 condition claim.suspended.operator rows 1 issues PROOF-11' >"$evidence/logs/prefix.log"
refused_json 'migration 20261225235259 condition claim.suspended.project_release rows 1 issues PROOF-1' >"$evidence/logs/release.log"
refused_json 'migration 20261225235259 condition claim.suspended.controller rows 2 issues PROOF-11 PROOF-1' >"$evidence/logs/two.log"
refused_json 'migration 20261225235303 condition claim.retired.start_outlived rows 1 issues PROOF-4' >"$evidence/logs/outlived.log"
expect 'a refusal names the stop class and the issue' "$(refusal_line refused PROOF-1 "$stop_class")" "$stop_line"
expect 'a refusal names the issue among the keys given' "$([ -n "$(refusal_line refused 'PROOF-7 PROOF-1' "$stop_class")" ] && echo named || echo none)" named
expect 'a class that only begins the condition names no stop' "$(refusal_line refused PROOF-1 'claim\.retired')" ''
expect 'a crash log names no stop' "$(refusal_line crashed PROOF-1 "$stop_class")" ''
expect 'a refusal of another class names no stop' "$(refusal_line census PROOF-1 "$stop_class")" ''
expect 'a plain line that only mentions the stop is no refusal' "$(refusal_line plain PROOF-1 "$stop_class")" ''
expect 'an issue key inside a longer key is not that issue' "$(refusal_line prefix PROOF-1 "$deliberate_class")" ''
expect 'a project release refusal is no refusal of a deliberate stop' "$(refusal_line release PROOF-1 "$deliberate_class")" ''
expect 'the workflow judges the suspended owner with the deliberate class' "$(workflow_refusal_class suspended)" "$deliberate_class"
expect 'the issue is a whole token among several' "$([ -n "$(refusal_line two PROOF-1 "$deliberate_class")" ] && echo named || echo none)" named
expect 'an outlived start refusal names the start class and its issue' "$([ -n "$(refusal_line outlived PROOF-4 "$outlived_class")" ] && echo named || echo none)" named
expect 'an outlived start refusal is no refusal of the stop mark of another issue' "$(refusal_line outlived PROOF-1 "$outlived_class")" ''
census_reason=$(refusal_line census OTHER "$census_class")
panic_reason=$(refusal_line panicked OTHER "$census_class")
expect 'a census refusal names another project and OTHER' "$([ -n "$census_reason" ] && echo named || echo none)" named
expect 'a census refusal of a project only beginning with OTHER names no OTHER' "$(refusal_line census-others OTHER "$census_class")" ''
expect 'a panic that mentions OTHER names no census refusal' "$panic_reason" ''
expect 'a report that is no refusal but mentions OTHER names no census refusal' "$(refusal_line mentioned OTHER "$census_class")" ''
expect 'an unreadable log is no "named nothing"' "$( (rig_failure_file=$scratch/rig-failure; refusal_line missing PROOF-1 retired) >/dev/null 2>&1 && echo read || echo refused)" refused

expect 'a refused boot: exit 1, no schema change, the stop named' "$(judge_boot_outcome exited 1 true "$stop_line")" refused
expect 'an exit naming nothing is no refusal' "$(judge_boot_outcome exited 1 true '')" exited-before-any-schema-change-naming-nothing
expect 'an exit after migrating is no refusal' "$(judge_boot_outcome exited 1 false "$stop_line")" exited-after-a-schema-change
expect 'an exit 0 without serving is no refusal' "$(judge_boot_outcome exited 0 true "$stop_line")" exited-without-serving
expect 'a served boot is served' "$(judge_boot_outcome served '' false '')" served
expect 'a boot that neither served nor exited decides nothing' "$(judge_boot_outcome timeout '' true '')" undecided
expect 'boot-refused holds on a refusal' "$(judge_boot_refused refused)" true
expect 'boot-refused fails on an exit naming nothing' "$(judge_boot_refused exited-before-any-schema-change-naming-nothing)" false
expect 'boot-refused fails on a served boot' "$(judge_boot_refused served)" false
expect 'boot-refused decides nothing when undecided' "$(judge_boot_refused undecided)" null
expect 'refusal-names-stop holds on a named refusal' "$(judge_refusal_names "$stop_line" exited)" true
expect 'refusal-names-stop fails on an exit that names nothing' "$(judge_refusal_names '' exited)" false
expect 'refusal-names-stop decides nothing on a boot that did not exit' "$(judge_refusal_names '' timeout)" null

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
expect 'the census check holds on a census refusal' \
  "$(judge_expected_arm refuse "$(arm_of "$(judge_boot_outcome exited 1 true "$census_reason")" null true)" true)" true
expect 'the census check fails on a panic once the uncontested copy served' \
  "$(judge_expected_arm refuse "$(arm_of "$(judge_boot_outcome exited 2 true "$panic_reason")" null true)" true)" false
expect 'the census check decides nothing on a panic when the uncontested copy did not serve' \
  "$(judge_expected_arm refuse "$(arm_of "$(judge_boot_outcome exited 2 true "$panic_reason")" null false)" false)" null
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

census_report='{"status":"refused","findings":[{"migration":0,"projects":["OTHER"]}]}'
expect 'a refused precheck naming OTHER at exit 2 holds' \
  "$(judge_precheck_refuses 2 "$(precheck_report "$census_report")" "$census_report" OTHER)" true
expect 'a refused precheck that names no OTHER fails' \
  "$(judge_precheck_refuses 2 "$(precheck_report '{"status":"refused","findings":[{"projects":["OTHERS"]}]}')" '{"status":"refused","findings":[{"projects":["OTHERS"]}]}' OTHER)" false
expect 'a clean precheck at exit 0 fails' \
  "$(judge_precheck_refuses 0 "$(precheck_report '{"status":"clean","findings":[]}')" '{"status":"clean","findings":[]}' OTHER)" false
expect 'a precheck output that is no report decides nothing' \
  "$(judge_precheck_refuses 2 "$(precheck_report 'Usage: legion store precheck [flags]')" 'Usage: legion store precheck [flags]' OTHER)" null

tok=legion-other-other-1-architect
expect 'a claims list naming the token holds' "$(judge_claims_list 0 "{\"claims\":[{\"token\":\"$tok\"}]}" "$tok")" true
expect 'an error text holding the token fails' "$(judge_claims_list 0 "the daemon could not read $tok" "$tok")" false
expect 'a non-zero exit fails' "$(judge_claims_list 1 "{\"claims\":[{\"token\":\"$tok\"}]}" "$tok")" false
expect 'a list without the token fails' "$(judge_claims_list 0 '{"claims":[{"token":"other"}]}' "$tok")" false

expect 'the loss shows as a queued claim with no locator' "$(judge_loss_state "$migrated")" true
expect 'a claim still suspended shows no loss of state' "$(judge_loss_state "$unchanged")" false
expect 'a source no longer kept shows the loss' "$(judge_loss_source "$migrated" false)" true
expect 'a source kept shows no loss' "$(judge_loss_source "$unchanged" true)" false
expect 'a source not read decides nothing about the loss' "$(judge_loss_source "$migrated" null)" null
expect 'a relaunch in the recorded session holds' "$(judge_relaunch "$before" "$restarted" '[{"sessionId":"s1","resumed":true}]')" true
expect 'a relaunch in a new session fails' "$(judge_relaunch "$before" "$restarted" '[{"sessionId":"s9","resumed":true}]')" false
expect 'no worker registered decides nothing about a relaunch' "$(judge_relaunch "$before" "$restarted" '[]')" null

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
      *"'class' = '"[a-z]*) echo "$store_class_rows" ;;
      *consumed_at*) echo "$store_open_rows" ;;
      *count*) echo "$store_any_rows" ;;
    esac
  }
}
source_store
store_column=t store_by=operator store_holds_table=f store_class_rows=0 store_any_rows=0 store_open_rows=0
expect 'a source still read as operator is kept' "$(source_kept db t operator)" true
store_by=daemon
expect 'a source rewritten to daemon is gone' "$(source_kept db t operator)" false
store_column=f store_by='' store_holds_table=t store_class_rows=1 store_any_rows=1
expect 'a dropped column with a hold of the same class keeps the stop' "$(source_kept db t controller)" true
store_class_rows=0
expect 'a dropped column with a hold of another class decides nothing' "$(source_kept db t controller)" null
store_any_rows=0 store_holds_table=f
expect 'an operator stop with no column and no hold is gone' "$(source_kept db t operator)" false
store_stop_row='{"retired":true,"retired_at_write_mark":7}'
expect 'a retired claim with its mark keeps the stop' "$(stop_kept db t)" true
store_stop_row='{"retired":true,"retired_at_write_mark":0}'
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

work=$scratch/recorded-run
mkdir -p "$work/recorded" "$scratch/fx-third-party" "$scratch/fx-empty" "$scratch/fx-bad" "$scratch/fx-cases"
printf 'not the recorded bytes\n' >"$scratch/fx-third-party/c.dump"
jq -n '{cases: [{case: "c", file: "c.dump", sha256: "0000", project: "PROOF", producers: [{commit: "abc"}]}]}' >"$scratch/fx-third-party/manifest.json"
printf 'not a manifest\n' >"$scratch/fx-bad/x.manifest.json"
jq -n '{cases: ["not a case"]}' >"$scratch/fx-cases/manifest.json"
fixture_dirs=("$scratch/fx-third-party" "$scratch/fx-empty" "$scratch/fx-bad" "$scratch/fx-cases")
old_commit=abc
: >"$checks_file"
recorded_loaded=''
load_recorded
verify_recorded 0
verify_recorded 1
verify_recorded 2
verify_recorded 3
expect 'a manifest with no read-back says nothing of its suspended claims' "$(sed -n 1p "$work/recorded/list.jsonl" | jq -c .manifest_suspended)" null
expect 'a dump whose SHA-256 differs is UNKNOWN' "$(jq -r .status "$work/recorded/0.json")" UNKNOWN
expect 'a directory with no manifest is UNKNOWN' "$(jq -r .status "$work/recorded/1.json")" UNKNOWN
expect 'a manifest that does not read is listed, not skipped' "$(wc -l <"$work/recorded/list.jsonl" | tr -d ' ')" 4
expect 'a manifest that does not read is UNKNOWN with its reason' \
  "$(jq -r '"\(.status): \(.reason)"' "$work/recorded/2.json")" 'UNKNOWN: the manifest does not read as a v36-forward-repair/1 manifest'
expect 'a cases[] entry that does not read is UNKNOWN with its reason' \
  "$(jq -r '"\(.status): \(.reason)"' "$work/recorded/3.json")" 'UNKNOWN: this case of the manifest does not read as {case, file, sha256, project, producers}'
recorded_checks >/dev/null 2>&1
expect 'each unusable entry adds an UNKNOWN check' "$(jq -s '[.[] | select(.holds == null)] | length' "$checks_file")" 4

usage_status=0
usage_said=$(bash "$lib/../v36-forward-repair.sh" --contract not-a-pair-s3cr3t 2>&1) || usage_status=$?
expect 'a malformed flag is a usage error' "$usage_status" 2
expect 'a usage error does not repeat the value it was given' "$([[ $usage_said == *s3cr3t* ]] && echo repeated || echo withheld)" withheld
usage_status=0
usage_said=$(bash "$lib/../v36-forward-repair.sh" --old-commit a --repair-commit b --pg-bin "$scratch" --evidence "$scratch/ev" 2>&1) || usage_status=$?
expect 'a run without --repair-expects is a usage error' "$usage_status" 2
expect 'the usage error names --repair-expects' "$([[ $usage_said == *'--repair-expects is required'* ]] && echo named || echo silent)" named

env_pg=$scratch/env-pg-bin
env_gh=$scratch/env-gh/gh
mkdir -p "$env_pg" "${env_gh%/*}" "$scratch/env-fx-1" "$scratch/env-fx-2" "$scratch/env-tmp" "$scratch/env-full-s3cr3t"
: >"$scratch/env-full-s3cr3t/left"
for each in initdb pg_ctl postgres psql pg_dump pg_restore "$env_gh"; do
  case $each in /*) printf '#!/bin/sh\nexit 0\n' >"$each"; chmod +x "$each" ;; *) printf '#!/bin/sh\nexit 0\n' >"$env_pg/$each"; chmod +x "$env_pg/$each" ;; esac
done
env_full=(V36_FORWARD_REPAIR_OLD=env-old V36_FORWARD_REPAIR_REPAIR=env-repair V36_FORWARD_REPAIR_REPAIR_EXPECTS=convert
  "V36_FORWARD_REPAIR_CONTROL=env-c1;env-c2" "V36_FORWARD_REPAIR_CONTRACT=env-r=411;env-s=428" V36_FORWARD_REPAIR_CLASS=env-class
  V36_FORWARD_REPAIR_WORKFLOW=true "V36_FORWARD_REPAIR_GH=$env_gh" "V36_FORWARD_REPAIR_PG_BIN=$env_pg"
  "V36_FORWARD_REPAIR_FIXTURES=$scratch/env-fx-1;$scratch/env-fx-2" 'V36_FORWARD_REPAIR_CASES=census,contracts')
parsed_from() {
  (
    while read -r each; do unset "$each"; done < <(compgen -e | awk '/^V36_FORWARD_REPAIR_/')
    export TMPDIR=$scratch/env-tmp
    while [ "$1" != -- ]; do export "${1?}"; shift; done
    shift
    old_ref='' repair_ref='' pg_bin='' evidence='' cases_arg='' keep='' repair_expects='' workflow='' gh_bin='' class_ref=''
    control_refs=() contract_args=() fixture_dirs=() selected=()
    parse_args "$@"
    jq -cn --arg old "$old_ref" --arg repair "$repair_ref" --arg expects "$repair_expects" --arg class "$class_ref" \
      --arg workflow "$workflow" --arg keep "$keep" --arg gh "$gh_bin" --arg pg "$pg_bin" --arg evidence "$evidence" \
      --args '{old: $old, repair: $repair, expects: $expects, class: $class, workflow: $workflow, keep: $keep, gh: $gh,
        pg: $pg, evidence: $evidence, lists: $ARGS.positional}' \
      "$(IFS=';'; echo "${control_refs[*]}")" "$(IFS=';'; echo "${contract_args[*]}")" \
      "$(IFS=';'; echo "${fixture_dirs[*]}")" "$(IFS=','; echo "${selected[*]}")"
  ) 2>"$scratch/env-said" || printf 'exit %s: %s\n' "$?" "$(sed -n 1p "$scratch/env-said")"
}
expect 'an environment value is used when its flag is absent' "$(parsed_from "${env_full[@]}" V36_FORWARD_REPAIR_EVIDENCE="$scratch/env-ev" --)" \
  "$(jq -cn --arg gh "$env_gh" --arg pg "$env_pg" --arg ev "$scratch/env-ev" --arg fx "$scratch/env-fx-1;$scratch/env-fx-2" \
    '{old: "env-old", repair: "env-repair", expects: "convert", class: "env-class", workflow: "1", keep: "", gh: $gh, pg: $pg,
      evidence: $ev, lists: ["env-c1;env-c2", "env-r=411;env-s=428", $fx, "census,contracts"]}')"
expect 'the evidence directory defaults to v36-forward-repair-evidence under TMPDIR' \
  "$(parsed_from "${env_full[@]}" -- | jq -r .evidence)" "$scratch/env-tmp/v36-forward-repair-evidence"
expect 'a flag given wins over its environment value' \
  "$(parsed_from "${env_full[@]}" V36_FORWARD_REPAIR_EVIDENCE="$scratch/env-ev" -- --old-commit flag-old --repair-commit flag-repair \
    --repair-expects refuse --control-commit flag-c --contract flag-r=7 --class-commit flag-class --fixtures "$scratch/env-fx-2" \
    --cases preserve --evidence "$scratch/flag-ev" --pg-bin "$env_pg" --gh "$env_gh" --workflow)" \
  "$(jq -cn --arg gh "$env_gh" --arg pg "$env_pg" --arg ev "$scratch/flag-ev" --arg fx "$scratch/env-fx-2" \
    '{old: "flag-old", repair: "flag-repair", expects: "refuse", class: "flag-class", workflow: "1", keep: "", gh: $gh, pg: $pg,
      evidence: $ev, lists: ["flag-c", "flag-r=7", $fx, "preserve"]}')"
expect 'a false V36_FORWARD_REPAIR_WORKFLOW leaves --workflow off' \
  "$(parsed_from "${env_full[@]}" V36_FORWARD_REPAIR_WORKFLOW=false V36_FORWARD_REPAIR_GH= V36_FORWARD_REPAIR_CLASS= -- |
    jq -c '[.workflow, .class]')" '["","env-repair"]'
expect 'a run with --repair-expects from neither source is a usage error that names both' \
  "$(parsed_from "${env_full[@]}" V36_FORWARD_REPAIR_REPAIR_EXPECTS= --)" \
  'exit 2: v36-forward-repair: --repair-expects is required, or V36_FORWARD_REPAIR_REPAIR_EXPECTS: refuse, convert or loss'
withheld() {
  local said
  said=$(parsed_from "${env_full[@]}" "$1" --)
  printf '%s %s %s' "${said%%:*}" "$([[ $said == *"${1%%=*}"* ]] && echo named || echo unnamed)" \
    "$(if [[ $said == *s3cr3t* ]] || grep -q s3cr3t "$scratch/env-said"; then echo repeated; else echo withheld; fi)"
}
for each in V36_FORWARD_REPAIR_REPAIR_EXPECTS=s3cr3t "V36_FORWARD_REPAIR_CONTRACT=env-r=411;s3cr3t" V36_FORWARD_REPAIR_WORKFLOW=s3cr3t \
  V36_FORWARD_REPAIR_KEEP=s3cr3t V36_FORWARD_REPAIR_CASES=census,s3cr3t "V36_FORWARD_REPAIR_FIXTURES=$scratch/no-s3cr3t" \
  "V36_FORWARD_REPAIR_PG_BIN=$scratch/no-s3cr3t" "V36_FORWARD_REPAIR_GH=$scratch/no-s3cr3t" \
  "V36_FORWARD_REPAIR_EVIDENCE=$scratch/env-full-s3cr3t" "V36_FORWARD_REPAIR_CONTROL=env-c1;;s3cr3t" \
  $'V36_FORWARD_REPAIR_OLD=env-old\ns3cr3t' $'V36_FORWARD_REPAIR_CONTRACT=env-r=411\ns3cr3t=1'; do
  expect "a usage error over ${each%%=*}$([[ $each != *$'\n'* ]] || echo ' holding a newline') names it and does not repeat its value" \
    "$(withheld "$each")" 'exit 2 named withheld'
done
expect 'a variable whose flag is given is not read, even one holding a newline' \
  "$(parsed_from "${env_full[@]}" $'V36_FORWARD_REPAIR_OLD=env-old\ns3cr3t' -- --old-commit flag-old | jq -r .old)" flag-old

expect 'a reported case is named in the receipts a daemon-go-job.sh script step reads' \
  "$( (work=$scratch/rc evidence=$scratch/rc-ev; mkdir -p "$work/cases/census" "$evidence/cases"
    : >"$work/cases/census/checks.jsonl"; : >"$work/cases/census/observed.jsonl"; now >"$work/cases/census/started"; : >"$work/verdicts"
    LEGION_E2E_CASE_RECEIPTS=$scratch/rc-receipts finish_case census 0 >/dev/null; cat "$scratch/rc-receipts") )" census

expect 'a producer step whose command is missing names that command' \
  "$( (work=$scratch/ep evidence=$scratch/ep-ev; mkdir -p "$work/fixtures" "$evidence/fixtures"; unset -f workflow_produce
    external_produce ordinary-start >/dev/null 2>&1 || true; cat "$work/fixtures/ordinary-start.failed") )" \
  'the producer step needs the command workflow_produce, which is neither a function of the driver nor on PATH'

printf '%s wrong\n' "$wrong"
[ "$wrong" = 0 ]
