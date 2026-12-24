# shellcheck shell=bash disable=SC2154

architect_a2_instructions() {
  cat >"$work/instructions.md" <<'EOF'
# Single-node A2 acceptance

Work only on the test issue and the branch Legion or your brief names. Make only the change the issue specifies.

Architect: use the issue branch for the implementer and `legion/<issue-key>.overlay` as its checkout base. Do not include the overlay commit or role file in the issue branch or its pull request. Include `e1-implementer-handle-proof` in its brief. Ask it to wait for `$LEGION_E2E_RUN/architect-a2-implementer-release` before reporting, and ask the merger to wait for `$LEGION_E2E_RUN/architect-a2-check-release` before recording the result.

For the retry control, submit the first decision file twice unchanged using `dispatch work decide`. Save the JSON answers to `$LEGION_E2E_RUN/architect-a2-first-decision.json` and `$LEGION_E2E_RUN/architect-a2-replayed-decision.json`.

Merger: the after-merge check reads one file and takes seconds. After Dispatch reports the protected merge, check for `$LEGION_E2E_RUN/architect-a2-check-release`. If the file is absent, call `declare_wait` with `waiting_on: "rig after-merge check"` and `wake_at` 30 seconds from now (`date -u -d '+30 seconds' +%FT%TZ`). End your turn. When Legion wakes you, check for the file again; when present, run and record the agreed check. The file itself sends no event.

Request verified close with the pull request bound but still open, before giving the merger permission. Request verified close again after Dispatch records the merge, while the after-merge check is still pending. The driver releases that check only after the second refusal. Follow your role instructions from there.
EOF
}

architect_a2_start_dispatch() {
  local log="$evidence/logs/dispatch_github.log" port app_pem
  start_process dispatch_github bun "$root/scripts/e2e/lib/github-read-standin.ts" "$repo"
  await_start dispatch_github "$dispatch_github_pid" 60 "the GitHub read stand-in to report its port" \
    report_port "$log" 'GitHub read stand-in on 127\.0\.0\.1:'
  port=$(report_port "$log" 'GitHub read stand-in on 127\.0\.0\.1:') ||
    fail "the GitHub read stand-in reported no port in $log"
  app_pem=$(openssl genrsa 2048 2>/dev/null) || fail "could not generate the fixture App key"
  DISPATCH_GITHUB_API_BASE="http://127.0.0.1:$port" \
    DISPATCH_APP_CLIENT_ID=Iv1.scratch DISPATCH_APP_PEM_B64="$app_pem" \
    start_scratch_dispatch "$kit/envoy-dispatch"
}

architect_a2_operator() {
  env -u AGENT_SECRETS_URL -u DISPATCH_TOKEN -u DISPATCH_TOKEN_BROKER -u DISPATCH_BROKER_TOKEN_FILE \
    -u DISPATCH_BROKER_DPOP_KEY_FILE DISPATCH_URL="$dispatch_base" \
    DISPATCH_TOKEN_FILE="$work/architect-a2-operator-token" DISPATCH_SESSION_ID=staging-run-probe \
    ENVOY_CONFIG_FILE="$work/dispatch-operator.envoy.json" \
    bun "$source_root/packages/envoy-client/bin/dispatch.ts" "$@"
}

architect_a2_read() {
  curl -sS --fail-with-body --max-time 20 -H "@$work/dispatch-human-header" "$dispatch_base/api/v2/$1"
}

architect_a2_approve() {
  local id=$1
  dispatch_human POST "artifacts/$id/versions/1/reviews" '{"state":"approved"}' | jq -e '.state == "approved"' >/dev/null
}

