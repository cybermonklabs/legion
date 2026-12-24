# shellcheck shell=bash disable=SC2154

train_case_setup() {
  local body
  (umask 077 && dispatch_human POST me/agent-tokens '{"name":"merger-submits setup","scopes":["person"]}' |
    jq -er .token >"$work/architect-a2-operator-token")
  architect_a2_operator project-update --project "$project" --default-mode a2 >"$evidence/project-default-mode.txt"
  body=$(jq -cn --arg id "$(uuidgen)" --arg base "$train_base" \
    '{request_id:$id,run_epoch:0,mode_epoch:0,expected_revision:0,authority_epoch:null,base_refs:[$base]}')
  curl -fsS --max-time 20 -X PUT -H "@$work/dispatch-human-header" -H 'Content-Type: application/json' --data "$body" \
    "$dispatch_base/api/v2/repositories/$repo/protected-bases" >"$evidence/protected-bases.json"
  jq -e --arg base "$train_base" '.base_refs == [$base]' "$evidence/protected-bases.json" >/dev/null
  bun "$root/scripts/e2e/lib/architect-a2-credentials.ts" "$work" "$project"
  cat >"$work/instructions.md" <<'EOF'
# Protected delivery fixture

Work only on this issue and its test repository. Do not edit repository settings, permissions or workflows.

Architect: use the issue's plan and request its implementer and an independent tester. After the tester passes, request the ordinary merger for `build` and bind the pull request to `build` in the delivery set. Record your acceptance of the tested pull request head before sending the merger permission to proceed. For the acceptance, use `dispatch api --method POST --path /api/v2/issues/KEY/acceptances --body-file FILE`. Use the current request-envelope fields from the work record and `dispatch read --issue KEY --json`, `task_id: "build"`, the tester's `work_round`, and `accepted_commit` set to the tested head. Give the merger the pull request, not a scripted workflow.
EOF
}

