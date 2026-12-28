#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"
# shellcheck source-path=SCRIPTDIR source=v36-case-plans.sh
. "$lib/v36-case-plans.sh"

refused='{"register":{"code":"409","answer":{"code":"PLAN_REFUSED"}},"togetherSteps":0,"plans":0}'
taken='{"register":{"code":"200","answer":{}},"togetherSteps":1,"plans":1}'
imported() { jq -cn --argjson receipt "${1:-true}" --argjson tasks "${2:-[]}" --argjson attempts "${3:-[]}" \
  '{tasks: $tasks, payload: {attempts: $attempts}, receipt: $receipt, imported_at: (if $receipt then "2026-12-28T00:00:00Z" else null end)}'; }
carried() { jq -cn --argjson i "$1" --argjson r "$2" '{issue: "PLANS-1", imported: $i, workflow: null, implementerRunning: $r}'; }
b_tasks='[{"id":"a","legacy_task":"a","role":"implementer"},{"id":"converted-x","legacy_task":"a","role":"tester"},{"id":"b","legacy_task":"b","role":"tester"}]'
b_started='[{"issue":"PLANS-1","generation":1,"task":"b","run":"open"}]'
unstarted() { jq -cn --argjson i "$(imported true "$b_tasks")" --argjson w "$1" --argjson s "${2:-$b_started}" '{issue: "PLANS-1", imported: $i, workflow: $w, bStarts: $s}'; }
added='{"tasks":[{"id":"b","key":"b","role":"tester"},{"id":"b-implementer","key":"b-implementer","role":"implementer","serves":"b"}]}'
other='{"tasks":[{"id":"b","key":"b","role":"tester"},{"id":"a","key":"a","role":"implementer","serves":null}]}'
first='{"id":"i1","task":"a","legacy_task":"a","legacy_place":1,"current":false,"report":{"id":"r1"}}'
tester='{"id":"t1","task":"converted-x","legacy_task":"a","legacy_place":2,"current":false,"report":{"id":"r2"}}'
now='{"id":"i2","task":"a","legacy_task":"a","legacy_place":1,"current":true,"previous_attempt":"i1"}'
returned() { jq -cn --argjson i "$(imported true '[]' "$1")" '{issue: "PLANS-3", imported: $i}'; }
want='{"artifact":{"id":"A","version":1},"sha256":"s","sections":["# Plan","## Risks"]}'
kept='{"sha256":"s","sectionsOutsideTaskBlocks":["# Plan","## Risks"]}'
sections() { jq -cn --argjson i "$(imported "${1:-true}")" --argjson w "$2" --argjson d "$3" --argjson want "${4:-$want}" \
  '{issue: "PLANS-2", imported: $i, workflow: $w, want: $want, document: $d}'; }
plan_a1='{"plan":{"artifact_id":"A","version":1},"tasks":[]}'
one_task_plan=$'# Plan\n\nWhy the change is made.\n\n## Risks\n\nA second section.\n\n:::plan_task{#a steps="implementer tester"}\nMake the change.\n:::\n'
one_task_sha=$(printf '%s' "$one_task_plan" | sha256sum | cut -d' ' -f1)
inside_plan=$':::plan_task{#a steps="implementer tester"}\n# Plan\n\nMake the change.\n:::\n'
two_block_plan=$'# Plan\n\n:::plan_task{#a steps="implementer"}\nOne.\n:::\n\n:::plan_task{#b steps="tester" needs="a"}\nTwo.\n:::\n'
store_plan='{"plans":[{"issue":"PLANS-2","generation":1,"version":1,"source":"owner","artifact_id":"A"}],"tasks":[{"task":"a","generation":1,"state":"running"}],"steps":[]}'
store_empty='{"plans":[],"tasks":[],"steps":[]}'
store_two='{"plans":[{"issue":"PLANS-2","generation":1,"version":1,"source":"owner","artifact_id":"A"}],"tasks":[{"task":"a"},{"task":"b"}],"steps":[]}'
one_task_read() {
  (
    stub_rows=$1 stub_code=$2 stub_text=$3
    wfp_dir=$scratch/wfp
    mkdir -p "$wfp_dir"
    wfp_get() { if [ "$2" = issue ]; then printf '"PLANS-2"\n'; else printf 'null\n'; fi; }
    wfp_plans_task_rows() { printf '%s\n' "$stub_rows"; }
    workflow_person() { jq -cn --arg m "$stub_text" '{markdown: $m, version: 1, artifact_id: "A"}' >"$4"; printf '%s' "$stub_code"; }
    wfp_plans_one_task_read db
  )
}
repair_document() {
  (
    case_work=$scratch/case
    workflow_person() { jq -cn --arg m "$one_task_plan" '{markdown: $m, version: 1, artifact_id: "A"}' >"$4"; printf 200; }
    plans_document A 1
  )
}
producer_row='{"readback":{"after":{"artifact":{"id":"A","version":1},"document":{"code":"200","sha256":"s","sectionsOutsideTaskBlocks":["# Plan","## Risks"],"taskBlocks":1,"blocksClosed":true}}},"detail":{"tokens":[]}}'