architect_a2_setup() {
  local status request_id body
  (umask 077 && dispatch_human POST me/agent-tokens '{"name":"architect-a2 setup","scopes":["person"]}' |
    jq -er .token >"$work/architect-a2-operator-token")
  if ! architect_a2_operator project-update --project "$project" --default-mode a2 >"$evidence/project-default-mode.txt" 2>&1; then
    if ! "$kit/legion" engine view --help >/dev/null 2>&1; then
      printf 'UNKNOWN architect-a2: source lacks the Legion engine fact surface\n'
    fi
    fail "could not set the rig's default mode to a2 (project-default-mode.txt)"
  fi
  request_id=$(uuidgen) || fail "could not generate the protected-bases request ID"
  body=$(jq -cn --arg request_id "$request_id" \
    '{request_id: $request_id, run_epoch: 0, mode_epoch: 0, expected_revision: 0, authority_epoch: null, base_refs: ["main"]}')
  status=$(curl -sS --max-time 20 -o "$evidence/protected-bases.json" -w '%{http_code}' \
    -H "@$work/dispatch-human-header" -H 'Content-Type: application/json' -X PUT --data "$body" \
    "$dispatch_base/api/v2/repositories/$repo/protected-bases")
  [[ $status == 2* ]] || fail "could not set main as the protected base (HTTP $status, protected-bases.json)"
  jq -e '.base_refs | index("main") != null' "$evidence/protected-bases.json" >/dev/null
  bun "$root/scripts/e2e/lib/architect-a2-credentials.ts" "$work" "$project"
}

architect_a2_main_overlay_sha() {
  local head=$1 marker=$2 answer
  answer=$(timeout 120 gh api graphql --jq '.data.repository' \
    -f 'query=query($owner:String!,$name:String!,$expression:String!){repository(owner:$owner,name:$name){object(expression:$expression){__typename ... on Blob {oid text isBinary isTruncated}}}}' \
    -f "owner=${repo%%/*}" -f "name=${repo#*/}" -f "expression=$head:.legion/roles/implementer.md") || return
  jq -er --arg marker "$marker" '
    if type != "object" or (has("object") | not) then error("could not read the role overlay on main")
    elif .object == null then ""
    elif (.object | .__typename != "Blob" or .isBinary != false or .isTruncated != false or
      (.text | type != "string") or (.oid | type != "string" or (test("^[0-9a-f]{40}$") | not))) then
      error("the implementer role on main is not a readable file")
    elif (.object.text | contains($marker)) then error("the run'\''s overlay marker is already on main")
    else .object.oid end
  ' <<<"$answer"
}

architect_a2_overlay() {
  local branch="legion/$issue.overlay" head marker blob content
  local -a update=()
  marker=$(uuidgen) || return
  marker="e1-implementer-base-overlay-$marker"
  head=$(timeout 120 gh api "repos/$repo/git/ref/heads/main" --jq .object.sha) || return
  blob=$(architect_a2_main_overlay_sha "$head" "$marker") || return
  if [[ -n $blob ]]; then
    update=(-f "sha=$blob")
  fi
  content=$(printf 'Include %s in the report summary.\n' "$marker" | base64 -w0) || return
  timeout 120 gh api -X POST "repos/$repo/git/refs" -f "ref=refs/heads/$branch" -f "sha=$head" >/dev/null || return
  runner track-branch --name "$branch" >/dev/null || return
  timeout 120 gh api -X PUT "repos/$repo/contents/.legion/roles/implementer.md" \
    -f "branch=$branch" -f 'message=Write the fixture role overlay' -f "content=$content" "${update[@]}" >/dev/null || return
  printf '%s' "$marker" >"$run_dir/overlay-marker.txt"
}

architect_a2_records() {
  architect_a2_read "issues/$issue/work-record" >"$run_dir/work-record.json.new" &&
    mv "$run_dir/work-record.json.new" "$run_dir/work-record.json"
}

architect_a2_events() {
  local after=0 page="$run_dir/engine-page.jsonl.new" journal="$run_dir/engine-journal.jsonl.new" page_size
  : >"$journal" || return
  while true; do
    env "${dispatch_broker_daemon_env[@]}" "$kit/legion" engine events --config "$work/legion.yaml" \
      --project "$project" --after "$after" >"$page" || return
    page_size=$(jq -s 'length' "$page") || return
    cat "$page" >>"$journal" || return
    if (( page_size < 500 )); then
      break
    fi
    after=$(jq -ers --argjson after "$after" '.[-1].event_seq | select(type == "number" and floor == . and . > $after)' "$page") || return
  done
  jq -es --arg issue "$issue" 'map(select(.issue_key == $issue)) | select(length > 0)' "$journal" \
    >"$run_dir/engine-events.json.new" && mv "$run_dir/engine-events.json.new" "$run_dir/engine-events.json"
}

