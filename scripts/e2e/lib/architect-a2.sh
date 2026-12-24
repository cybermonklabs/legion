# shellcheck shell=bash disable=SC2154

architect_a2_instructions() {
  cat >"$work/instructions.md" <<'EOF'
# Single-node A2 acceptance

Work only on the test issue and the branch Legion or your brief names. Make only the change the issue specifies.

Architect: request one implementer session for the plan's task, with the issue branch as its checkout ref and `legion/<issue-key>.overlay` as its checkout base. Do not include the overlay commit or its role file in the issue branch or its pull request.

Architect: after the implementer's credited report, request one tester session for the same task to test the pull request at its reported head. After the tester's credited report passes, set the delivery set to that pull request and request a retro and a merger.

Architect: after Dispatch records the protected merge, and before the merger reports, request verified close once with `dispatch work close --issue <issue-key> --result verified` and save the JSON answer it prints to `$LEGION_E2E_RUN/architect-a2-close-pending.json`. After the merger's credited report, request verified close again.

Merger: merge with your role's merge steps, then wait for `pull_request.finalized`. After the protected merge, do not run the after-merge check until the proof driver's message says it is released; end your turn. When that message arrives, run the agreed check, record its result with `dispatch result`, and report once.
EOF
}

architect_a2_documents() {
  printf '%s\n' '# One delivered change' '' "Add \`runs/<issue-key>/build.txt\` with the issue key as its only line." >"$work/spec.md"
  cat >"$work/plan.md" <<'EOF'
:::plan_task{#build steps="implementer tester" merges="true"}
Add `runs/{{ISSUE}}/build.txt` with the issue key as its only line. Open a pull request to `main` and return its URL and head with your report.
:::
EOF
  cat >"$work/verification.md" <<'EOF'
# Verification

:::check{#file-on-main run="Read runs/{{ISSUE}}/build.txt at Dispatch's exact merged_commit." when="after_merge"}
The file holds exactly the issue key {{ISSUE}} and the result names that exact commit. Reading the file takes only a few seconds.
:::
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
  mkdir -p "$work/operator-home"
  env -u AGENT_SECRETS_URL -u DISPATCH_TOKEN -u DISPATCH_TOKEN_BROKER -u DISPATCH_BROKER_TOKEN_FILE \
    -u DISPATCH_BROKER_DPOP_KEY_FILE HOME="$work/operator-home" DISPATCH_URL="$dispatch_base" \
    DISPATCH_TOKEN_FILE="$work/architect-a2-operator-token" \
    bun "$source_root/packages/envoy-client/bin/dispatch.ts" "$@"
}

architect_a2_read() {
  curl -sS --fail-with-body --max-time 20 -H "@$work/dispatch-human-header" "$dispatch_base/api/v2/$1"
}

architect_a2_approve() {
  dispatch_human POST "artifacts/$1/versions/1/reviews" '{"state":"approved"}' | jq -e '.state == "approved"' >/dev/null
}

architect_a2_setup() {
  local status tool
  for tool in uuidgen openssl base64; do command -v "$tool" >/dev/null || fail "$tool is required for architect-a2"; done
  (umask 077 && dispatch_human POST me/agent-tokens '{"name":"architect-a2 setup","scopes":["person"]}' |
    jq -er .token >"$work/architect-a2-operator-token")
  architect_a2_operator project-update --project "$project" --default-mode a2 >"$evidence/project-default-mode.txt" 2>&1 ||
    fail "could not set the rig project's default mode to a2 (project-default-mode.txt)"
  status=$(curl -sS --max-time 20 -o "$evidence/protected-bases.json" -w '%{http_code}' \
    -H "@$work/dispatch-human-header" -H 'Content-Type: application/json' -X PUT --data '{"base_refs":["main"]}' \
    "$dispatch_base/api/v2/repositories/$repo/protected-bases")
  [[ $status == 2* ]] || fail "could not set main as the protected base (HTTP $status, protected-bases.json)"
  jq -e '.base_refs | index("main") != null' "$evidence/protected-bases.json" >/dev/null ||
    fail "Dispatch did not answer main among the protected bases (protected-bases.json)"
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
  marker="a2-implementer-base-overlay-$marker"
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

architect_a2_sample_state() {
  while true; do
    "$work/legion" state --json --config "$work/legion.yaml" 2>/dev/null | jq -c --arg issue "$issue" '
      .issues[$issue].claims // {} | to_entries[] | select((.value.claim.requestId // "") != "") |
      {token: .key, role: .value.role} + (.value.claim | {requestId, runEpoch, modeEpoch, attempt, attemptState})
    ' >>"$run_dir/state-samples.jsonl" || true
    sleep 2
  done
}

architect_a2_mode() {
  local status=0
  bash "$root/scripts/e2e/engine-cases/a2-mode-probe.sh" --source "$work/legion" --config "$work/legion.yaml" \
    --issue "$issue" >"$run_dir/mode-probe.txt" 2>&1 || status=$?
  [ "$status" = 0 ] || [ "$status" = 1 ]
}

architect_a2_close_pending() {
  [ -s "$work/architect-a2-close-pending.json" ] || return 1
  architect_a2_records || return 1
  architect_a2_issue_events >"$run_dir/issue-events-pending.jsonl" || return 1
  jq -es -L "$root/scripts/e2e/lib" --arg repo "$repo" --slurpfile work "$run_dir/work-record.json" \
    --slurpfile answer "$work/architect-a2-close-pending.json" '
    include "architect-a2-close";
    pending_close_refused(.; $work[0]; $repo; $answer[0])
  ' "$run_dir/issue-events-pending.jsonl" >/dev/null
}

architect_a2_release_merger() {
  local merger body
  merger=$(jq -er '[.session_requests[] | select(.role == "merger") | .holder.session | strings] | select(length == 1) | .[0]' \
    "$run_dir/work-record.json") || fail "the work record names no one merger session (work-record.json)"
  body="The after-merge check of $issue is released: run it now at Dispatch's merged commit, record its result with \`dispatch result\`, and report once."
  dispatch_human POST "issues/$issue/messages" "$(jq -cn --arg body "$body" --arg session "$merger" \
    '{body:$body,target:("session:" + $session),delivery:"steer"}')" >/dev/null
  note "released the after-merge check to the merger, session $merger"
}

architect_a2_audit() {
  docker exec -i "$rig_postgres_id" psql -X -U legion -d legion -tA -v ON_ERROR_STOP=1 -v issue="$issue" \
    >"$run_dir/attempt-audit.json" <<'SQL'
select coalesce(json_agg(json_build_object('seq', seq, 'role', role, 'request_id', request_id, 'run_epoch', run_epoch,
  'attempt', attempt, 'state', state) order by seq), '[]')
from a2_rig_attempt_states where issue = :'issue';
SQL
}

architect_a2_judge() {
  jq -ner -L "$root/scripts/e2e/lib" --arg repo "$repo" --arg issue "$issue" --arg custodian "$2" \
    --arg overlay_base "legion/$issue.overlay" --arg overlay_marker "$3" \
    --slurpfile record "$run_dir/work-record.json" --slurpfile events "$1" \
    --slurpfile samples <(jq -s . "$run_dir/state-samples.jsonl") \
    --slurpfile audit "$run_dir/attempt-audit.json" \
    --slurpfile pending_close "$work/architect-a2-close-pending.json" \
    -f "$root/scripts/e2e/lib/architect-a2.jq"
}

architect_a2_receipts() {
  local pull merged head tested session
  read -r pull merged < <(jq -er '.finalized[] | select(.outcome == "merged" and .protected_base and .in_delivery_set) |
    [.number, .merged_commit] | @tsv' "$run_dir/work-record.json")
  session=$(jq -er '[.session_requests[] | select(.role == "merger") | .holder.session | strings] |
    select(length == 1) | .[0]' "$run_dir/work-record.json")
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
  local id name marker custodian
  architect_a2_documents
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
  start_process state_sampler architect_a2_sample_state
  runner start >/dev/null
  until_true 600 "the daemon to report the mode of $issue" architect_a2_mode
  grep -q '^PASS:' "$run_dir/mode-probe.txt" || fail "the daemon does not run $issue in mode a2: $(<"$run_dir/mode-probe.txt")"
  until_true 3600 "the protected merge and the architect's refused close for the pending check" architect_a2_close_pending
  custodian=$(jq -er '.custodian | strings' "$run_dir/work-record.json") ||
    fail "the work record names no custodian after the merge (work-record.json)"
  cp "$run_dir/work-record.json" "$run_dir/work-record-before-check.json"
  architect_a2_release_merger
  if ! runner watch --until 'done' --timeout 1800 >"$run_dir/done.json" 2>"$run_dir/watch-done.log"; then
    fail "the issue did not reach done (watch-done.log)"
  fi
  stop_pid "$state_sampler_pid"
  state_sampler_pid=
  architect_a2_records
  architect_a2_issue_events | jq -s . >"$run_dir/issue-events.json"
  architect_a2_audit
  architect_a2_receipts "$marker"
  dispatch_human GET "issues/$issue" >"$run_dir/issue-after-receipts.json"
  jq -e --arg issue "$issue" '.key == $issue and .status == "done"' "$run_dir/issue-after-receipts.json" >/dev/null ||
    fail "the issue was no longer done after reading its receipts"
  runner capture --label end >/dev/null
  jq '[.[] | select(.type != "issue.closed")]' "$run_dir/issue-events.json" >"$run_dir/without-close.json"
  if architect_a2_judge "$run_dir/without-close.json" "$custodian" "$marker" >"$run_dir/judge-control.txt" 2>&1; then
    fail "the judge passed with the issue's close event removed"
  fi
  grep -Fq "the issue did not close once through the architect's verified close on a holding basis" \
    "$run_dir/judge-control.txt" || fail "the judge failed its planted control for the wrong reason (judge-control.txt)"
  architect_a2_judge "$run_dir/issue-events.json" "$custodian" "$marker" >"$run_dir/judge.txt"
  cat "$run_dir/judge.txt"
}