expect 'the old daemon refusing the joined plan with PLAN_REFUSED and recording nothing holds the ruling' "$(judge_plans_joined "$refused")" true
expect 'the old daemon taking the joined plan breaks the ruling' "$(judge_plans_joined "$taken")" false
expect 'a refusal that still left a joined step breaks the ruling' "$(judge_plans_joined "$(jq -c '.togetherSteps = 1' <<<"$refused")")" false
expect 'no register answer decides nothing about the ruling' "$(judge_plans_joined null)" null

expect 'a carried plan Dispatch took whose implementer runs holds' "$(judge_plans_carried "$(carried "$(imported true)" true)")" true
expect 'a carried plan whose implementer stopped fails' "$(judge_plans_carried "$(carried "$(imported true)" false)")" false
expect 'an import Dispatch did not take fails' "$(judge_plans_carried "$(carried "$(imported false)" true)")" false
expect 'no import at all fails' "$(judge_plans_carried "$(carried null true)")" false
expect 'no observation decides nothing about the carried plan' "$(judge_plans_carried null)" null

expect 'an implementer added for the tester-only task holds' "$(judge_plans_unstarted "$(unstarted "$added")")" true
expect 'no implementer for the tester-only task fails' "$(judge_plans_unstarted "$(unstarted '{"tasks":[{"id":"b","key":"b","role":"tester"}]}')")" false
expect 'an implementer of another task does not count for the tester-only task' "$(judge_plans_unstarted "$(unstarted "$other")")" false
expect 'an unread workflow fails the added implementer' "$(judge_plans_unstarted "$(unstarted null)")" false
expect 'task b not yet started, with no implementer, decides nothing' \
  "$(judge_plans_unstarted "$(unstarted '{"tasks":[{"id":"b","key":"b","role":"tester"}]}' '[]')")" null
expect 'task b whose start rows were not read, with no implementer, decides nothing' \
  "$(judge_plans_unstarted "$(unstarted '{"tasks":[{"id":"b","key":"b","role":"tester"}]}' null)")" null
expect 'an implementer added before task b started holds' "$(judge_plans_unstarted "$(unstarted "$added" '[]')")" true
expect 'no observation decides nothing about the added implementer' "$(judge_plans_unstarted null)" null

expect 'the returned attempt follows the earlier implementer attempt and both reports are carried' \
  "$(judge_plans_returned "$(returned "[$first,$tester,$now]")")" true
expect 'a returned attempt that names no previous attempt fails' \
  "$(judge_plans_returned "$(returned "[$first,$tester,$(jq -c 'del(.previous_attempt)' <<<"$now")]")")" false
expect 'a tester attempt carried without its report fails' \
  "$(judge_plans_returned "$(returned "[$first,$(jq -c '.report = null' <<<"$tester"),$now]")")" false