architect_a2_issue_events() {
  local after=0 page page_size next
  while true; do
    page=$(dispatch_human GET "issues/$issue/events?after=$after&limit=200") || return
    page_size=$(jq -er 'select(type == "array") | length' <<<"$page") || return
    jq -c '.[]' <<<"$page" || return
    if (( page_size < 200 )); then
      return 0
    fi
    next=$(jq -er --argjson after "$after" '.[-1].seq | select(type == "number" and floor == . and . > $after)' <<<"$page") || return
    after=$next
  done
}

architect_a2_open_handle() {
  [ -s "$work/architect-a2-first-decision.json" ] && [ -s "$work/architect-a2-replayed-decision.json" ] &&
  architect_a2_records && architect_a2_waits &&
    jq -e 'any(.[]; .state == "open")' "$run_dir/architect-waits.json" >/dev/null &&
    jq -er '
    .custodian as $holder |
    select($holder != null and any(.session_facts[]; .role == "architect" and .state == "running" and .session_id == $holder)) |
    [.session_requests[] | select(.role == "implementer" and .state == "open" and .current_attempt != null)] |
    select(length == 1) | .[0].runtime_handle | strings' "$run_dir/work-record.json" >"$run_dir/implementer-handle"
}

architect_a2_running_receipt_failure() {
  local warnings unreceipted attempt
  [[ -s "$evidence/logs/daemon.log" ]] || return 0
  warnings=$(jq -Rsc --arg issue "$issue" '
    [splits("\n") | fromjson? | objects |
     select(.level == "WARN" and .msg == "could not record engine running receipt" and .issue == $issue) |
     .attempt | strings] | unique
  ' "$evidence/logs/daemon.log") || return 0
  [[ $warnings != "[]" ]] || return 0
  unreceipted=$(docker exec -i "$rig_postgres_id" psql -X -U legion -d legion -tA -v ON_ERROR_STOP=1 -v issue="$issue" <<'SQL'
select coalesce(json_agg(a.attempt_id), '[]')
from session_attempts a
where a.issue_key = :'issue' and a.receipt_at is null and not exists (
  select from session_attempts b
  where b.issue_key = a.issue_key and b.role = a.role and b.request_id is not distinct from a.request_id
    and b.run_epoch = a.run_epoch and b.mode_epoch = a.mode_epoch and b.intent_at > a.intent_at
    and b.receipt_at is not null);
SQL
  ) || return 0
  attempt=$(jq -ner --argjson warnings "$warnings" --argjson unreceipted "$unreceipted" '
    first($unreceipted[] as $id | select($warnings | index($id) != null) | $id)
  ') || return 0
  fail "could not record engine running receipt for attempt $attempt (logs/daemon.log)"
}

architect_a2_decision_replay() {
  local posts
  posts=$(jq -Rse --arg path "path=/api/v2/issues/$issue/work-record/decisions" '
    [splits("\n") | select(contains(" msg=\"dispatch: request\" ")) | split(" ") |
     select(index("method=POST") != null and index($path) != null and index("status=200") != null)] | length
  ' "$evidence/logs/dispatch.log") || fail "could not read the Dispatch decision access log"
  [[ $posts == 2 ]] || fail "expected two successful Dispatch POSTs for the first decision, observed $posts"
  architect_a2_records || fail "could not read the work record after both decision POSTs"
  jq -en --argjson posts "$posts" --slurpfile first "$work/architect-a2-first-decision.json" \
    --slurpfile replay "$work/architect-a2-replayed-decision.json" --slurpfile record "$run_dir/work-record.json" '
    $first[0] as $answer |
    ($record[0].session_requests | map(select(.role == "implementer") | .request_id)) as $requests |
    ($record[0].decisions | map(.decision_id)) as $decisions |
    select(($first | length) == 1 and $first == $replay and $answer.answer == "committed" and
      $answer.request_kind == "work_decision" and ($answer.request_id | type == "string" and length > 0) and
      $answer.request_id == $answer.result.decision_id and $decisions == [$answer.request_id] and
      ($requests | length) == 1 and ($requests[0] | type == "string" and length > 0) and
      [$answer.result.actions[].request_id] == $requests) |
    {decision_id: $answer.request_id, implementer_request_id: $requests[0], successful_posts: $posts}
  ' >"$run_dir/decision-replay-holds.json" || fail "the first decision did not replay its sole recorded implementer request"
}

architect_a2_waits() {
  local role=${1:-architect}
  docker exec "$rig_postgres_id" psql -X -U legion -d legion -tAc "
    select coalesce(json_agg(w order by w.declared_at), '[]')
    from (select w.wait_id, w.attempt_id, w.state, w.ends_on, w.declared_event_seq, w.declared_at,
                 w.deadline, w.delivered_at, w.waiting_on,
                 extract(epoch from w.deadline - w.declared_at) as seconds_until_deadline,
                 w.deadline > now() as before_deadline,
                 w.delivered_at >= w.deadline as delivered_at_deadline
          from declared_waits w join session_attempts a using (attempt_id)
          where w.issue_key = '$issue' and a.role = '$role') w" \
    >"$run_dir/$role-waits.json.new" &&
    mv "$run_dir/$role-waits.json.new" "$run_dir/$role-waits.json"
}

architect_a2_merger_wait_open() {
  architect_a2_waits merger &&
    jq -e 'map(select(.waiting_on == "rig after-merge check" and .state == "open" and
      .before_deadline and .seconds_until_deadline > 0 and .seconds_until_deadline <= 45)) | last' \
      "$run_dir/merger-waits.json" >"$run_dir/merger-wait-before-release.json"
}

architect_a2_check_still_pending() {
  architect_a2_records &&
    architect_a2_issue_events >"$run_dir/issue-events-before-check.jsonl.new" &&
    jq -es -L "$root/scripts/e2e/lib" --arg repo "$repo" --slurpfile work "$run_dir/work-record.json" '
      include "architect-a2-close";
      . as $page |
      protected_merges($work[0]; $repo) as $delivery |
      if ($delivery | length) == 1 then
        delivery_finalizations($page; $delivery[0]) as $merges |
        if ($merges | length) == 1 and (post_merge_close_refusals($page; $merges[0]) | length > 0)
        then $page else false end
      else false end
    ' "$run_dir/issue-events-before-check.jsonl.new" >"$run_dir/issue-events-before-check.json.new" &&
    mv "$run_dir/issue-events-before-check.json.new" "$run_dir/issue-events-before-check.json"
}

architect_a2_audit() {
  docker exec -i "$rig_postgres_id" psql -X -U legion -d legion -tA -v ON_ERROR_STOP=1 -v issue="$issue" \
    >"$run_dir/a1-audit.json" <<'SQL'
select json_build_object(
  'attempts', coalesce(json_agg(attempt_role order by attempt_role) filter (where effect = 'engine-attempt'), '[]'),
  'architect_starts', count(*) filter (where effect = 'engine-architect-start'),
  'legacy', coalesce(json_agg(distinct effect order by effect) filter (where effect not in ('engine-attempt', 'engine-architect-start')), '[]'))
from a2_rig_activity where issue = :'issue';
SQL
}

architect_a2_judge() {
  jq -ner -L "$root/scripts/e2e/lib" --arg repo "$repo" --arg issue "$issue" --slurpfile record "$run_dir/work-record.json" \
    --arg overlay_marker "$2" \
    --slurpfile events "$run_dir/engine-events.json" --slurpfile architect_events "$1" \
    --slurpfile waits "$run_dir/architect-waits.json" \
    --slurpfile waits_before "$run_dir/architect-waits-before-report.json" \
    --slurpfile merger_waits "$run_dir/merger-waits.json" \
    --slurpfile merger_wait_before "$run_dir/merger-wait-before-release.json" \
    --slurpfile before "$run_dir/work-record-before-report.json" \
    --slurpfile live_state "$run_dir/state-with-implementer.json" \
    --slurpfile final_state "$run_dir/state-after-receipts.json" \
    --slurpfile a1_audit "$run_dir/a1-audit.json" \
    -f "$root/scripts/e2e/lib/architect-a2.jq"
}

architect_a2_receipts() {
  local pull merged head tested session
  read -r pull merged < <(jq -er '.finalized[] | select(.outcome == "merged" and .protected_base and .in_delivery_set) |
    [.number, .merged_commit] | @tsv' "$run_dir/work-record.json")
  session=$(jq -er '[.session_facts[] | select(.role == "merger" and .state == "running") | .session_id] | unique |
    select(length == 1) | .[0] | strings' "$run_dir/work-record.json")
  dispatch_get "issues/$issue/results" >"$run_dir/results.json"
  tested=$(jq -er --arg session "$session" '[.checks[] | select(.when == "after_merge" and .pass_stands.answer == "yes") |
    .results[] | select(.session == $session and .verdict == "pass" and .retracted == null and .not_counted == null) |
    .commit_sha] | select(length == 1) | .[0]' "$run_dir/results.json")
  timeout 120 gh api "repos/$repo/pulls/$pull" >"$run_dir/merged-pr.json"
  head=$(jq -er --arg merged "$merged" --arg merger "$implement_app_login" '
    select(.merged and .base.ref == "main" and .merge_commit_sha == $merged and .merged_by.login == $merger) | .head.sha' \
    "$run_dir/merged-pr.json")
  timeout 120 gh api "repos/$repo/commits/$head/check-runs?check_name=gate&per_page=100" >"$run_dir/gate.json"
  jq -e --slurpfile pr "$run_dir/merged-pr.json" '
    any(.check_runs[]; .name == "gate" and .conclusion == "success" and (.completed_at | type == "string") and
      .completed_at <= $pr[0].merged_at)' "$run_dir/gate.json" >/dev/null
  [[ "$tested" == "$merged" ]] || fail "check did not run at the finalized merge commit"
  timeout 120 gh api "repos/$repo/compare/$tested...main" --jq .status >"$run_dir/tested-main-ancestry"
  [[ $(<"$run_dir/tested-main-ancestry") =~ ^(identical|ahead)$ ]] || fail "check did not run at a commit on main"
  architect_a2_main_overlay_sha "$tested" "$1" >/dev/null || return
  timeout 120 gh api "repos/$repo/contents/runs/$issue/build.txt?ref=$tested" --jq .content |
    base64 -d >"$run_dir/tested-build.txt"
  cmp "$run_dir/tested-build.txt" <(printf '%s\n' "$issue")
}

run_architect_a2() {
  local id handle name marker
  local timeout_hook=architect_a2_running_receipt_failure
  printf '%s\n' '# One delivered change' '' "Add \`runs/<issue-key>/build.txt\` with the issue key as its only line." >"$work/spec.md"
  cat >"$work/plan.md" <<'EOF'
:::plan_task{#build steps="implementer" merges="true"}
Add `runs/{{ISSUE}}/build.txt` with the issue key as its only line. Open a pull request to `main` and return its URL and head with your report.
:::
EOF
  cat >"$work/verification.md" <<'EOF'
# Verification

:::check{#file-on-main run="Read runs/{{ISSUE}}/build.txt at Dispatch's exact merged_commit." when="after_merge"}
The file holds exactly the issue key {{ISSUE}} and the result names that exact commit. Reading the file takes only a few seconds. If the rig has not released this check after the merge, wait 30 seconds and check again at the deadline.
:::
EOF
  docker exec -i "$rig_postgres_id" psql -X -U legion -d legion -v ON_ERROR_STOP=1 \
    <"$root/scripts/e2e/lib/architect-a2-audit.sql" >/dev/null
  new_run architect-a2 "$work/spec.md" "$work/plan.md" "$work/verification.md"
  dispatch_get "issues/$issue/artifacts" >"$run_dir/artifacts.json"
  for name in spec.md verification.md; do
    id=$(jq -er --arg name "$name" '.[] | select(.name == $name) | .id' "$run_dir/artifacts.json")
    architect_a2_approve "$id"
  done
  architect_a2_overlay
  marker=$(<"$run_dir/overlay-marker.txt")
  runner start >/dev/null
  until_true 600 "the architect to open one implementer handle" architect_a2_open_handle
  handle=$(<"$run_dir/implementer-handle")
  write_legion_config "$work/legion-daemon-identity.yaml" "$work/architect-a2-daemon-credential"
  if "$kit/legion" runtime resolve --config "$work/legion-daemon-identity.yaml" --handle "$handle" \
      >"$run_dir/runtime-daemon-identity.txt" 2>&1; then
    fail "Dispatch let the daemon identity resolve a runtime handle"
  fi
  grep -Fq 'Dispatch returned HTTP 403' "$run_dir/runtime-daemon-identity.txt" ||
    fail "the daemon identity control failed before Dispatch refused the handle"
  "$kit/legion" runtime resolve --config "$work/legion.yaml" --handle "$handle" >"$run_dir/runtime-resolve.txt"
  jq -eRs --arg repo "$repo" --arg base "legion/$issue.overlay" '
    (split("\n\n")[0] | split("\nCheckout: ")[1] | fromjson? | .repo == $repo and .base == $base)
  ' "$run_dir/runtime-resolve.txt" >/dev/null ||
    fail "resolved handle did not name the fixture overlay base and repository"
  jq -eRs '
    index("\n## Your work\n") as $start | $start != null and (.[$start:] | contains("e1-implementer-handle-proof"))
  ' "$run_dir/runtime-resolve.txt" >/dev/null || fail "resolved prompt lost the implementer brief"
  jq -eRs --arg marker "$marker" '($marker | length) > 0 and (contains($marker) | not)' \
    "$run_dir/runtime-resolve.txt" >/dev/null || fail "resolved prompt included the non-default role overlay"
  cp "$run_dir/architect-waits.json" "$run_dir/architect-waits-before-report.json"
  architect_a2_decision_replay
  cp "$run_dir/work-record.json" "$run_dir/work-record-before-report.json"
  daemon_state >"$run_dir/state-with-implementer.json"
  : >"$work/architect-a2-implementer-release"
  until_true 1800 "the protected merge and the second refused close" architect_a2_check_still_pending
  until_true 120 "the merger to declare its short after-merge check wait" architect_a2_merger_wait_open
  : >"$work/architect-a2-check-release"
  if ! runner watch --until 'done' --timeout 1800 >"$run_dir/done.json" 2>"$run_dir/watch-done.log"; then
    architect_a2_running_receipt_failure
    fail "the issue did not reach done (watch-done.log)"
  fi
  architect_a2_records
  architect_a2_events
  architect_a2_waits
  architect_a2_waits merger
  architect_a2_receipts "$marker"
  dispatch_human GET "issues/$issue" >"$run_dir/issue-after-receipts.json"
  jq -e --arg issue "$issue" '.key == $issue and .status == "done"' "$run_dir/issue-after-receipts.json" >/dev/null ||
    fail "the issue was no longer done after reading its receipts"
  daemon_state >"$run_dir/state-after-receipts.json"
  runner capture --label end >/dev/null
  architect_a2_events
  architect_a2_audit
  jq '[.[] | select(.type != "work.task_terminal")]' "$run_dir/snapshots/end/events.json" >"$run_dir/without-task-terminal.json"
  if architect_a2_judge "$run_dir/without-task-terminal.json" "$marker" >"$run_dir/judge-control.txt" 2>&1; then
    fail "the judge passed with the terminal event removed"
  fi
  grep -Fq 'the fixture task did not record exactly one done transition' "$run_dir/judge-control.txt" ||
    fail "the judge failed its planted control for the wrong reason (judge-control.txt)"
  architect_a2_judge "$run_dir/snapshots/end/events.json" "$marker" >"$run_dir/judge.txt"
  cat "$run_dir/judge.txt"
}
