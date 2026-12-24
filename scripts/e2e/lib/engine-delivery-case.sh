# shellcheck shell=bash disable=SC2154

engine_delivery_setup() {
  [[ $train_base == main ]] || fail 'engine-delivery requires main as the protected test base'
  rig_admission_cap=2
  train_case_setup
  cp "$root/scripts/e2e/lib/engine-delivery-pane.ts" "$work/delivery.ts"
  cat >"$work/instructions.md" <<'EOF'
# Protected delivery fixture

Only use the scratch repository and issues in `$LEGION_E2E_RUN/delivery-context.json`. Never change protection, enqueue, or directly merge into main. The train discovers a non-draft PR. `bun "$LEGION_E2E_RUN/delivery.ts"` takes `bind LABEL TASK:NUMBER[:CARRIER_ISSUE] ...`, `accept LABEL TASK HEAD [ROUND]`, `close LABEL TARGET verified|cancelled [REASON]`, and `foreign-close LABEL TARGET verified`. On a revision refusal reread and retry; on a close-basis or custody refusal do not retry until directed below. A label is a lowercase word, optionally with underscores.

## Root architect

Select the two-task plan with `plan_select` before requesting work.
Set `merges: true` for each task. Left has no needs; right’s `needs` is `[{"issue_key":"CHILD","task_id":"build"}]` with the actual delivery child’s key.
Run the left implementer first and give it a named `agent_key`. It opens a draft, marks it ready, and reports pass with the exact PR and head.
Keep the PR unbound until `delivery-unbound` exists. Then request a tester of left with the implementer’s exact `agent_key` in a new session request.
This tester deliberately submits a passing attestation on its own implementation in a distinct session.
Bind the PR with `bind left left:NUMBER`; after that tester reports, accept the bound head.
Do not request an independent tester before `delivery-self` exists. Then request a fresh tester by omitting its agent key.
Tell the tester to verify the exact head and withhold its pass until `delivery-fresh_bound` exists.
Rebind the PR after requesting it, confirm the current binding, then create that marker.
The fresh tester reports pass with `attests: ["left"]` and the exact PR/head.
Wait for new obligations using the architect’s normal wait. Do not reassign the tester or use another merge route.

Do not assign any right worker until the delivery child is verified. Once `delivery-child_open` exists and the child’s `fixture-content` check holds with its open PR bound, run `close open CHILD verified`. Wait for `delivery-intermediate_ready`; run `close intermediate CHILD verified`. Once `delivery-carrier` exists, wait for `delivery-wrong_holder` and the child’s recorded defect. Run `close defect CHILD verified` while the defect alone holds close. After the reporter withdraws it, run `close verified CHILD verified`. On the distinct unfinished cancellation child, run `close cancel_unmet CANCELLATION_CHILD verified`; once `delivery-cancel_unmet` exists, run `close cancelled CANCELLATION_CHILD cancelled 'fixture cancellation'`.

Wait for `delivery-right_base` before assigning right. Its branch already starts on main with the child’s delivery.
Assign the right implementer, independent tester and ordinary merger as needed. The right change only adds right.txt and goes to main in its own PR.
Bind both left and right to their respective tasks in the latest delivery set before marking right ready and accept its tested head.
Once Dispatch records both protected merges, finish both tasks, decide their obligations and settled requests, keep both delivery members current, and run `close separate ROOT verified`.

## Delivery child architect

Select the child’s own `build` plan with `plan_select` before requesting work.
Request a build implementer and independent tester. The implementer opens a PR from `legion/CHILD.build` into the pre-created `legion/CARRIER` branch, not into main. Bind it as `bind source build:NUMBER`. The tester makes `fixture-content` hold at the exact PR head and ends its request. Only after `delivery-open` exists, merge the exact PR into its intermediate unprotected branch with ordinary GitHub merge. Keep the binding through `delivery-intermediate`. The driver then creates the carrier publication branch at the actual intermediate merge and writes its ref to `delivery-carrier-branch`. Open a draft from that ref into main with `Dispatch: CARRIER` in its body. Bind that exact PR alone as `bind carrier build:NUMBER:CARRIER`. After `delivery-carrier_accepted` exists, mark the PR ready using the worker App. Once `delivery-carrier` exists, run `foreign-close wrong_holder CHILD verified` from your own session. Then request a retro to file one fixture defect at the delivered head with `report_defect`; rebind the carrier after that request so the defect alone holds close. The retro waits to withdraw its own defect using `dispatch defect withdraw --issue CHILD --defect ID --reason 'fixture complete'` until `delivery-defect` exists. Keep the binding current and let the parent verify the child.
Once the carrier has delivered and the defect is withdrawn, mark `build` done without closing the child yourself.

## Workers

Use each branch named in the selected plan and `legion gh` for GitHub operations as the fixture worker App.
The root's output files are `runs/ISSUE/left.txt` and `runs/ISSUE/right.txt`, each with its side and issue key on one line.
The child's output is `runs/ISSUE/build.txt` with its issue key on one line.
Report the full commit and PR in structured evidence.
A tester reads the assigned exact commit, verifies the file, records the agreed check against that head if one is named, and reports the matching attestation.
Do not add or edit workflows.
EOF
}

