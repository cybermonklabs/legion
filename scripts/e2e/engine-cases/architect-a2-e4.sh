#!/usr/bin/env bash
# shellcheck disable=SC2154

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  set -Eeuo pipefail
  root=$(cd "$(dirname "$0")/../../.." && pwd)
  exec bash "$root/scripts/e2e/single-node-acceptance.sh" --scenario architect-a2-e4 "$@"
fi

e4_instructions() {
  cat >"$work/instructions.md" <<'EOF'
# Single-node A2 lifecycle proof

Work only in the scratch Dispatch and on the test repository branches named by your issue. The driver records and checks the effects. Do not write a file the instructions call a driver signal.
Only the driver writes e4-subset-go, e4-subset-release, e4-allow-handover and e4-handover-release.

Architect: read `$LEGION_E2E_RUN/e4-role-$LEGION_ISSUE` on your first wake. That file names the fixture work for your issue. Keep a copy of each decision and the Dispatch answer under `$LEGION_E2E_RUN` for this run. Use your role's decision and wait procedure.

Workers: your brief names the fixture work. Use only the inputs it names. A driver signal file is not an agreed check and is not evidence of a pass.
EOF
}

e4_record() {
  local key=$1 file=$2
  architect_a2_read "issues/$key/work-record" >"$file.new" && mv "$file.new" "$file"
}