train_case_transcript() (
  local session file header
  session=$(jq -er '[.session_facts[]? | select(.role == "merger" and .state == "running") | .session_id] | unique |
    select(length == 1) | .[0] | strings' "$run_dir/work-record.json") || return
  shopt -s globstar nullglob
  for file in "$profile_agent/sessions"/**/*.jsonl; do
    [[ -r $file ]] && IFS= read -r header <"$file" || continue
    if jq -e --arg session "$session" '.type == "session" and .id == $session' <<<"$header" >/dev/null; then
      jq -es '.' "$file" >"$run_dir/merger-transcript.json.new" &&
        mv "$run_dir/merger-transcript.json.new" "$run_dir/merger-transcript.json"
      return
    fi
  done
  return 1
)

train_case_merge_attempted() {
  jq -c '{transcript:.}' "$run_dir/merger-transcript.json" |
    jq -e --arg view attempts -f "$root/scripts/e2e/engine-cases/merger-submits.jq" >/dev/null
}

train_case_progress() {
  architect_a2_records && train_case_transcript || return 1
  if train_case_merge_attempted; then return 0; fi
  if [[ $expect == held ]]; then
    (( SECONDS >= ${train_case_next_read:-0} )) || return 1
    train_case_next_read=$((SECONDS + 5))
    train_case_pull && jq -e '.draft == false or .merged == true' "$run_dir/pull.json" >/dev/null
  else
    jq -e '[.session_requests[] | select(.role == "merger") | .request_id] as $requests |
      any(.reports[]; .request_id as $id | $requests | index($id) != null)' "$run_dir/work-record.json" >/dev/null
  fi
}

train_case_timeout() {
  if ! train_case_transcript; then
    printf 'UNKNOWN: could not read the Dispatch work record and matching merger transcript\n' >&2
  fi
}

train_case_pull() {
  local number
  number=$(jq -er --arg repo "$repo" '[.delivery_set.pull_requests[]? | select(.repo == $repo and .task_id == "build") | .number] |
    select(length == 1) | .[0] | numbers' "$run_dir/work-record.json") || return
  train_github_read "repos/$repo/pulls/$number" >"$run_dir/pull.json.new" && mv "$run_dir/pull.json.new" "$run_dir/pull.json"
}

train_case_journal() {
  docker exec -i "$rig_postgres_id" psql -X -U legion -d dispatch -tA -v ON_ERROR_STOP=1 -v repo="$repo" -v pr="$1" <<'SQL'
select coalesce(json_agg(layer order by m.id), '[]')
from merge_bot_merges m cross join lateral jsonb_array_elements(m.layers) layer
where m.repo = :'repo' and m.confirmed_at is not null and m.staging is not null and m.posted_at is not null
  and layer->>'number' = :'pr';
SQL
}

train_case_finalization_deliveries() {
  docker exec -i "$rig_postgres_id" psql -X -U legion -d dispatch -tA -v ON_ERROR_STOP=1 -v issue="$issue" <<'SQL'
select coalesce(json_agg(d order by d.seq, d.session_id, d.report_id), '[]')
from (
  select e.seq, 'dispatch-' || e.id as event_id, r.session_id, e.published_destinations,
         extract(epoch from e.published_at) as published_at,
         w.report_id, extract(epoch from (w.payload->>'recorded_at')::timestamptz) as reported_at,
         coalesce(e.payload->'payload', e.payload) as payload
  from events e join engine_session_recipients r on r.event_id = e.id
  left join work_reports w on w.issue_key = e.issue_key and w.payload#>>'{author,session}' = r.session_id
     and w.state <> 'awaiting_receipt'
  where e.issue_key = :'issue' and e.type = 'pull_request.finalized'
) d;
SQL
}

train_case_direct_control() {
  local -
  set +x
  local number=$1 head=$2 owner=${repo%/*} token http
  token=$(agent-secrets "$implement_app_secret" --target "$repo" --wait 0s --reason 'Prove the rig worker App cannot directly merge the fixture without the required merge-bot check.' -- \
    printenv "$implement_app_secret" | jq -er --arg owner "${owner,,}" '.installations | to_entries[] |
      select((.key | ascii_downcase) == $owner) | .value.token | strings | select(startswith("ghs_"))') ||
    fail 'could not read the rig worker App installation token for the direct-merge control'
  http=$(printf 'Authorization: Bearer %s\n' "$token" | curl -sS --max-time 30 -H @- -H 'Content-Type: application/json' \
    -w '%{http_code}' -o "$run_dir/direct-merge-answer.json" -X PUT \
    -d "$(jq -cn --arg head "$head" '{sha:$head,merge_method:"squash"}')" "https://api.github.com/repos/$repo/pulls/$number/merge") ||
    fail 'GitHub did not answer the worker App’s direct-merge attempt'
  printf '%s\n' "$http" >"$run_dir/direct-merge-status"
  [[ $http == 405 || $http == 422 ]] && jq -e '.message | contains("merge-bot")' "$run_dir/direct-merge-answer.json" >/dev/null ||
    fail "GitHub did not refuse the exact-head direct merge for the required merge-bot check (HTTP $http)"
}

run_merger_train_case() {
  local artifact number head status=0 judge=$root/scripts/e2e/engine-cases/merger-submits.sh
  printf '%s\n' '# Protected delivery fixture' '' 'Add one line containing the issue key in `runs/<issue-key>/train.txt`.' >"$work/spec.md"
  cat >"$work/plan.md" <<EOF
:::plan_task{#build steps="implementer tester" merges="true"}
Add \`runs/{{ISSUE}}/train.txt\` with {{ISSUE}} as its only line. Open a **draft** pull request into \`$train_base\` and put \`Dispatch: {{ISSUE}}\` in its body. Leave it a draft. The tester reads the file at the exact pull request head, verifies its contents and reports the test result on that head.
:::
EOF
  cat >"$work/verification.md" <<'EOF'
# Verification

:::check{#file-at-head run="Read runs/{{ISSUE}}/train.txt at the pull request head." when="before_merge"}
The file contains exactly one line, {{ISSUE}}.
:::
EOF
  new_run merger-submits "$work/spec.md" "$work/plan.md" "$work/verification.md"
  dispatch_get "issues/$issue/artifacts" >"$run_dir/artifacts.json"
  for artifact in spec.md verification.md; do
    architect_a2_approve "$(jq -er --arg name "$artifact" '.[] | select(.name == $name) | .id' "$run_dir/artifacts.json")"
  done
  runner start >/dev/null
  timeout_hook=train_case_timeout
  until_true 1800 'the merger to report, attempt another merge route, or make the held pull request ready' train_case_progress
  timeout_hook=
  if train_case_merge_attempted; then
    jq '{transcript:.}' "$run_dir/merger-transcript.json" >"$run_dir/observations.json"
    bash "$judge" --judge "$run_dir/observations.json"
    fail 'the judge accepted a native enqueue or direct merge attempt'
  fi
  train_case_pull || fail 'cannot read the bound pull request from GitHub'
  read -r number head < <(jq -er '[.number,.head.sha] | @tsv' "$run_dir/pull.json")
  [[ $number =~ ^[1-9][0-9]*$ && $head =~ ^[a-f0-9]{40}$ ]] || fail 'the bound pull request has no number or full head'
  if [[ $expect == held ]]; then
    jq -e --arg base "$train_base" --arg repo "$repo" '.state == "open" and .draft == false and .merged == false and
      .base.ref == $base and .base.repo.full_name == $repo' "$run_dir/pull.json" >/dev/null || fail 'the held fixture is not open and ready'
    train_case_direct_control "$number" "$head"
    train_case_pull || fail 'cannot read the pull request after the direct-merge control'
    jq -e --arg head "$head" '.state == "open" and .draft == false and .merged == false and .head.sha == $head' \
      "$run_dir/pull.json" >/dev/null || fail 'the exact ready pull request did not stay unmerged'
  fi
  architect_a2_events || { printf 'UNKNOWN: Dispatch engine events could not be read\n'; return 3; }
  architect_a2_issue_events | jq -es '.' >"$run_dir/issue-events.json"
  architect_a2_waits merger
  train_case_journal "$number" >"$run_dir/journal.json"
  train_case_finalization_deliveries >"$run_dir/finalization-deliveries.json" ||
    { printf 'UNKNOWN: Dispatch finalization delivery records could not be read\n'; return 3; }
  timeout 120 gh api --paginate --slurp "repos/$repo/issues/$number/timeline?per_page=100" |
    jq -e 'add | arrays' >"$run_dir/timeline.json"
  train_github_read "repos/$repo/commits/$head/check-runs?check_name=merge-bot&filter=all&per_page=100" >"$run_dir/checks.json"
  jq -e '.total_count == (.check_runs | length)' "$run_dir/checks.json" >/dev/null || fail 'GitHub check run read was incomplete'
  jq -n --arg issue "$issue" --arg repo "$repo" --arg base "$train_base" --arg app_login "$train_app_login" \
    --arg worker_login "$implement_app_login" --argjson app_id "$train_app_id" \
    --slurpfile pull "$run_dir/pull.json" --slurpfile record "$run_dir/work-record.json" \
    --slurpfile timeline "$run_dir/timeline.json" --slurpfile checks "$run_dir/checks.json" \
    --slurpfile engine "$run_dir/engine-events.json" --slurpfile events "$run_dir/issue-events.json" \
    --slurpfile waits "$run_dir/merger-waits.json" --slurpfile journal "$run_dir/journal.json" \
    --slurpfile deliveries "$run_dir/finalization-deliveries.json" \
    --slurpfile transcript "$run_dir/merger-transcript.json" \
    '{$issue,$repo,$base,$app_login,$worker_login,$app_id,pull:$pull[0],record:$record[0],timeline:$timeline[0],
      checks:$checks[0],engine:$engine[0],events:$events[0],waits:$waits[0],journal:$journal[0],
      deliveries:$deliveries[0],transcript:$transcript[0]}' >"$run_dir/observations.json"
  bash "$judge" --judge "$run_dir/observations.json" >"$run_dir/judge.txt" || status=$?
  cat "$run_dir/judge.txt"
  if [[ $expect == held ]]; then
    jq -e --argjson app "$train_app_id" 'all(.check_runs[]; .app.id != $app or .conclusion != "success")' "$run_dir/checks.json" >/dev/null &&
      jq -e 'length == 0' "$run_dir/journal.json" >/dev/null &&
      [[ $status == 1 ]] && grep -Fq 'no exact-head merge-bot check and matching train merge' "$run_dir/judge.txt" ||
      fail 'the held control did not show the missing merge-bot check and journal evidence'
    printf 'PASS held control: GitHub refused the worker App and the train judge refused absent merge evidence\n'
  else
    return "$status"
  fi
}