expect 'an earlier implementer attempt carried without its report fails' \
  "$(judge_plans_returned "$(returned "[$(jq -c '.report = null' <<<"$first"),$tester,$now]")")" false
expect 'two current implementer attempts fail' \
  "$(judge_plans_returned "$(returned "[$first,$tester,$now,$(jq -c '.id = "i3"' <<<"$now")]")")" false
expect 'no observation decides nothing about the returned attempt' "$(judge_plans_returned null)" null

expect 'the carried plan names the old document version and the content is unchanged' \
  "$(judge_plans_sections "$(sections true "$plan_a1" "$kept")")" true
expect 'changed content fails' "$(judge_plans_sections "$(sections true "$plan_a1" '{"sha256":"t","sectionsOutsideTaskBlocks":["# Plan","## Risks"]}')")" false
expect 'a section lost from outside the task block fails' \
  "$(judge_plans_sections "$(sections true "$plan_a1" '{"sha256":"s","sectionsOutsideTaskBlocks":["# Plan"]}')")" false
expect 'another document version fails' \
  "$(judge_plans_sections "$(sections true '{"plan":{"artifact_id":"A","version":2}}' "$kept")")" false
expect 'an unread document fails' "$(judge_plans_sections "$(sections true "$plan_a1" null)")" false
expect 'an import Dispatch did not take fails the sections' "$(judge_plans_sections "$(sections false "$plan_a1" "$kept")")" false
expect 'no producer document decides nothing about the sections' "$(judge_plans_sections "$(sections true "$plan_a1" "$kept" null)")" null
expect 'a producer want with no version decides nothing about the sections' \
  "$(judge_plans_sections "$(sections true "$plan_a1" "$kept" '{"artifact":{"id":"A","version":null},"sha256":"s","sections":["# Plan","## Risks"]}')")" null

expect 'the one-task row reads its plan from the store and its sections from Dispatch, so it forms' \
  "$(one_task_read "$store_plan" 200 "$one_task_plan" | jq -c .formed)" true
expect 'the one-task row names the artifact and version the store holds' \
  "$(one_task_read "$store_plan" 200 "$one_task_plan" | jq -c .artifact)" '{"id":"A","version":1}'
expect 'the one-task row hashes the text Dispatch serves' \
  "$(one_task_read "$store_plan" 200 "$one_task_plan" | jq -r .document.sha256)" "$one_task_sha"
expect 'the one-task row lists the headings outside the task block' \
  "$(one_task_read "$store_plan" 200 "$one_task_plan" | jq -c .document.sectionsOutsideTaskBlocks)" '["# Plan","## Risks"]'
expect 'a store with no plan of the issue does not form, whatever Dispatch holds' \
  "$(one_task_read "$store_empty" 200 "$one_task_plan" | jq -c .formed)" false
expect 'a plan whose only heading sits inside its task block does not form' \
  "$(one_task_read "$store_plan" 200 "$inside_plan" | jq -c .formed)" false
expect 'a plan of two task blocks does not form' \
  "$(one_task_read "$store_plan" 200 "$two_block_plan" | jq -c .formed)" false
expect 'a store of two tasks does not form' \
  "$(one_task_read "$store_two" 200 "$one_task_plan" | jq -c .formed)" false
expect 'a document Dispatch does not serve does not form' \
  "$(one_task_read "$store_plan" 404 "$one_task_plan" | jq -c .formed)" false

expect 'the repair Dispatch document is read from its markdown' "$(repair_document | jq -r .sha256)" "$one_task_sha"
expect 'the repair Dispatch document lists the sections outside the task block' \
  "$(repair_document | jq -c .sectionsOutsideTaskBlocks)" '["# Plan","## Risks"]'
expect 'the producer want takes the artifact and version the store read' "$(plans_want "$producer_row" | jq -c .artifact)" '{"id":"A","version":1}'
expect 'the producer want takes the sha256 and sections Dispatch served' "$(plans_want "$producer_row" | jq -c '[.sha256, .sections]')" '["s",["# Plan","## Risks"]]'

judges_wrong