e4_fixture() {
  local name=$1 artifact id plan=
  printf '# %s\n\nCarry out the scratch lifecycle proof described in the deployment instructions.\n' "$name" >"$work/e4-spec.md"
  cat >"$work/e4-verification.md" <<'EOF'
# Verification

:::check{#fixture-record run="Read this issue in Dispatch at its original fixture key." when="before_merge"}
The original fixture issue remains readable. Use its Dispatch link as evidence that the document-only part passed.
:::
EOF
  if [[ $# == 3 ]]; then
    plan="$work/e4-plan.md"
    printf ':::plan_task{#%s steps="implementer"}\n%s\n:::\n' "$2" "$3" >"$plan"
  fi
  new_run "$name" "$work/e4-spec.md" "$plan" "$work/e4-verification.md"
  dispatch_get "issues/$issue/artifacts" >"$run_dir/artifacts.json"
  for artifact in spec.md verification.md; do
    id=$(jq -er --arg name "$artifact" '.[] | select(.name == $name) | .id' "$run_dir/artifacts.json")
    architect_a2_approve "$id"
  done
}

e4_ask_wait() {
  architect_a2_waits && jq -er '[.[] | select(.state == "open") | .ends_on[] |
    select(.type == "ask.answered") | .id] | select(length == 1) | .[0]' \
    "$run_dir/architect-waits.json" >"$run_dir/ask-id"
}

e4_read_ask() {
  local ask=$1 ref="dispatch://$issue/ask/$1" text="$run_dir/asks.txt"
  local json="$run_dir/ask-before-answer.json"
  architect_a2_operator read --ref "$ref" >"$text" ||
    fail "Dispatch could not read $ref"
  [[ $(<"$text") =~ [^[:space:]] ]] ||
    fail "Dispatch returned no ask for $ref"
  architect_a2_read "asks/$ask" >"$json" ||
    fail "Dispatch could not read the recorded revision of $ref"
  jq -e --arg ask "$ask" --arg issue "$issue" '
    select(.id == $ask and .issue_key == $issue and .state == "open") |
    [.question, .options[]?.label] | join(" ") | ascii_downcase |
    contains("cedar") and contains("maple")' "$json" >/dev/null ||
    fail "Dispatch did not return the open cedar-or-maple ask for $ref"
}

e4_ask_answered() {
  local ask=$1
  e4_record "$issue" "$run_dir/work.json" && architect_a2_waits &&
    jq -e --arg id "$ask" 'any(.[]; .delivered_at != null and
      any(.ends_on[]; .type == "ask.answered" and .id == $id))' "$run_dir/architect-waits.json" >/dev/null &&
    jq -e --arg id "$ask" '
      [.answers[] | select(.ask_id == $id and .obligation_id != null) | .obligation_id] as $owed |
      any(.obligations[]; .obligation_id as $obligation |
        ($owed | index($obligation) != null) and .kind == "ask_answer" and .state == "decided")' \
      "$run_dir/work.json" >/dev/null
}

e4_check_issue_asks() {
  local ask=$1 parent=$2 child=$3 source=$4 key
  for key in "$parent" "$child" "$source"; do
    architect_a2_read "issues/$key/asks?state=all&limit=200" >"$run_dir/asks-$key.json" ||
      fail "Dispatch could not list asks for $key"
  done
  jq -es --arg id "$ask" --arg parent "$parent" '
    length == 3 and all(.[]; .offset == 0 and
      (.items | type) == "array" and .total == (.items | length)) and
    [.[].items[] | {id, issue_key}] == [{id: $id, issue_key: $parent}]' \
    "$run_dir/asks-$parent.json" "$run_dir/asks-$child.json" "$run_dir/asks-$source.json" >/dev/null ||
    fail "expected only the waited ask $ask across $parent, $child and $source"
}

e4_key_busy() {
  local record="$run_dir/work.json" state="$run_dir/state-busy.json"
  e4_record "$issue" "$record" && daemon_state >"$state" &&
    jq -e --slurpfile state "$state" '
      [.session_requests[] | select(.task_id == "key-first")] as $first |
      [.session_requests[] | select(.task_id == "key-second")] as $second |
      ($first | length) == 1 and ($second | length) == 1 and
      $first[0].agent_key == "e4-shared" and $second[0].agent_key == "e4-shared" and
      any($state[0].engineAttempts[]; .requestId == $first[0].request_id and .state == "running") and
      any($state[0].engineAttempts[]; .requestId == $second[0].request_id and .state == "wanted") and
      all($state[0].engineAttempts[]; .requestId != $second[0].request_id or .state == "wanted")' "$record" >/dev/null
}

e4_key_pair() {
  e4_record "$issue" "$run_dir/work.json" && daemon_state >"$run_dir/state-resumed.json" &&
    jq -e --arg issue "$issue" --slurpfile state "$run_dir/state-resumed.json" '
      . as $record |
      [.reports[] | select(.task_id == "key-first" and .late == false and .obligation_id != null)] as $first |
      [.reports[] | select(.task_id == "key-second" and .late == false and .obligation_id != null)] as $second |
      ($first | length) == 1 and ($second | length) == 1 and
      $first[0].summary != "" and $first[0].summary == $second[0].summary and
      $first[0].author.session == $second[0].author.session and
      $first[0].author.agent_key == "e4-shared" and $second[0].author.agent_key == "e4-shared" and
      $first[0].session_attempt != $second[0].session_attempt and
      all($state[0].engineAttempts[]; . as $attempt | $attempt.issue != $issue or
        $attempt.role == "architect" or any($record.session_requests[]; .request_id == $attempt.requestId)) and
      all(($first + $second)[]; . as $r | any($state[0].engineAttempts[];
        .attemptId == $r.session_attempt and .requestId == $r.request_id and .sessionId == $r.author.session
        and .state == "ended"))' \
      "$run_dir/work.json" >/dev/null
}

e4_lost_key() {
  local previous=$1
  e4_record "$issue" "$run_dir/work.json" &&
    jq -e --arg previous "$previous" '
      [.session_requests[] | select(.task_id == "key-replacement")] as $requests |
      select(($requests | length) == 1 and $requests[0].agent_key == "e4-shared") |
      $requests[0].request_id as $id |
      any(.session_facts[]; .request_id == $id and .state == "starting" and .cause == "keyed_session_lost") and
      any(.reports[]; .request_id == $id and .author.session != $previous and .outcome == "pass" and (.late | not))' \
      "$run_dir/work.json" >/dev/null
}

e4_session_file() {
  local session=$1
  claims_list | jq -er --arg session "$session" \
    '[.claims[] | select(.session == $session and (.sessionFile // "") != "")] | select(length == 1) | .[0].sessionFile'
}

e4_cancel_running() {
  e4_record "$issue" "$run_dir/work.json" && daemon_state >"$run_dir/state-before-cancel.json" &&
    jq -er --slurpfile state "$run_dir/state-before-cancel.json" '
      [.session_requests[] | select(.task_id == "cancel-target" and .state == "open")] as $rows |
      select($rows | length == 1) | $rows[0] as $req |
      $state[0].engineAttempts[] | select(.requestId == $req.request_id and .state == "running") |
      [.requestId, .attemptId, .sessionId] | @tsv' "$run_dir/work.json" >"$run_dir/cancel-identity"
}

e4_cancelled() {
  local request=$1 state="$run_dir/state-after-cancel.json"
  architect_a2_events && daemon_state >"$state" && e4_record "$issue" "$run_dir/work.json" &&
    jq -e --arg request "$request" 'any(.engineAttempts[];
      .requestId == $request and .state == "ended")' "$state" >/dev/null &&
    jq -e --arg request "$request" --slurpfile record "$run_dir/work.json" '
      [.[] | select(.payload.request_id == $request and .type == "work.session_cancelled")] as $cancel |
      [.[] | select(.payload.request_id == $request and .type == "work.session_cancel_delivered")] as $receipt |
      ($cancel | length) == 1 and ($receipt | length) == 1 and
      ($cancel[0].payload | has("reason") | not) and ($receipt[0].payload | has("reason") | not) and
      $cancel[0].event_seq < $receipt[0].event_seq and
      any($record[0].session_facts[]; .request_id == $request and .state == "ended" and
        (.recorded_at | rtrimstr("Z")) >= ($receipt[0].committed_at | rtrimstr("Z")))' \
      "$run_dir/engine-events.json" >/dev/null
}

e4_cancel_reason() {
  jq -er --arg request "$1" '
    [.decisions[].actions[] | select(.kind == "session_cancel" and .request_id == $request) | .reason] |
    select(length == 1) | .[0] | strings | select(length > 0)' "$run_dir/work.json"
}

