#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

suspended_s1='{"token":"t","state":"suspended","generation":1,"session":"s1","locator":null}'
resumed_s1='{"token":"t","state":"ready","generation":2,"session":"s1","locator":{}}'
saved_start='{"id":54,"write_mark":60}'
saved_ok=$(jq -cn --argjson s "$saved_start" '{start: $s,
  before: {row: {attempts: 0, leased: false}, claim: {state: "suspended", generation: 1, last_start_row: 40}},
  after: {row: null, claim: {state: "ready", generation: 2, last_start_row: 54}}}')
expect 'a resume that continues the captured session once, from the saved start, holds' \
  "$(judge_resume_once accepted "$suspended_s1" "$resumed_s1" '[{"sessionId":"s1"}]' true "$saved_ok")" true
expect 'a resume with the saved-start evidence removed decides nothing' \
  "$(judge_resume_once accepted "$suspended_s1" "$resumed_s1" '[{"sessionId":"s1"}]' true)" null
expect 'a resume whose saved start was gone before it fails' \
  "$(judge_resume_once accepted "$suspended_s1" "$resumed_s1" '[{"sessionId":"s1"}]' true "$(jq -c '.before.row = null' <<<"$saved_ok")")" false
expect 'a resume whose saved start had already run before it fails' \
  "$(judge_resume_once accepted "$suspended_s1" "$resumed_s1" '[{"sessionId":"s1"}]' true "$(jq -c '.before.claim.last_start_row = 54' <<<"$saved_ok")")" false
expect 'a resume that ran a fresh start, not the saved one, fails' \
  "$(judge_resume_once accepted "$suspended_s1" "$resumed_s1" '[{"sessionId":"s1"}]' true "$(jq -c '.after.claim.last_start_row = 99' <<<"$saved_ok")")" false
expect 'a resume after which the saved start still waits decides nothing' \
  "$(judge_resume_once accepted "$suspended_s1" "$resumed_s1" '[{"sessionId":"s1"}]' true \
    "$(jq -c '.after = {row: {attempts: 0, leased: false}, claim: {state: "ready", generation: 2, last_start_row: 40}}' <<<"$saved_ok")")" null
expect 'a resume in a new session fails, whatever the saved start did' \
  "$(judge_resume_once accepted "$suspended_s1" "$resumed_s1" '[{"sessionId":"s9"}]' true "$saved_ok")" false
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

judges_wrong