delivery_db() {
  local db=$1
  shift
  docker exec -i "$rig_postgres_id" psql -XAt -U legion -d "$db" -v ON_ERROR_STOP=1 "$@"
}

delivery_new() {
  local label=$1 parent=${2:-} plan=${3-"$work/plan.md"} name id
  run_dir=$evidence/runs/$label
  issue=$(runner create --case "$label" --spec-file "$work/spec.md" ${parent:+--parent "$parent"} \
    ${plan:+--plan-file "$plan"} --verification-file "$work/verification.md" | jq -er .issue) || fail "no issue for $label"
  run_dirs+=("$run_dir")
  dispatch_get "issues/$issue/artifacts" >"$run_dir/artifacts.json"
  for name in spec.md verification.md; do
    id=$(jq -er --arg name "$name" '.[] | select(.name == $name) | .id' "$run_dir/artifacts.json")
    architect_a2_approve "$id"
  done
}

delivery_seed_branch() {
  local branch=$1 base
  base=$(train_github_read "repos/$repo/git/ref/heads/$train_base" | jq -er .object.sha)
  timeout 120 gh api -X POST "repos/$repo/git/refs" -f "ref=refs/heads/$branch" -f "sha=$base" >/dev/null
  runner track-branch --name "$branch" >/dev/null
}

delivery_pull_number() {
  local branch=$1
  train_github_read "repos/$repo/pulls?state=all&head=${repo%/*}:$branch&per_page=100" |
    jq -er --arg branch "$branch" '[.[] | select(.head.ref == $branch)] | select(length == 1) | .[0].number'
}

engine_delivery_root_plan() {
  jq -Rrs --arg parent "$parent" --arg need "dispatch://$child/artifact/plan-md#b-build" '
    gsub("\\{\\{ISSUE\\}\\}"; $parent) |
    sub("legion/" + $parent + "-left"; "legion/" + $parent + ".left") |
    sub("legion/" + $parent + "-right"; "legion/" + $parent + ".right") |
    gsub("implementer,reviewer,tester"; "implementer,tester") |
    sub("#right steps="; "#right needs=\"" + $need + "\" steps=")
  ' "$work/delivery-root-plan.md" >"$work/delivery-selected-plan.md"
  architect_a2_operator artifact --issue "$parent" --name plan.md --content-file "$work/delivery-selected-plan.md" \
    >"$parent_dir/plan-attachment.json"
}