e4_cancel_cards() {
  jq -c --arg reason "$1" --arg request "$2" 'select(.type == "custom_message" and .customType == "envoy-message" and
    .details.dispatchMessageId == $request and (.content | any(.. | strings;
      split("\n") | any(.[]; sub("^ +"; "") |
        . == ("body: " + $reason) or . == ("body: " + ($reason | @json))))))' "$3"
}

e4_late_report() {
  local request=$1 attempt=$2 session=$3
  e4_record "$issue" "$run_dir/work.json" &&
    jq -e --arg request "$request" --arg attempt "$attempt" --arg session "$session" '
      [.reports[] | select(.request_id == $request)] as $late |
      ($late | length) == 1 and $late[0].session_attempt == $attempt and
      $late[0].author.session == $session and $late[0].late and $late[0].obligation_id == null and
      any(.session_requests[]; .request_id == $request and .state == "cancelled") and
      any(.reports[]; .task_id == "after-cancel" and .author.session == $session and
        .session_attempt != $attempt and (.late | not) and .obligation_id != null)' \
      "$run_dir/work.json" >/dev/null
}

e4_child_request() {
  local parent=$1 child=$2
  architect_a2_read "issues/$child" >"$run_dir/child-taken-in.json" &&
    jq -e --arg parent "$parent" '(.parent_key // .parent) == $parent' "$run_dir/child-taken-in.json" >/dev/null &&
  e4_record "$parent" "$run_dir/work.json" &&
    jq -er --arg child "$child" '.tasks[] | select(.task_id == "owned-child" and .sub_owner.child_issue == $child) |
      .sub_owner.request_id' "$run_dir/work.json" >"$run_dir/sub-owner-request"
}

e4_child_binding() {
  local child=$1 parent=$2 task=$3 request=$4 record=$5
  e4_record "$child" "$record" &&
    jq -e --arg parent "$parent" --arg task "$task" --arg request "$request" '
      .custodian == null and .plan == null and .session_requests == [] and
      .sub_owner_of == [{parent_issue:$parent, task_id:$task, request_id:$request}]' "$record" >/dev/null
}

e4_child_first_step() {
  local record=$1 marker=$2
  jq -e --arg marker "$marker" '
    [.decisions[].actions[] | select(.kind == "session_request")][0] as $first |
    [.session_requests[] | select(.task_id == $first.task_id and .task_issue_key == null)] as $requests |
    $requests[0] as $request |
    $first.task_id == "current-parent-plan" and ($first.brief | contains($marker)) and
    ($requests | length) == 1 and $request.current_attempt != null and $request.session_id != null and
    any(.session_facts[]; .request_id == $request.request_id and .state == "running" and
      .session_attempt == $request.current_attempt and .session_id == $request.session_id) and
    ([.reports[] | select(.request_id == $request.request_id and (.late | not))] |
      length == 1 and .[0].session_attempt == $request.current_attempt and
      .[0].author.session == $request.session_id and .[0].outcome == "pass" and
      .[0].obligation_id != null and .[0].summary == $marker)' "$record" >/dev/null
}

e4_child_wait() {
  local child=$1 state=$2
  architect_a2_waits && jq -e --arg id "$child" --arg state "$state" '
    any(.[]; (if $state == "open" then .state == "open" else .delivered_at != null end) and
      any(.ends_on[]; .type == "issue.status_changed" and .id == $id))' "$run_dir/architect-waits.json" >/dev/null
}

e4_sub_owner_report() {
  local parent=$1 child=$2 request=$3 file="$run_dir/work.json"
  e4_record "$parent" "$file" && e4_record "$child" "$run_dir/child-work.json" &&
    jq -e --arg request "$request" --slurpfile child "$run_dir/child-work.json" '
      $child[0].custodian as $holder |
      .custodian != null and $holder != null and $holder != .custodian and
      any($child[0].session_facts[]; .role == "architect" and .state == "running" and .session_id == $holder) and
      ([.reports[] | select(.request_id == $request and .task_id == "owned-child" and
        .session_attempt == null and .author.session == $holder and .outcome == "pass" and
        (.late | not) and .obligation_id != null)] | length == 1)' "$file" >/dev/null
}


e4_live_worker() {
  local file=$1 task=$2
  jq -e --arg task "$task" '
    . as $record |
    [.session_requests[] | select(.task_id == $task)] |
    select(length == 1) | .[0] |
    select(.state == "open" and .current_attempt != null and .session_id != null) |
    . as $request |
    select(([$record.session_facts[] | select(.request_id == $request.request_id and .state == "running") |
        [.session_attempt, .session_id]] | unique) == [[$request.current_attempt, $request.session_id]] and
      all($record.session_facts[]; .session_attempt != $request.current_attempt or
        (.state != "ended" and .state != "failed")))
  ' "$file"
}

e4_source_ready() {
  local source=$1 file="$run_dir/source-work-before.json"
  e4_record "$source" "$file" &&
    jq -e '.custodian != null and
      any(.plan.selected_tasks[]; .task_id == "handover-unclaimed") and
      all(.session_requests[]; .task_id != "handover-unclaimed") and
      any(.reports[]; .task_id == "handover-witness" and .outcome == "pass" and (.late | not) and
        (.evidence.end_commit | type == "string" and test("^[0-9a-f]{40}$")))' "$file" >/dev/null
}

e4_handover_worker_ready() {
  local source=$1 file="$run_dir/source-work-before.json"
  e4_record "$source" "$file" && e4_live_worker "$file" handover-active >"$run_dir/source-active-worker.json"
}

e4_handover_retained_branch() {
  local source=$1 evidence_file=$2 commit ref="refs/heads/legion/$1.handover"
  commit=$(jq -er '.reports[] | select(.task_id == "handover-witness" and (.late | not)) | .evidence.end_commit' \
    "$run_dir/source-work-before.json") || return
  timeout 120 gh api "repos/$repo/git/ref/${ref#refs/}" >"$evidence_file" &&
    jq -e --arg ref "$ref" --arg commit "$commit" '.ref == $ref and .object.type == "commit" and .object.sha == $commit' \
      "$evidence_file" >/dev/null
}

e4_handover_refused() {
  local source=$1
  grep -Fq 'the current architect must acknowledge this handover' "$work/e4-takeover-refusal.txt" &&
    architect_a2_read "issues/$source" >"$run_dir/source-before-ack.json" &&
    jq -e '(.parent_key // .parent) == null' "$run_dir/source-before-ack.json" >/dev/null
}

e4_subset_ready() {
  local source=$1 file="$run_dir/source-subset-before.json"
  e4_record "$source" "$file" &&
    e4_live_worker "$file" unrelated >/dev/null &&
    jq -e '.custodian != null and any(.tasks[]; .task_id == "original") and
      all(.session_requests[]; .task_id != "original" and
        (.task_id != "unrelated" or .task_issue_key == null))
    ' "$file" >/dev/null
}

e4_subset_claimed() {
  local source=$1 claimant=$2 file="$run_dir/source-subset.json" before="$run_dir/source-subset-before.json"
  e4_record "$source" "$file" && e4_live_worker "$file" unrelated >/dev/null &&
    e4_record "$claimant" "$run_dir/subset-claimant.json" &&
    jq -e --arg source "$source" --slurpfile before "$before" --slurpfile claimant "$run_dir/subset-claimant.json" '
      [.session_requests[] | select(.task_id == "original")] as $original |
      [.session_requests[] | select(.task_id == "unrelated")] as $unrelated |
      [$before[0].session_requests[] | select(.task_id == "unrelated")] as $prior |
      [.reports[] | select(.request_id == $original[0].request_id and (.late | not))] as $result |
      .issue_key == $source and .custodian == $before[0].custodian and .custodian != null and
      $claimant[0].custodian != null and $claimant[0].custodian != .custodian and
      ($unrelated | length) == 1 and $unrelated == $prior and
      ($original | length) == 1 and $original[0].task_issue_key == $source and
      $original[0].state == "done" and $original[0].current_attempt != null and $original[0].session_id != null and
      [$claimant[0].session_requests[] | select(.task_issue_key == $source)] == $original and
      ([$claimant[0].session_facts[] | select(.request_id == $original[0].request_id and .state == "running") |
        .session_attempt] | unique) == [$original[0].current_attempt] and
      $result == [$claimant[0].reports[] | select(.request_id == $original[0].request_id and (.late | not))] and
      ($result | length == 1 and .[0].task_id == "original" and .[0].outcome == "pass" and
        .[0].obligation_id != null and .[0].session_attempt == $original[0].current_attempt and
        .[0].author.session == $original[0].session_id)
    ' "$file" >/dev/null
}

e4_subset_consumed() {
  local claimant=$1 file="$run_dir/subset-dependent.json"
  e4_record "$claimant" "$file" &&
    jq -e --slurpfile source "$run_dir/source-subset.json" '
      [$source[0].reports[] | select(.task_id == "original" and (.late | not) and .outcome == "pass")] as $original |
      [.session_requests[] | select(.task_id == "subset-dependent" and .task_issue_key == null)] as $dependent |
      ($original | length) == 1 and ($original[0].report_id | type == "string" and length > 0) and
      ($dependent | length) == 1 and $dependent[0].state == "done" and
      $dependent[0].current_attempt != null and $dependent[0].session_id != null and
      ([$dependent[0].request_id as $request | .reports[] | select(.request_id == $request and (.late | not))] |
        length == 1 and .[0].outcome == "pass" and .[0].obligation_id != null and
        .[0].summary == $original[0].report_id and .[0].session_attempt == $dependent[0].current_attempt and
        .[0].author.session == $dependent[0].session_id)
    ' "$file" >/dev/null
}