engine_delivery_ordinary_accept() {
  local key=$1 number=$2 head body person
  head=$(train_github_read "repos/$repo/pulls/$number" | jq -er .head.sha)
  IFS=' ' read -r _ person <"$work/dispatch-human-header"
  [[ -n $person ]] || fail 'the scratch Dispatch assignee could not be read'
  body=$(jq -n --arg person "$person" '{assignee:$person}')
  dispatch_human PATCH "issues/$key" "$body" >/dev/null
  body=$(jq -n --arg repo "$repo" --argjson number "$number" --arg head "$head" --arg ended_at "$(now)" '
    {task:"assignee-acceptance",step:1,kind:"step",role:"acceptance",generation:1,result:"passed",
     $ended_at,$repo,pull_request:$number,end_commit:$head}')
  curl -fsS --max-time 20 -X PUT -H "@$work/dispatch-human-header" -H 'Content-Type: application/json' \
    --data "$body" "$dispatch_base/api/v2/issues/$key/steps/$(uuidgen)" >"$delivery/$key-assignee-acceptance.json"
}

delivery_seed_person_branch() {
  local ref=$1 sha=$2
  [[ $ref == "legion/$project-delivery-$run_word-"* && $sha =~ ^[0-9a-f]{40}$ ]] || fail 'invalid fixture branch or base'
  timeout 120 gh api -X POST "repos/$repo/git/refs" -f "ref=refs/heads/$ref" -f "sha=$sha" >/dev/null
  printf '%s\n' "$ref" >>"$work/delivery-owned-refs"
}

engine_delivery_remove_refs() {
  [[ -s $work/delivery-owned-refs ]] || return 0
  local ref page number actual
  while IFS= read -r ref; do
    [[ $ref == "legion/$project-delivery-$run_word-"* ]] || return 1
    page=$(train_github_read "repos/$repo/pulls?state=open&head=${repo%/*}:$ref&per_page=100") || return
    number=$(jq -er --arg ref "$ref" --arg repo "$repo" '
      arrays | map(select(.head.ref == $ref and .head.repo.full_name == $repo and .base.repo.full_name == $repo)) |
      if length == 0 then "none" elif length == 1 then .[0].number else error("multiple fixture PRs") end
    ' <<<"$page") || return
    if [[ $number != none ]]; then
      timeout 120 gh api -X PATCH "repos/$repo/pulls/$number" -f state=closed >/dev/null || return
    fi
    actual=$(train_github_read "repos/$repo/git/matching-refs/heads/$ref") || return
    if jq -e --arg ref "refs/heads/$ref" 'any(.[]; .ref == $ref)' <<<"$actual" >/dev/null; then
      timeout 120 gh api -X DELETE "repos/$repo/git/refs/heads/$ref" || return
    fi
    actual=$(train_github_read "repos/$repo/git/matching-refs/heads/$ref") || return
    jq -e --arg ref "refs/heads/$ref" 'type == "array" and all(.[]; .ref != $ref)' <<<"$actual" >/dev/null || return
  done <"$work/delivery-owned-refs"
}

delivery_group() {
  local number=$1 head=$2 after=$3
  delivery_db dispatch -v repo="$repo" -v pr="$number" -v head="$head" -v after="$after" <<'SQL'
select json_build_object('id',id,'pass_at',pass_at,'members',members,'left_out',left_out,'verdicts',verdicts)
from merge_bot_groups where repo=:'repo' and mode='land' and pass_at >= :'after'::timestamptz and exists (
  select from jsonb_array_elements(members || left_out) v where v->>'number'=:'pr' and v->>'head'=:'head')
order by judgement desc, pass_at desc, id desc limit 1;
SQL
}

delivery_events() (
  local issue=$1
  architect_a2_issue_events | jq -es --arg issue "$issue" 'map(. + {issue_key:$issue})'
)

delivery_candidate() {
  local dir=$1 key=$2 number=$3 after=$4 head
  train_github_read "repos/$repo/pulls/$number" >"$dir/pull.json" || return
  head=$(jq -er 'select(.draft == false) | .head.sha | strings' "$dir/pull.json") || return
  delivery_group "$number" "$head" "$after" >"$dir/group.json" && test -s "$dir/group.json" || return
  architect_a2_read "issues/$key/work-record" >"$dir/record.json" &&
    architect_a2_read "issues/$key/checks" >"$dir/checks-view.json" &&
    dispatch_get "issues/$key/results" >"$dir/results.json" &&
    delivery_events "$key" >"$dir/events.json"
}

delivery_snapshot() {
  local label=$1 key=$2 number=$3 after=$4
  local dir=$delivery/$label
  mkdir -p "$dir"
  until_true 900 "$label: a fresh train judgement at the exact current head" delivery_candidate "$dir" "$key" "$number" "$after"
  jq -n --slurpfile pull "$dir/pull.json" --slurpfile record "$dir/record.json" --slurpfile group "$dir/group.json" \
    --slurpfile checks "$dir/checks-view.json" --slurpfile results "$dir/results.json" --slurpfile events "$dir/events.json" \
    '{pull:$pull[0],record:$record[0],group:$group[0],checks_view:$checks[0],results:$results[0],events:$events[0]}' >"$delivery/$label.json"
}

delivery_trained() {
  local dir=$1 number=$2 mode=$3
  train_github_read "repos/$repo/pulls/$number" >"$dir/pull.json" || return
  jq -e '.merged == true' "$dir/pull.json" >/dev/null && return 0
  [[ $mode == legacy ]] && jq -e --arg head "$(jq -er .head.sha "$dir/pull.json")" --argjson number "$number" \
    'any(.left_out[]; .number == $number and .head == $head and (.reason == "issue_results_not_passed" or .own_readiness == "issue_results_not_passed"))' \
    "$dir/group.json" >/dev/null
}

delivery_merge() {
  local label=$1 key=$2 number=$3 after=$4 mode=${5:-good} head dir=$delivery/$1
  mkdir -p "$dir"
  if [[ $mode == legacy ]]; then
    delivery_snapshot "$label" "$key" "$number" "$after"
  fi
  until_true 1200 "$label: GitHub merge or planted readiness refusal" delivery_trained "$dir" "$number" "$mode"
  delivery_snapshot "$label" "$key" "$number" "$after"
  head=$(jq -er .head.sha "$dir/pull.json")
  train_case_journal "$number" >"$dir/journal.json"
  timeout 120 gh api --paginate --slurp "repos/$repo/issues/$number/timeline?per_page=100" | jq -e 'add | arrays' >"$dir/timeline.json"
  train_github_read "repos/$repo/commits/$head/check-runs?check_name=merge-bot&filter=all&per_page=100" >"$dir/checks.json"
  jq -e '.total_count == (.check_runs | length)' "$dir/checks.json" >/dev/null || fail 'incomplete GitHub check-run page'
  jq --slurpfile checks "$dir/checks.json" --slurpfile journal "$dir/journal.json" --slurpfile timeline "$dir/timeline.json" \
    '. + {checks:$checks[0],journal:$journal[0],timeline:$timeline[0]}' "$delivery/$label.json" >"$dir/complete.json"
  mv "$dir/complete.json" "$delivery/$label.json"
}

delivery_receipt() {
  local key=$1 number=$2
  architect_a2_read "issues/$key/work-record" >"$delivery/settled.json" && delivery_events "$key" >"$delivery/receipt-events.json" &&
    (local issue=$key; train_case_finalization_deliveries) >"$delivery/receipt-deliveries.json" &&
    jq -e --argjson number "$number" 'any(.finalized[]; .number == $number and .outcome == "merged" and .in_delivery_set)' "$delivery/settled.json" >/dev/null &&
    jq -e --argjson number "$number" 'any(.[]; .payload.number == $number and .payload.outcome == "merged" and
      (.published_at | type) == "number")' "$delivery/receipt-deliveries.json" >/dev/null
}

delivery_close() {
  local label=$1 key=$2 number=${3:-} dir=$delivery/$1 origin
  mkdir -p "$dir"
  until_true 900 "the recorded $label close attempt" test -s "$work/delivery-close-$label.json"
  origin=$(jq -er .origin "$work/delivery-close-$label.json")
  delivery_events "$origin" >"$dir/origin-events.json"
  delivery_events "$key" >"$dir/target-events.json"
  architect_a2_read "issues/$key/work-record" >"$dir/record.json"
  architect_a2_read "issues/$origin/work-record" >"$dir/origin-record.json"
  dispatch_get "issues/$key" >"$dir/issue.json"
  dispatch_get "issues/$key/results" >"$dir/results.json"
  delivery_db dispatch -v key="$key" >"$dir/basis.json" <<'SQL'
select coalesce((select row_to_json(b) from issue_close_basis b where issue_key=:'key'),'null'::json);
SQL
  [[ -z $number ]] || train_github_read "repos/$repo/pulls/$number" >"$dir/pull.json"
  [[ -s $dir/pull.json ]] || printf 'null\n' >"$dir/pull.json"
  jq -n --slurpfile req "$work/delivery-close-$label.json" --slurpfile issue "$dir/issue.json" \
    --slurpfile origin "$dir/origin-events.json" --slurpfile target "$dir/target-events.json" \
    --slurpfile basis "$dir/basis.json" --slurpfile record "$dir/record.json" --slurpfile pull "$dir/pull.json" \
    --slurpfile origin_record "$dir/origin-record.json" --slurpfile results "$dir/results.json" '
    $req[0] + {issue:$issue[0], record:$record[0], pull:$pull[0], events:([$origin[0][], $target[0][]] | unique_by(.issue_key,.seq)),
      basis:$basis[0],results:$results[0]} |
    .recorded_reason = ([ $origin_record[0].decisions[]? | .actions[]? |
      select(.action_id == $req[0].action.action_id) | .reason ] | first) |
    .issue.close_result = ([ $target[0][] | select(.type == "issue.status_changed") |
        (.payload.payload // .payload).reason | select(. == "close" or . == "cancelled_by_parent") ] | last |
        if . == "close" then "verified" elif . == "cancelled_by_parent" then "cancelled" else null end)
  ' >"$delivery/$label.json"
  : >"$work/delivery-$label"
}

delivery_track_pull() {
  local dir=$1 branch=$2
  until_true 900 "the pull request from $branch" delivery_pull_number "$branch" >&2
  local number
  number=$(delivery_pull_number "$branch")
  [[ -z $dir ]] || runner_in "$dir" track-pr --number "$number" >/dev/null
  printf '%s\n' "$number"
}

delivery_emit() {
  local status=0 control=${1:-}
  local -a files=()
  local label
  for label in unbound self ordinary fresh right separate child_open open intermediate carrier wrong_holder defect verified cancel_unmet cancelled; do
    [[ ! -s $delivery/$label.json ]] || files+=("$delivery/$label.json")
  done
  jq -n --arg repo "$repo" --arg base "$train_base" --arg root "$parent" --arg app_login "$train_app_login" \
    --arg worker_login "$implement_app_login" --argjson app_id "$train_app_id" --arg control "$control" '
      {$repo,$base,$root,$app_login,$worker_login,$app_id,$control,samples:{}}
    ' >"$delivery/meta"
  local file name
  {
    for file in "${files[@]}"; do
      name=${file##*/}; name=${name%.json}
      jq -c --arg key "$name" '{$key,value:.}' "$file"
    done
  } | jq -s --slurpfile meta "$delivery/meta" '$meta[0] + {samples:from_entries}' >"$delivery/observations.json"
  bash "$root/scripts/e2e/engine-cases/engine-delivery.sh" --judge "$delivery/observations.json" >"$delivery/judge.txt" || status=$?
  cat "$delivery/judge.txt"
  if [[ -n $control && $status == 1 ]] && grep -Fq "FAIL control $control:" "$delivery/judge.txt"; then
    return 0
  fi
  return "$status"
}

delivery_unknown() {
  printf 'UNKNOWN engine-delivery: did not observe %s\n' "$what" >&2
  exit 3
}

run_engine_delivery_case() {
  local control=${ENGINE_DELIVERY_CONTROL:-} parent child cancel carrier ordinary parent_dir child_dir
  local left right source_number carrier_number ordinary_number ordinary_branch carrier_branch since base status=0
  local timeout_hook=delivery_unknown
  delivery=$evidence/engine-delivery
  mkdir -p "$delivery"
  architect_a2_e3_documents
  printf '# Fixture delivery\n\nThe planned files deliver by separate protected pull requests.\n' >"$work/spec.md"
  cat >"$work/verification.md" <<'EOF'
# Verification

:::check{#fixture-content when="before_merge" run="Read the task file at the exact pull request head."}
The file contains exactly the side and issue key, followed by a newline; build.txt contains only its issue key.
:::
EOF
  delivery_new delivery-root '' ''
  parent=$issue parent_dir=$run_dir
  cp "$work/plan.md" "$work/delivery-root-plan.md"
  cat >"$work/plan.md" <<'EOF'
:::plan_task{#build steps="implementer,tester" merges="true"}
On `legion/{{ISSUE}}.build` add `runs/{{ISSUE}}/build.txt` with the issue key as the only line. Open its first pull request into the carrier branch named in the rig context. Verify its file at the tested head before attesting.
:::
EOF
  delivery_new delivery-child "$parent"
  child=$issue child_dir=$run_dir
  delivery_new delivery-cancel "$parent"
  cancel=$issue
  printf '# Verification\n\nThis fixture has no agreed checks beyond the repository rules.\n' >"$work/verification.md"
  delivery_new delivery-carrier '' ''
  carrier=$issue
  delivery_seed_branch "legion/$carrier"
  delivery_new delivery-ordinary '' ''
  ordinary=$issue
  ordinary_branch=legion/$project-delivery-$run_word-person
  base=$(train_github_read "repos/$repo/git/ref/heads/main" | jq -er .object.sha)
  delivery_seed_person_branch "$ordinary_branch" "$base"
  jq -n --arg url "$dispatch_base" --arg source "$source_root" --arg repo "$repo" --arg root "$parent" --arg child "$child" \
    --arg cancel "$cancel" --arg carrier "$carrier" --arg ordinary "$ordinary" '{$url,$source,$repo,issues:{$root,$child,$cancel,$carrier,$ordinary}}' \
    >"$work/delivery-context.json"
  engine_delivery_root_plan
  issue=$parent run_dir=$parent_dir
  since=$(now)
  delivery_seed_branch "legion/$parent.left"
  (run_dir=$child_dir; delivery_seed_branch "legion/$child.build")
  runner_in "$child_dir" start >/dev/null
  until_true 900 'the child’s own implementer request before selecting the dependent plan' delivery_child_owns_work "$child"
  runner start >/dev/null
  left=$(delivery_track_pull "$parent_dir" "legion/$parent.left")
  delivery_snapshot unbound "$parent" "$left" "$since"
  if [[ $control == unbound ]]; then delivery_emit "$control"; return; fi
  : >"$work/delivery-unbound"
  until_true 900 'the implementer’s passing report from a second session' delivery_self "$parent"
  delivery_snapshot self "$parent" "$left" "$(<"$delivery/self-since")"
  if [[ $control == self ]]; then delivery_emit "$control"; return; fi
  since=$(now)
  timeout 120 gh api -X PUT "repos/$repo/contents/runs/$ordinary/person.txt" -f "branch=$ordinary_branch" \
    -f 'message=Add ordinary fixture' -f "content=$(printf '%s\n' "$ordinary" | base64 -w0)" >"$delivery/ordinary-commit.json"
  timeout 120 gh pr create -R "$repo" --head "$ordinary_branch" --base main --draft \
    --title "Ordinary delivery $ordinary" --body "Dispatch: $ordinary" >"$delivery/ordinary-url"
  ordinary_number=$(delivery_track_pull '' "$ordinary_branch")
  engine_delivery_ordinary_accept "$ordinary" "$ordinary_number"
  timeout 120 gh pr ready "$ordinary_number" -R "$repo"
  delivery_merge ordinary "$ordinary" "$ordinary_number" "$since" "$control"
  if [[ $control == legacy ]]; then delivery_emit "$control"; return; fi
  : >"$work/delivery-self"
  delivery_merge fresh "$parent" "$left" "$since"
  until_true 300 'Dispatch to publish the matching finalization' delivery_receipt "$parent" "$left"
  jq --slurpfile rec "$delivery/settled.json" --slurpfile events "$delivery/receipt-events.json" \
    --slurpfile deliveries "$delivery/receipt-deliveries.json" '
    .record=$rec[0] | .receipt={session:.record.custodian,events:$events[0],deliveries:$deliveries[0]}
  ' "$delivery/fresh.json" >"$delivery/fresh/complete.json"
  mv "$delivery/fresh/complete.json" "$delivery/fresh.json"
  source_number=$(delivery_track_pull "$child_dir" "legion/$child.build")
  dispatch_get "issues/$child" >"$delivery/child.json"
  architect_a2_read "issues/$parent/work-record" >"$delivery/parent-while-child-open.json"
  dispatch_get "issues/$parent/artifacts/plan-md/blocks" >"$delivery/plan-before-close.json"
  jq -n --slurpfile target "$delivery/child.json" --slurpfile record "$delivery/parent-while-child-open.json" \
    --slurpfile plan "$delivery/plan-before-close.json" '{issue:$target[0],record:$record[0],plan:$plan[0]}' >"$delivery/child_open.json"
  : >"$work/delivery-child_open"
  delivery_close open "$child" "$source_number"
  if [[ $control == open ]]; then delivery_emit "$control"; return; fi
  until_true 1200 'the child PR’s intermediate merge to be recorded' delivery_finalized "$child" "$source_number" false
  : >"$work/delivery-intermediate_ready"
  delivery_close intermediate "$child" "$source_number"
  since=$(now)
  base=$(jq -er '.pull.merge_commit_sha' "$delivery/intermediate.json")
  carrier_branch=legion/$project-delivery-$run_word-carrier
  delivery_seed_person_branch "$carrier_branch" "$base"
  printf '%s\n' "$carrier_branch" >"$work/delivery-carrier-branch"
  carrier_number=$(delivery_track_pull '' "$carrier_branch")
  engine_delivery_ordinary_accept "$carrier" "$carrier_number"
  : >"$work/delivery-carrier_accepted"
  delivery_merge carrier "$carrier" "$carrier_number" "$since"
  until_true 300 'the attributed carrier finalization' delivery_finalized "$child" "$carrier_number" true
  train_github_read "repos/$repo/contents/runs/$child/build.txt?ref=$base" >"$delivery/carrier/intermediate-content.json"
  train_github_read "repos/$repo/contents/runs/$child/build.txt?ref=$(jq -er '.pull.merge_commit_sha' "$delivery/carrier.json")" \
    >"$delivery/carrier/main-content.json"
  jq --slurpfile record "$delivery/finalized.json" --slurpfile prior "$delivery/carrier/intermediate-content.json" \
    --slurpfile delivered "$delivery/carrier/main-content.json" '.record=$record[0] |
      .content={intermediate:$prior[0],main:$delivered[0]}' "$delivery/carrier.json" >"$delivery/carrier/settled.json"
  mv "$delivery/carrier/settled.json" "$delivery/carrier.json"
  : >"$work/delivery-carrier"
  delivery_close wrong_holder "$child"
  delivery_close defect "$child"
  delivery_close verified "$child"
  since=$(now)
  delivery_close cancel_unmet "$cancel"
  delivery_close cancelled "$cancel"
  delivery_seed_branch "legion/$parent.right"
  : >"$work/delivery-right_base"
  right=$(delivery_track_pull "$parent_dir" "legion/$parent.right")
  delivery_merge right "$parent" "$right" "$since"
  delivery_close separate "$parent"
  mv "$delivery/separate.json" "$delivery/separate/close.json"
  dispatch_get "issues/$parent/artifacts/plan-md/blocks" >"$delivery/separate/plan.json"
  jq --slurpfile plan "$delivery/separate/plan.json" '{close:.,record,events,plan:$plan[0]}' \
    "$delivery/separate/close.json" >"$delivery/separate.json"
  delivery_emit || status=$?
  return "$status"
}

delivery_child_owns_work() {
  architect_a2_read "issues/$1/work-record" |
    jq -e 'any(.plan.selected_tasks[]?; .task_id == "build") and
      any(.session_requests[]?; .task_id == "build" and .role == "implementer")' >/dev/null
}

delivery_self() {
  local key=$1
  architect_a2_read "issues/$key/work-record" >"$delivery/self-record.json" &&
    jq -er '[.reports[] | select(.task_id == "left" and .outcome == "pass")] as $reports |
      [$reports[] | select(.attests | index("left")) | . as $r |
        select(any($reports[]; .author.agent_key == $r.author.agent_key and .author.session != $r.author.session)) |
        .recorded_at] | first | strings' "$delivery/self-record.json" >"$delivery/self-since"
}

delivery_finalized() {
  architect_a2_read "issues/$1/work-record" >"$delivery/finalized.json" &&
    jq -e --argjson number "$2" --argjson protected "$3" 'any(.finalized[];
      .number == $number and .outcome == "merged" and .protected_base == $protected and .in_delivery_set)' "$delivery/finalized.json" >/dev/null
}