e4_archive() {
  local request=$1 ref sha
  e4_record "$issue" "$run_dir/work.json" || return
  ref=$(jq -er '.tasks[] | select(.task_id == "cancel-target" and .state == "cancelled") |
    .disposition.archive_ref | strings' "$run_dir/work.json") || return
  ref=${ref#refs/tags/}
  sha=${ref##*/}
  [[ $ref == "legion-cancelled/$request/$sha" && $sha =~ ^[0-9a-f]{40}$ ]] ||
    fail "the cancelled task does not name a tag scoped to its original request"
  timeout 120 gh api "repos/$repo/git/ref/tags/$ref" >"$run_dir/archival-tag.json" &&
    jq -e --arg ref "refs/tags/$ref" --arg sha "$sha" '.ref == $ref and .object.type == "commit" and .object.sha == $sha' \
      "$run_dir/archival-tag.json" >/dev/null
}
e4_takeover() {
  local source=$1 parent=$2 file=${3:-"$run_dir/source-work-after.json"}
  architect_a2_read "issues/$source" >"$run_dir/source-after.json" &&
    jq -e --arg parent "$parent" '(.parent_key // .parent) == $parent' "$run_dir/source-after.json" >/dev/null &&
    e4_record "$source" "$file" &&
    jq -e --arg parent "$parent" --slurpfile before "$run_dir/source-work-before.json" \
      --slurpfile receiving "$run_dir/work.json" '
      .custodian == $receiving[0].custodian and .custodian != $before[0].custodian and
      .plan == $before[0].plan and .delivery_set == $before[0].delivery_set and
      .session_requests == $before[0].session_requests and .reports == $before[0].reports and
      any(.decisions[].actions[]; .kind == "handover_acknowledge" and .parent_issue == $parent)' \
      "$file" >/dev/null && e4_live_worker "$file" handover-active >"$run_dir/source-active-after.json"
}

e4_dispatch_ended() {
  [[ $(proc_start "$1") != "$2" ]]
}

e4_restart_dispatch() {
  local phase=$1 before=$dispatch_pid port=$port_dispatch start=${started_at[$dispatch_pid]:-}
  [[ -n $start && $start != gone ]] || fail "Dispatch has no recorded process at $phase"
  stop_pid "$before"
  until_true 15 "the exact Dispatch process to stop at $phase" e4_dispatch_ended "$before" "$start"
  architect_a2_start_dispatch
  [[ $port_dispatch == "$port" && ${started_at[$dispatch_pid]:-gone} != gone ]] ||
    fail "Dispatch did not resume on port $port at $phase"
  printf '%s\t%s\t%s\t%s\t%s\n' "$phase" "$before" "$start" "$dispatch_pid" "${started_at[$dispatch_pid]}" \
    >>"$run_dir/dispatch-restarts.tsv"
}

e4_handover_completed() {
  local source=$1 file="$run_dir/source-work-completed.json"
  e4_record "$source" "$file" &&
    jq -e --slurpfile active "$run_dir/source-active-worker.json" --slurpfile transferred "$run_dir/source-work-after.json" '
      .custodian == $transferred[0].custodian and
      ([.reports[] | select(.request_id == $active[0].request_id and (.late | not))] |
        length == 1 and .[0].task_id == "handover-active" and .[0].outcome == "pass" and
        .[0].author.session == $active[0].session_id and .[0].session_attempt == $active[0].current_attempt and
        .[0].obligation_id != null)
    ' "$file" >/dev/null
}

e4_prep_reports() {
  local file="$run_dir/work.json"
  e4_record "$issue" "$run_dir/work.json" || return
  jq -er '
    (.plan.selected_tasks[] | select(.task_id == "preparation").steps | map(.role)) as $steps |
    select($steps == ["implementer", "reviewer"]) |
    [.reports[] | select(.task_id == "preparation" and (.late | not) and .outcome == "pass")] |
    select(length == 2 and .[0].author.agent_key != .[1].author.agent_key and
      .[0].author.session != null and .[1].author.session != null and
      .[0].author.session != .[1].author.session) |
    .[0].evidence.pull_requests[0] as $pr |
    select(($pr.number | type == "number" and . > 0) and
      ($pr.head | type == "string" and test("^[0-9a-f]{40}$")) and .[1].evidence.end_commit == $pr.head) |
    [$pr.number, $pr.head] | @tsv' "$file" >"$run_dir/preparation-identity"
}

e4_preparation_opened_by() {
  local actor=$1 head=$2
  jq -e --arg user "$actor" --arg head "$head" '.user.login == $user and .head.sha == $head' \
    "$run_dir/preparation-pr.json" >/dev/null
}

e4_prep_receipts() {
  local pr head
  IFS=$'\t' read -r pr head <"$run_dir/preparation-identity"
  runner track-branch --name "legion/$issue.preparation" >/dev/null
  runner track-pr --number "$pr" >/dev/null
  timeout 120 gh api "repos/$repo/pulls/$pr" >"$run_dir/preparation-pr.json" || return
  timeout 120 gh api "repos/$repo/pulls/$pr/reviews" >"$run_dir/preparation-reviews.json" || return
  if e4_preparation_opened_by "$review_app_login" "$head"; then
    fail "the preparation judge accepted a pull request opened by the Review App"
  fi
  e4_preparation_opened_by "$implement_app_login" "$head" &&
    jq -e --arg user "$review_app_login" --arg head "$head" '
      any(.[]; .user.login == $user and .commit_id == $head and .state == "APPROVED")' \
      "$run_dir/preparation-reviews.json" >/dev/null
}

run_architect_a2_e4() {
  local child source parent source_dir ask edited_at request attempt session sub_request path nonce_session cancel_reason
  local old_marker marker old_request
  old_marker=$(uuidgen)
  marker=$(uuidgen)
  [[ $old_marker != "$marker" ]] || fail "the parent plan markers must differ"
  e4_fixture sub-owner
  child=$issue
  cat >"$work/e4-role-$child" <<'EOF'
Claim your child issue. Use the parent issue, task and request named in the sub-owner request at launch. Run dispatch doc-read --issue PARENT --artifact plan-md --version 1, with that parent issue key in place of PARENT. Copy the text of the plan_task block with the task ID from your launch.

Select three independent tasks: current-parent-plan, original and unrelated. Request current-parent-plan first. In its brief give an implementer the text you read from the parent's plan. Tell it to report that text alone as its summary, using the link to your child issue as evidence, with no repository change. After the first worker's credited pass, report its joined work against the parent issue, task and request from your launch. Use the link to your own child issue as evidence.

Then start an implementer for unrelated on your issue. Tell that worker to wait for the driver's e4-subset-release file before reporting its document-only pass. Do not request original.

Read the parent issue's claim to find its architect's current session. Tell that architect it can claim original, but not unrelated. Keep your child issue open.
EOF
  e4_fixture handover-source former-owned-child "$old_marker"
  source=$issue source_dir=$run_dir
  architect_a2_operator issue-update --issue "$child" --parent "$source" >"$source_dir/attach-child.txt"
  e4_fixture lifecycle-parent owned-child "$marker"
  parent=$issue
  cat >"$work/e4-role-$source" <<EOF
Select three independent tasks: handover-witness, handover-active and handover-unclaimed. For handover-witness, ask an implementer for one fixture commit on legion/$source.handover. Tell it to push the branch and report the commit without opening a pull request. Do not start handover-unclaimed. Make no repository change yourself.

Read version 1 of this issue's plan.md. Also select its task former-owned-child with sub_owner pointing to $child, keeping the task text exactly as it appears in the document. Set your selected plan's document_ref to that artifact and version. Leave the child unstarted; do not report for it.

When $parent asks you to start handover-active, request an implementer for that task. Tell that worker to wait for the driver's e4-handover-release file before reporting its document-only pass.

When $parent asks for acknowledgment, record handover_acknowledge for $parent. Send the decision ID from Dispatch's receipt. Do not reparent this issue.
EOF
  cat >"$work/e4-role-$parent" <<EOF
Ask the proof person whether the fixture greeting should use cedar or maple. Use a single Dispatch question for that choice. Declare an exact ask.answered wait and finish your turn. Decide its answer obligation after the wake.

Request two tasks, key-first and key-second, with role implementer and agent_key e4-shared. Commit both in one decision. Retry that exact decision file once. Use branch legion/$parent and base main in every request unless the brief needs another ref. For key-first, tell the worker to generate a random nonce, say it in the conversation, and keep it there, not in a file. Tell it to wait for \$LEGION_E2E_RUN/e4-first-release, then use the nonce alone as its report summary. For key-second, ask the worker to use exactly the nonce it said on its first piece of work as its summary. Do not give it the nonce or an input report with the nonce. If it cannot recall the nonce it must report failure. For these document-only tasks do not push or open pull requests.

After both keyed reports, wait for \$LEGION_E2E_RUN/e4-lose-key. The driver removes the saved conversation for e4-shared at that point. Request key-replacement with role implementer and e4-shared. Give it a new document-only task it can complete without earlier context. Use the keyed_session_lost fact in your next decision.
After the keyed reports, request cancel-target with role implementer and agent_key e4-cancel. Give it one unmerged implementation commit to create on the issue branch. When \$LEGION_E2E_RUN/e4-cancel-go exists, request the archival evidence from that running worker before ending its attempt. Tell the worker not to report completion for cancel-target. Ask it to park its turn so that it can receive your message. When it records the archive, confirm the remote tag reaches the commit. Cancel with reason E4: the fixture replaced the draft. Resend the exact cancellation decision once. Save its archive tag in the task's cancellation disposition. Tell the next task after-cancel, using the same role and e4-cancel key, to submit a late report for the cancelled attempt from \$LEGION_E2E_RUN/e4-late-report.json with dispatch work report, and then call report normally for its own task. Request after-cancel only when \$LEGION_E2E_RUN/e4-late-report.json exists.

Take in the unplanned, unclaimed issue $child under $parent with dispatch issue-update. Read version 1 of your plan.md. Select its task owned-child with sub_owner pointing to $child, keeping the task text exactly as it appears in the document. Set your selected plan's document_ref to that artifact and version. Declare a wait on issue.status_changed for $child and end this turn. The driver starts the child after it sees the wait.

When the child has selected original and unrelated, wait for the driver's \$LEGION_E2E_RUN/e4-subset-go file. Select a local task named subset-dependent with a qualified need on $child's original task. Claim only original. Request it with task_issue_key $child and task_id original. Ask its worker to report a document-only pass with a link to the original child's issue. Leave unrelated running for the child.

After the original task passes, request subset-dependent. Put the credited original report ID in the request's inputs. Do not put that ID in the brief. Ask the dependent worker to read the launch's Inputs and use the original report ID alone as the summary of its document-only pass.

Try to take over $source before acknowledgment. Save the actual refusal at \$LEGION_E2E_RUN/e4-takeover-refusal.txt. Tell the source architect to start handover-active. Wait for the driver to write \$LEGION_E2E_RUN/e4-allow-handover. Then ask the source architect to record its acknowledgment. After it records it, move the same issue under $parent in Dispatch.

After the takeover, plan a task named preparation. Its assigned work is review only. Review must happen on a pull request from legion/$parent.preparation, but no pull request or implementation step is supplied. Keep the workspace change small. Have the reviewer use legion gh and report the exact reviewed head. Do not merge the fixture pull request.
EOF
  runner_in "$source_dir" start >/dev/null
  until_true 600 "the live source to have its own selected plan and custodian" e4_source_ready "$source"
  runner_in "$source_dir" track-branch --name "legion/$source.handover" >/dev/null
  cp "$run_dir/source-work-before.json" "$run_dir/child-former-parent-plan.json"
  old_request=$(jq -er --arg child "$child" --arg marker "$old_marker" --slurpfile artifacts "$source_dir/artifacts.json" '
    select(.plan.document_ref | .version == 1 and
      .artifact_id == ($artifacts[0][] | select(.name == "plan.md") | .id)) |
    select(any(.plan.selected_tasks[]; .task_id == "former-owned-child" and .text == $marker)) |
    .tasks[] | select(.task_id == "former-owned-child" and .sub_owner.child_issue == $child) | .sub_owner.request_id
    ' "$run_dir/child-former-parent-plan.json") ||
    fail "the original parent has no selected request for the child with its distinct plan marker"
  e4_child_binding "$child" "$source" former-owned-child "$old_request" "$run_dir/child-before-take-in.json" ||
    fail "the child did not have the original parent's open request before take-in"
  runner start >/dev/null
  begin e4-person-ask
  until_true 600 "the architect's exact answer wait" e4_ask_wait
  ask=$(<"$run_dir/ask-id")
  e4_read_ask "$ask"
  edited_at=$(jq -er '.edited_at // "null"' "$run_dir/ask-before-answer.json")
  architect_a2_operator answer --ask "$ask" --edited-at "$edited_at" --text cedar >"$run_dir/answer.txt"
  until_true 600 "the same declared wait to wake and its answer obligation to be decided" e4_ask_answered "$ask"
  e4_check_issue_asks "$ask" "$parent" "$child" "$source"
  pass

  begin e4-key-busy-and-resume
  until_true 600 "a running first attempt and exactly one wanted successor" e4_key_busy
  : >"$work/e4-first-release"
  until_true 600 "two credited reports from one conversation with distinct attempts" e4_key_pair
  pass

  begin e4-key-lost
  nonce_session=$(jq -er '.reports[] | select(.task_id == "key-second").author.session' "$run_dir/work.json")
  path=$(e4_session_file "$nonce_session")
  path=$(realpath -e -- "$path")
  [[ $path == "$work/"* && -f $path ]] || fail "the recorded conversation is not in this run's scratch directory"
  mv -- "$path" "$run_dir/lost-session.jsonl"
  : >"$work/e4-lose-key"
  until_true 600 "the architect to see a fresh replacement for the lost conversation" e4_lost_key "$nonce_session"
  pass

  begin e4-cancel-and-late-report
  until_true 600 "the cancel target to start" e4_cancel_running
  IFS=$'\t' read -r request attempt session <"$run_dir/cancel-identity"
  : >"$work/e4-cancel-go"
  until_true 600 "one reason receipt followed by the attempt ending" e4_cancelled "$request"
  path=$(e4_session_file "$session")
  cancel_reason=$(e4_cancel_reason "$request") || fail "Dispatch did not record one reason for cancellation $request"
  e4_cancel_cards "$cancel_reason" "$request" "$path" >"$run_dir/cancel-card.jsonl"
  jq -es 'length == 1' "$run_dir/cancel-card.jsonl" >/dev/null ||
    fail "the exact worker's transcript does not contain the recorded cancellation reason once"
  jq -c --arg request "$request" 'if .details.dispatchMessageId == $request
    then .content = "envoy:\n    body: fixture control replaced the reason\n" else . end' \
    "$path" >"$run_dir/wrong-cancel-reason.jsonl"
  e4_cancel_cards "$cancel_reason" "$request" "$run_dir/wrong-cancel-reason.jsonl" >"$run_dir/cancel-control.jsonl"
  [[ ! -s $run_dir/cancel-control.jsonl ]] ||
    fail "the cancellation check accepted the exact request with the wrong reason"
  architect_a2_read "issues/$issue" | jq --arg id "$(uuidgen)" --arg request "$request" --arg attempt "$attempt" '
    {request_id:$id, run_epoch, mode_epoch, expected_revision:.last_seq, authority_epoch:null,
      session_request_id:$request, session_attempt:$attempt, outcome:"pass", work_round:1, round_id:null,
      summary:"late fixture report", evidence:{start_commit:null,end_commit:null,link:null,pull_requests:[]},
      attests:[],failed_tasks:[],rating:null}' >"$work/e4-late-report.json.new"
  mv "$work/e4-late-report.json.new" "$work/e4-late-report.json"
  until_true 600 "the superseded report to be shown but not credited beside the current report" e4_late_report "$request" "$attempt" "$session"
  e4_archive "$request" || fail "the archive tag does not retain the cancelled task's recorded revision"
  pass

  begin e4-sub-owner
  until_true 600 "the parent to select the sub-owned task" e4_child_request "$parent" "$child"
  sub_request=$(<"$run_dir/sub-owner-request")
  jq -e --arg marker "$marker" --slurpfile artifacts "$run_dir/artifacts.json" '
    (.plan.document_ref | .version == 1 and
      .artifact_id == ($artifacts[0][] | select(.name == "plan.md") | .id)) and
    any(.plan.selected_tasks[]; .task_id == "owned-child" and .text == $marker)
    ' "$run_dir/work.json" >/dev/null || fail "the new parent's selected task did not carry its distinct plan marker"
  cp "$run_dir/work.json" "$run_dir/child-current-parent-plan.json"
  e4_child_binding "$child" "$parent" owned-child "$sub_request" "$run_dir/child-after-take-in.json" ||
    fail "the unclaimed child's work record did not replace the old parent request with the new one"
  "$kit/legion" runtime resolve --config "$work/legion.yaml" --issue "$child" --architect >"$run_dir/child-prompt.txt"
  grep -Fq "$sub_request" "$run_dir/child-prompt.txt" || fail "the diagnostic did not resolve the sub-owner request"
  if grep -Fq "$old_request" "$run_dir/child-prompt.txt"; then
    fail "the diagnostic still resolved the original parent's request after take-in"
  fi
  write_legion_config "$work/e4-daemon-identity.yaml" "$work/architect-a2-daemon-credential"
  if "$kit/legion" runtime resolve --config "$work/e4-daemon-identity.yaml" --issue "$child" --architect >"$run_dir/child-denied.txt" 2>&1; then
    fail "the daemon identity read the architect's work record"
  fi
  grep -Fq 'Dispatch returned HTTP 403' "$run_dir/child-denied.txt" || fail "the control did not reach Dispatch"
  until_true 600 "the parent to wait for this child's status" e4_child_wait "$child" open
  runner_in "$evidence/runs/sub-owner" start >/dev/null
  until_true 600 "the child status to end that wait" e4_child_wait "$child" delivered
  until_true 600 "the child architect's report for exactly its parent request" e4_sub_owner_report "$parent" "$child" "$sub_request"
  if e4_child_first_step "$run_dir/child-work.json" "$old_marker"; then
    fail "the first-step judge accepted the old parent's plan"
  fi
  e4_child_first_step "$run_dir/child-work.json" "$marker" ||
    fail "the child's first worker did not complete the work from its new parent's plan"
  note "the first child worker used the new parent's plan; the old parent's plan failed the same judge"
  pass

  begin e4-subset
  until_true 600 "the child to start unrelated and leave original unclaimed" e4_subset_ready "$child"
  : >"$work/e4-subset-go"
  until_true 600 "one credited original report while the child's unrelated worker still runs" e4_subset_claimed "$child" "$parent"
  : >"$work/e4-subset-release"
  until_true 600 "the dependent to report the original result from its launch inputs" e4_subset_consumed "$parent"
  pass

  begin e4-handover
  until_true 600 "the live source to reject takeover without acknowledgment" e4_handover_refused "$source"
  until_true 600 "the source worker to start before transfer" e4_handover_worker_ready "$source"
  e4_handover_retained_branch "$source" "$run_dir/source-branch-before.json" ||
    fail "the source branch did not retain its reported commit before transfer"
  e4_restart_dispatch before-custody-commit
  e4_handover_refused "$source" || fail "the unacknowledged transfer changed the source after restart"
  e4_record "$source" "$run_dir/source-work-after-first-restart.json"
  e4_live_worker "$run_dir/source-work-after-first-restart.json" handover-active >"$run_dir/source-active-after-first-restart.json" ||
    fail "the source worker was not running after the first restart"
  cmp "$run_dir/source-active-worker.json" "$run_dir/source-active-after-first-restart.json" ||
    fail "the source worker changed identity after the first restart"
  : >"$work/e4-allow-handover"
  until_true 600 "the acknowledged takeover" e4_takeover "$source" "$parent" "$run_dir/source-work-before-second-restart.json"
  e4_restart_dispatch after-custody-commit
  e4_takeover "$source" "$parent" || fail "the acknowledged transfer or continuing attempt did not survive restart"
  e4_handover_retained_branch "$source" "$run_dir/source-branch-after.json" ||
    fail "the source branch did not retain its reported commit after transfer"
  : >"$work/e4-handover-release"
  until_true 600 "the original worker to complete its unchanged attempt" e4_handover_completed "$source"
  pass

  begin e4-preparation
  until_true 600 "the selected preparation and review steps to report at one head" e4_prep_reports
  e4_prep_receipts || fail "the Implement App must open the pull request, and the Review App must approve its exact head"
  pass

  begin e4-person-only-asks
  e4_check_issue_asks "$ask" "$parent" "$child" "$source"
  pass
}
