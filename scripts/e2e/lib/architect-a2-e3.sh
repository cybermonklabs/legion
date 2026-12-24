# shellcheck shell=bash disable=SC2154

e3_after_mode=${SINGLE_NODE_E3_AFTER_MERGE:-}
if [[ -n $e3_after_mode ]]; then
  # shellcheck source-path=SCRIPTDIR source=architect-a2-e3-after.sh
  . "$root/scripts/e2e/lib/architect-a2-e3-after.sh"
fi

architect_a2_e3_instructions() {
  mkdir -p "$work/e3-worker"
  install -m 0755 "$root/scripts/e2e/lib/architect-a2-e3-observe.sh" "$work/e3-observe"
  printf '%s\n' "$source_root" >"$work/e3-worker/source"
  printf '%s\n' "$root/scripts/e2e/lib/architect-a2-e3-dispatch.ts" >"$work/e3-worker/dispatch-helper"
  printf '%s\n' "$repo" >"$work/e3-worker/repo"
  printf '%s\n' "$dispatch_base" >"$work/e3-worker/dispatch-url"
  cat >"$work/instructions.md" <<'EOF'
# Two independently delivered changes

Use only the scratch issue's two branches, `legion/<issue-key>.left` and `legion/<issue-key>.right`, targeting `main`. Implementers must base commits on their own task branch, not the other task, and use `"base":null`. For reviewers and testers, set `"base":"main"`, pin `checkout.commit`, and leave the shared checkout at its existing HEAD.

## Architect

Use the literal task IDs `left` and `right` in each session request, binding, acceptance and terminal action. These are the plan's two task IDs. Put the actual work, checks and required fixture commands in each brief before sending the request. Do not submit a placeholder brief.

Start the left implementer first. When it reports the left pull request, bind it, start the right implementer, then start left review and test together in the shared copy at the exact left head. The right implementer must run `bash "$LEGION_E2E_RUN/e3-observe" attach right-implement` before changing the shared checkout. Wait for that marker in `e3-worker` before requesting left review and test. Do not wait for CI to start those workers. Tell the first left reviewer and tester to run `attach left-review` and `attach left-test` respectively before reading or reporting.

When the left content and review reports arrive for their first head, run `bash "$LEGION_E2E_RUN/e3-observe" accept left SHA` at that head. This records your acceptance of that task's content; it does not waive CI or the review finding. Retry a refused stale-revision write after reading the record. Wait for both reports before requesting a fresh left implementer with no `agent_key`. Give it the real gate job log link from the report and the failing checkout commit. Tell it to run `attach left-fix` before writing, and `pushed SHA` after it pushes but before it reports. Assign fresh review and test at the fixed head. Put the first reviewer report ID in the new reviewer's `inputs`; do not put the previous review head in the new brief. Accept the fixed head after review and test pass.

Bind the right pull request on its first report. Give its real reviewer `copy_key:"rig-right-review"` at the exact right head and tell it to run `attach right-review` before reviewing. Give the tester a shared copy at the exact same commit. Also request one reviewer only for the checkout mismatch control: set `work_label:"rig-mismatch"`, a distinct `copy_key:"rig-mismatch"`, the right branch as `checkout.ref`, and the original left pull request's commit as `checkout.commit`. It must not review right. When you receive `session.fact_recorded` with `checkout_mismatch`, run `bash "$LEGION_E2E_RUN/e3-observe" mismatch REQUEST_ID` for that request. Cancel only that negative-control request after observing the failed attempt; do not use it as a review or request a replacement for it.

After right review and test pass, run `bash "$LEGION_E2E_RUN/e3-observe" accept right SHA` on that original right head. Merge left first. Follow the case instructions below for the right delivery.

For each task, request its retro and merger before binding the complete delivery set again. Use the role instructions for the typed `session.fact_recorded` wait on the merger's `running` receipt; do not poll for its session or guess its address. Send the confirmed `delivery_set.record_revision` with permission to merge. Give the merger only its own post-merge check. At verified close, finish both tasks and decide all obligations.

## Workers

Use `bash "$LEGION_E2E_RUN/e3-observe"` to run the fixture commands in your brief from your assigned worktree. If the first left implementer sees `.fail-me` already on the branch, leave it there and add only the left text file. The harness uses that file to make the repository's real `gate` job fail. The fix implementer reads the job log, removes `.fail-me`, and pushes a fix to the same branch; it does not rerun the failed job.

Review the exact pinned commit. The first left review checks the whole change, including `.fail-me` against the spec. A follow-up reviewer finds the previous review report and its head X in the launch prompt's Inputs, then runs `prior REPORT_ID X` to read the incremental diff through `legion review-read`. Post the review through `review PR_NUMBER SHA "REVIEW FINDING OR VERDICT"`; this uses `legion gh` to post a comment review on the pinned commit. Then call `report` with your own verdict and the exact pull request and commit you reviewed. Do not set the review-round environment variable yourself.

Each tester runs `content left|right SHA` on its assigned revision and uses `dispatch result` to record what that content check found. Let the `report` outcome follow that independent check. If Dispatch tells you the left CI check failed, link the job log in your report separately. A failing CI check does not turn a passing content check into a failure.

Each merger waits for architect permission and verifies the required checks and the stated head. Run `merge PR_NUMBER HEAD BINDING_RECORD_REVISION` with the revision in the architect's permission message. The helper records that revision before it invokes `legion gh pr merge` at that head. Record the agreed after-merge check at Dispatch's finalized merge commit.
EOF
  if [[ $e3_after_mode != fix* ]]; then
    cat >>"$work/instructions.md" <<'EOF'

The driver updates the right branch by merging only `main` after left merges. Do not request new review, test or acceptance for that merge. Wait for Dispatch to carry the right evidence to the new head and for the new `gate` result before requesting the right merger. Give the right merger the new head.
EOF
  fi
  if [[ -n $e3_after_mode ]]; then architect_a2_e3_after_instructions; fi
}

architect_a2_e3_documents() {
  cat >"$work/spec.md" <<'EOF'
# Two unrelated text files

Add `runs/<issue-key>/left.txt` with exactly `left <issue-key>` and a newline, and independently add `runs/<issue-key>/right.txt` with exactly `right <issue-key>` and a newline. Each change delivers via its own pull request to `main`. Both must pass the repository's `gate` job; `.fail-me` is a fixture input and must not end up on `main`.
EOF
  cat >"$work/plan.md" <<'EOF'
:::plan_task{#left steps="implementer reviewer+tester" merges="true"}
Add `runs/{{ISSUE}}/left.txt` on `legion/{{ISSUE}}.left`. Open and verify the left pull request to `main`.
:::

:::plan_task{#right steps="implementer reviewer+tester" merges="true"}
Add `runs/{{ISSUE}}/right.txt` on `legion/{{ISSUE}}.right`. Open and verify the right pull request to `main`.
:::
EOF
  {
    printf '# Verification\n\n'
    local side
    for side in left right; do
      printf ':::check{#%s-ci when="before_merge" negative_control="Plant .fail-me on the candidate branch." ci_check="gate" branches="legion/{{ISSUE}}.%s"}\nThe GitHub Actions gate passes on the %s PR head.\n:::\n\n' "$side" "$side" "$side"
      printf ':::check{#%s-content run="Run the fixture content comparison at the pinned %s PR head." when="before_merge" negative_control="Compare against a wrong line; it must differ." branches="legion/{{ISSUE}}.%s"}\nThe file runs/{{ISSUE}}/%s.txt holds exactly its side and the issue key, followed by a newline.\n:::\n\n' "$side" "$side" "$side" "$side"
      printf ':::check{#%s-merged run="Read runs/{{ISSUE}}/%s.txt at the finalized merge commit." when="after_merge"}\nThe file holds exactly its side and the issue key, followed by a newline.\n:::\n' "$side" "$side"
      if [[ $side == left ]]; then printf '\n'; fi
    done
  } >"$work/verification.md"
  if [[ -n $e3_after_mode ]]; then architect_a2_e3_after_documents; fi
}

architect_a2_e3_db() {
  docker exec -i "$rig_postgres_id" psql -X -v ON_ERROR_STOP=1 -U legion -d dispatch "$@"
}

architect_a2_e3_prepare() {
  local id name side sha
  architect_a2_e3_db -q <"$root/scripts/e2e/lib/architect-a2-e3-audit.sql"
  architect_a2_e3_documents
  new_run architect-a2-e3 "$work/spec.md" "$work/plan.md" "$work/verification.md"
  dispatch_get "issues/$issue/artifacts" >"$run_dir/artifacts.json"
  for name in spec.md verification.md; do
    id=$(jq -er --arg name "$name" '.[] | select(.name == $name) | .id' "$run_dir/artifacts.json")
    architect_a2_approve "$id"
  done
  timeout 120 gh api "repos/$repo/rules/branches/main" >"$run_dir/branch-rules.json"
  jq -e '[.[] | select(.type == "required_status_checks") | .parameters.required_status_checks[].context] | unique == ["gate"]' \
    "$run_dir/branch-rules.json" >/dev/null || fail "the isolated repository does not require exactly gate on main"
  sha=$(timeout 120 gh api "repos/$repo/git/ref/heads/main" --jq .object.sha)
  printf '%s\n' "$sha" >"$run_dir/seed-base-sha"
  timeout 120 gh api "repos/$repo/git/trees/$sha" >"$run_dir/seed-tree.json"
  jq -e '.truncated == false and (.tree | length > 0 and all(.[]; .path != ".fail-me"))' \
    "$run_dir/seed-tree.json" >/dev/null || fail "the base tree is unreadable or already has the CI failure input"
  for side in left right; do
    timeout 120 gh api -X POST "repos/$repo/git/refs" -f "ref=refs/heads/legion/$issue.$side" -f "sha=$sha" >/dev/null
    runner track-branch --name "legion/$issue.$side" >/dev/null
  done
  if [[ $e3_after_mode != fix* ]]; then
    timeout 120 gh api -X PUT "repos/$repo/contents/.fail-me" -f "branch=legion/$issue.left" \
      -f 'message=Plant the CI failure input' -f "content=$(printf '%s\n' "$issue" | base64 -w0)" >"$run_dir/seed-failure.json"
  fi
  if [[ -n $e3_after_mode ]]; then architect_a2_e3_after_prepare; fi
}

architect_a2_e3_start_classifier() {
  local binary="$work/e3-merge-window" log="$evidence/logs/e3_merge_window.log"
  e3_mirror="$work/e3-origin/${repo,,}.git"
  (cd "$source_root/packages/envoy" && go build -o "$binary" ./cmd/merge-window)
  go version -m "$binary" >"$evidence/e3-merge-window-build.txt"
  mkdir -p "$(dirname "$e3_mirror")"
  timeout 120 git init --bare -q "$e3_mirror"
  MERGE_WINDOW_LISTEN=127.0.0.1:0 MERGE_WINDOW_GIT_DIR="$work/e3-classifier" MERGE_WINDOW_PARALLEL=1 \
    MERGE_WINDOW_ORIGIN="file://$work/e3-origin" start_process e3_merge_window "$binary"
  await_start e3_merge_window "$e3_merge_window_pid" 60 'the merge classifier to listen' \
    report_port "$log" '"address":"127\.0\.0\.1:'
  # shellcheck disable=SC2034
  e3_classifier_url="http://127.0.0.1:$(report_port "$log" '"address":"127\.0\.0\.1:')"
}

architect_a2_e3_refresh_graph() {
  local branch="refs/heads/legion/$issue.$1"
  timeout 120 env GIT_TERMINAL_PROMPT=0 git -C "$e3_mirror" \
    -c credential.helper= -c 'credential.https://github.com.helper=!gh auth git-credential' \
    fetch --no-tags "https://github.com/$repo.git" 'refs/heads/main:refs/heads/main' "$branch:$branch"
}

architect_a2_e3_start_webhooks() {
  mkdir -p "$evidence/webhooks"
  local log="$evidence/logs/e3_webhooks.log"
  start_process e3_webhooks bun "$root/scripts/e2e/lib/architect-a2-e3-webhooks.ts" \
    "http://$listener_host:$port_listener" "$evidence/webhooks"
  await_start e3_webhooks "$e3_webhooks_pid" 20 'the webhook hold to report its port' \
    report_port "$log" 'A2 webhook hold on 127\.0\.0\.1:'
  e3_webhook_url="http://127.0.0.1:$(report_port "$log" 'A2 webhook hold on 127\.0\.0\.1:')"
}

architect_a2_e3_attached() {
  local slot=$1 snapshot=$2 path pid dir inode
  local -a matching=()
  for path in "$work/e3-worker/$slot-"*.json; do
    [ -s "$path" ] || continue
    pid=$(jq -er '.pid | select(type == "number" and . > 1)' "$path") || return 1
    dir=$(jq -er .directory "$path") || return 1
    [ "$(readlink -e "/proc/$pid/cwd")" = "$dir" ] || continue
    inode=$(stat -Lc '%d:%i' "/proc/$pid/cwd") || continue
    jq -e --arg inode "$inode" --arg issue "$issue" --slurpfile state "$snapshot" '
      . as $p | .inode == $inode and any($state[0].engineAttempts[]; .issue == $issue and
        .requestId == $p.request and .attemptId == $p.attempt and .role == $p.role and .state == "running")
    ' "$path" >/dev/null || continue
    matching+=("$path")
  done
  [ "${#matching[@]}" = 1 ] && jq -c '. + {alive:true}' "${matching[0]}"
}

architect_a2_e3_overlap() {
  local slot probe
  local -a samples=()
  architect_a2_records && daemon_state >"$run_dir/live-state.json" || return 1
  for slot in left-review left-test right-implement; do
    probe=$(architect_a2_e3_attached "$slot" "$run_dir/live-state.json") || return 1
    samples+=("$probe")
  done
  printf '%s\n' "${samples[@]}" | jq -es --slurpfile state "$run_dir/live-state.json" --slurpfile record "$run_dir/work-record.json" \
    '{attached:., state:$state[0], record:$record[0]}' >"$run_dir/overlap.json"
}

architect_a2_e3_keyed() {
  daemon_state >"$run_dir/keyed-state.json" &&
    architect_a2_e3_attached right-review "$run_dir/keyed-state.json" >"$run_dir/keyed.json"
}

architect_a2_e3_failure() {
  local head path
  head=$(jq -er '.attached[] | select(.slot == "left-test") | .target | select(test("^[a-f0-9]{40}$"))' "$run_dir/overlap.json") || return 1
  for path in "$evidence/webhooks/held-"*.json; do
    [ -s "$path" ] || continue
    if jq -e --arg head "$head" '.head_sha == $head and .name == "gate" and .app.slug == "github-actions" and .conclusion == "failure"' "$path" >/dev/null; then
      cp "$path" "$run_dir/failed-gate.json"
      return
    fi
  done
  return 1
}

architect_a2_e3_notices() {
  architect_a2_e3_db -tAc "
    select coalesce(json_agg(n order by n.created_at),'[]') from (
      select m.id, m.target, m.author, m.body, d.session_id, d.envelope_id, d.state, d.accepted_at, d.created_at
      from messages m join message_deliveries d on d.message_id=m.id
      where m.author->>'id'='dispatch-check-states'
    ) n" >"$run_dir/notices.json.new" && mv "$run_dir/notices.json.new" "$run_dir/notices.json"
}

architect_a2_e3_has_notice() {
  local session
  architect_a2_e3_notices || return 2
  session=$(jq -er '
    (.attached[] | select(.slot == "left-test") | .request) as $request |
    .record.session_requests[] | select(.request_id == $request) | .session_id | strings
  ' "$run_dir/overlap.json") || return 2
  jq -e --arg log "$ci_log" --arg session "$session" '
    if type != "array" then error("notice source is not an array") else
      any(.[]; .session_id == $session and .target == ("session:" + $session) and
        .state == "sent" and .envelope_id != null and (.body | contains($log))) end
  ' "$run_dir/notices.json" >/dev/null
}

architect_a2_e3_handle() {
  local slot=$1 sample=$2 req attempt handle prompt
  read -r req attempt < <(jq -er --arg slot "$slot" 'select(.slot == $slot) | [.request,.attempt] | @tsv' "$sample") || return 1
  architect_a2_records || return 1
  handle=$(jq -er --arg req "$req" --arg attempt "$attempt" '.session_requests[] |
    select(.request_id == $req and .current_attempt == $attempt and .state == "open") | .runtime_handle | strings' \
    "$run_dir/work-record.json") || return 1
  prompt=$("$kit/legion" runtime resolve --config "$work/legion.yaml" --handle "$handle") || return 1
  jq -n --arg request "$req" --arg attempt "$attempt" --arg prompt "$prompt" '{request:$request,attempt:$attempt,prompt:$prompt}' \
    >"$run_dir/$slot-handle.json"
}

architect_a2_e3_number() {
  jq -er --arg side "$1" '.delivery_set.pull_requests[]? | select(.task_id == $side) | .number | numbers' "$run_dir/work-record.json"
}

architect_a2_e3_dispatch_head() {
  architect_a2_e3_db -At -v issue="$issue" -v number="$1" -v repo="${repo,,}" <<'SQL'
select head_sha from pull_request_heads where issue_key=:'issue' and lower(repo)=:'repo'
  and number=:'number' and state='open' and read_via is null;
SQL
}

architect_a2_e3_standing() {
  local side=$1 head=$2 standing=$3 label=$4 number
  architect_a2_records || return 1
  number=$(architect_a2_e3_number "$side") || return 1
  architect_a2_e3_dispatch_head "$number" >"$run_dir/$label-head" || return 1
  [ "$(<"$run_dir/$label-head")" = "$head" ] || return 1
  architect_a2_read "issues/$issue/review-standing" >"$run_dir/$label-review.json" &&
    architect_a2_read "issues/$issue/acceptance-standing" >"$run_dir/$label-acceptance.json" || return 1
  local subject=$head
  case $label in left-after) subject=$left_head ;; right-after) subject=$right_head ;; esac
  jq -ne --arg side "$side" --arg head "$head" --arg subject "$subject" --arg state "$standing" --argjson number "$number" \
    --slurpfile review "$run_dir/$label-review.json" --slurpfile accept "$run_dir/$label-acceptance.json" '
      {head:$head,review:$review[0],acceptance:$accept[0]} |
      select(any(.review[]; .standing == $state and .evidence_id != null and
        any(.reviewed[]; .number == $number and .head == $subject)) and
        any(.acceptance[]; .task_id == $side and .accepted_commit == $subject and .evidence_id != null and .standing == $state))
    ' >"$run_dir/$label.json" || return 1
  if [[ $label == right-after ]]; then
    architect_a2_e3_db -At -v issue="$issue" -v head="$head" -v from="$subject" <<'SQL' >"$run_dir/right-carry.txt"
select evidence_id from work_acceptance_receipts where issue_key=:'issue' and task_id='right'
  and standing_head=:'head' and accepted_commit=:'from' and standing='holds';
SQL
    jq -e --arg id "$(<"$run_dir/right-carry.txt")" 'any(.acceptance[]; .evidence_id == $id)' "$run_dir/$label.json" >/dev/null
  fi
}

architect_a2_e3_right_original() {
  local number
  architect_a2_records || return 1
  number=$(architect_a2_e3_number right) || return 1
  printf '%s\n' "$number" >"$work/e3-worker/right-pr-number"
  right_head=$(architect_a2_e3_dispatch_head "$number") || return 1
  [[ $right_head =~ ^[0-9a-f]{40}$ ]]
}

architect_a2_e3_merger_wait() {
  local launch request
  architect_a2_waits || return 1
  for launch in "$work/e3-worker/merger-launch-"*.json; do
    [ -s "$launch" ] || continue
    request=$(jq -er .request "$launch") || return 1
    if jq -e --arg id "$request" 'any(.[]; .state == "open" and .before_deadline and
      .ends_on == [{type:"session.fact_recorded",request_id:$id,state:"running"}])' "$run_dir/architect-waits.json" >/dev/null; then
      cp "$run_dir/architect-waits.json" "$run_dir/merger-wait-before-release.json"
      return
    fi
  done
  return 1
}

architect_a2_e3_left_landed() {
  architect_a2_records && jq -er '.finalized[] | select(.task_id == "left" and .outcome == "merged" and .protected_base) |
    .merged_commit' "$run_dir/work-record.json" >"$run_dir/left-merge-head"
}

architect_a2_e3_right_advance() {
  local number=$1
  right_updated=$(architect_a2_e3_dispatch_head "$number") &&
    [[ $right_updated =~ ^[0-9a-f]{40}$ && $right_updated != "$right_head" ]]
}

architect_a2_e3_read_merges() {
  local side number merged head
  for side in left right; do
    number=$(architect_a2_e3_number "$side")
    timeout 120 gh api "repos/$repo/pulls/$number" >"$run_dir/$side-pr.json"
    read -r merged head < <(jq -er 'select(.merged) | [.merge_commit_sha,.head.sha] | @tsv' "$run_dir/$side-pr.json")
    timeout 120 gh api "repos/$repo/compare/$merged...main" >"$run_dir/$side-main.json"
    jq -e '.status == "ahead" or .status == "identical"' "$run_dir/$side-main.json" >/dev/null
    timeout 120 gh api "repos/$repo/contents/runs/$issue/$side.txt?ref=$merged" --jq .content | base64 -d >"$run_dir/$side-merged.txt"
    cmp "$run_dir/$side-merged.txt" <(printf '%s %s\n' "$side" "$issue")
    timeout 120 gh api "repos/$repo/commits/$head/check-runs?check_name=gate&per_page=100" >"$run_dir/$side-gate.json"
    jq --slurpfile pr "$run_dir/$side-pr.json" '[.check_runs[] | select(.head_sha == $pr[0].head.sha and
      (.completed_at | type == "string") and .completed_at <= $pr[0].merged_at)]' "$run_dir/$side-gate.json" >"$run_dir/$side-gate-at-merge.json"
  done
  jq -n --slurpfile left "$run_dir/left-pr.json" --slurpfile right "$run_dir/right-pr.json" \
    '{left:$left[0],right:$right[0]}' >"$run_dir/pulls.json"
  jq -n --slurpfile left "$run_dir/left-gate-at-merge.json" --slurpfile right "$run_dir/right-gate-at-merge.json" \
    '{left:$left[0],right:$right[0]}' >"$run_dir/gates.json"
  head=$(jq -er .head.sha "$run_dir/left-pr.json")
  timeout 120 gh api "repos/$repo/compare/$left_head...$head" >"$run_dir/left-repair.json"
  jq -e '.status == "ahead" and .ahead_by > 0 and any(.files[]; .filename == ".fail-me" and .status == "removed")' \
    "$run_dir/left-repair.json" >/dev/null || fail 'the fresh fix did not remove the planted CI input'
}

architect_a2_e3_reviews() {
  local probe number id wire
  local -a proofs=()
  for probe in "$work/e3-worker/"review-*.json; do
    [ -s "$probe" ] || continue
    read -r number id < <(jq -er '[.number,.review_id] | @tsv' "$probe") || return 1
    [[ $number =~ ^[1-9][0-9]*$ && $id =~ ^[1-9][0-9]*$ ]] || return 1
    wire=$(timeout 120 gh api "repos/$repo/pulls/$number/reviews/$id") || return 1
    jq -e --argjson review "$wire" '.review_id == $review.id and .head == $review.commit_id and .login == $review.user.login' \
      "$probe" >/dev/null || return 1
    proofs+=("$probe")
  done
  architect_a2_e3_collect "${proofs[@]}" >"$run_dir/reviews.json"
}

architect_a2_e3_collect() {
  local path
  for path in "$@"; do
    [ ! -f "$path" ] || cat "$path" || return
  done | jq -s .
}

architect_a2_e3_judge() {
  local dir=$1 key file
  local -a input=()
  for key in record:work-record engine:engine-events issue_events:issue-events overlap:overlap failed:failed-gate \
    notices:notices pulls:pulls results:results recovered:recovered content:content attempts:attempts keyed:keyed \
    keyed_state:keyed-state mismatch:mismatch handles:handles gates:gates binds:bindings waits:architect-waits \
    prewait:merger-wait-before-release premerge:premerge reviews:reviews review_inputs:review-inputs standing:standing; do
    file=$dir/${key#*:}.json
    if [ -s "$file" ]; then
      input+=(--slurpfile "${key%%:*}" "$file")
    else
      input+=(--argjson "${key%%:*}" '[]')
    fi
  done
  jq -ner -L "$root/scripts/e2e/lib" --arg issue "$issue" --arg repo "$repo" --arg merger "$implement_app_login" \
    --arg reviewer "$review_app_login" "${input[@]}" -f "$root/scripts/e2e/lib/architect-a2-e3.jq"
}

architect_a2_e3_unknown() { printf 'UNKNOWN row %s: did not observe %s\n' "$row" "$what" >&2; }

architect_a2_e3_until() {
  # shellcheck disable=SC2034
  local row=$1 limit=$2 what=$3 timeout_hook=architect_a2_e3_unknown
  shift 3
  until_true "$limit" "$what" "$@"
}

run_architect_a2_e3() {
  local left_head ci_log check_run gate_status=0 right_head right_updated right_number fixed_head
  architect_a2_e3_prepare
  runner start >/dev/null
  runner watch --until-role architect --timeout 600 >/dev/null
  architect_a2_e3_until 2 1800 'the three workers running in one state snapshot' architect_a2_e3_overlap
  architect_a2_e3_until 4 600 'GitHub Actions to fail gate at the exact left head' architect_a2_e3_failure
  left_head=$(jq -er .head_sha "$run_dir/failed-gate.json")
  check_run=$(jq -er '.id | select(type == "number" and . > 0)' "$run_dir/failed-gate.json")
  ci_log=$(jq -er --arg prefix "https://github.com/$repo/" '.html_url | strings | select(startswith($prefix))' "$run_dir/failed-gate.json")
  timeout 120 gh api --allow-escape-sequences "repos/$repo/actions/jobs/$check_run/logs" >"$run_dir/failed-gate.log"
  [ -s "$run_dir/failed-gate.log" ] || fail "GitHub returned no job log for gate $check_run"
  architect_a2_e3_has_notice || gate_status=$?
  [ "$gate_status" = 1 ] || fail "held-check control did not give the expected missing tester delivery (status $gate_status)"
  cp "$run_dir/notices.json" "$run_dir/notices-with-check-held.json"
  printf '%s\n' 'FAIL as expected: no tester delivery while the gate completion webhook was held' >"$run_dir/control-held-check.txt"
  if [[ $e3_after_mode == fix* ]]; then architect_a2_e3_after_held; fi
  curl -fsS --max-time 20 -X POST "$e3_webhook_url/release/$check_run" >/dev/null
  architect_a2_e3_until 4 300 'Dispatch to deliver the gate failure to the running tester' architect_a2_e3_has_notice
  jq -ce '.attached[] | select(.slot == "left-test")' "$run_dir/overlap.json" >"$run_dir/left-test.json"
  architect_a2_e3_until 4 120 'the tester runtime handle with current inputs' architect_a2_e3_handle left-test "$run_dir/left-test.json"
  : >"$work/e3-worker/release-left"
  : >"$work/e3-worker/release-right"
  architect_a2_e3_until 2 900 'the keyed reviewer running in a distinct checkout' architect_a2_e3_keyed
  : >"$work/e3-worker/release-right-review"
  if [[ $e3_after_mode == fix* ]]; then architect_a2_e3_after_transient; fi
  architect_a2_e3_until 5 900 'left review and acceptance standing on the original head' architect_a2_e3_standing left "$left_head" holds left-before
  architect_a2_e3_until 5 900 'the original right pull request head' architect_a2_e3_right_original
  architect_a2_e3_until 5 900 'right review and acceptance standing on the original head' architect_a2_e3_standing right "$right_head" holds right-before
  timeout 120 gh api "repos/$repo/compare/$left_head...$right_head" >"$run_dir/mismatch-ancestry.json"
  jq -e '.status == "diverged"' "$run_dir/mismatch-ancestry.json" >/dev/null || fail 'the mismatch control commit is not from a divergent branch'
  architect_a2_e3_until 4 900 'the fresh fix implementer reaching its barrier' compgen -G "$work/e3-worker/left-fix-*.json"
  local -a fixes=("$work/e3-worker/left-fix-"*.json)
  [ "${#fixes[@]}" = 1 ] || fail 'more than one fix implementer reached the barrier'
  architect_a2_e3_until 4 120 'the fresh fix runtime handle with current inputs' architect_a2_e3_handle left-fix "${fixes[0]}"
  : >"$work/e3-worker/release-fix"
  if [[ $e3_after_mode == fix-no-code ]]; then
    architect_a2_e3_until 4 900 'the left fix report at the unchanged head' architect_a2_e3_after_report "$run_dir/left-fix-handle.json"
    timeout 120 gh api "repos/$repo/pulls/$(architect_a2_e3_number left)" >"$run_dir/left-pr.json"
    timeout 120 gh api "repos/$repo/pulls/$(architect_a2_e3_number right)" >"$run_dir/right-pr.json"
    architect_a2_e3_after_finish
    return
  fi
  architect_a2_e3_until 4 900 'the fresh implementer pushing a new left head' compgen -G "$work/e3-worker/left-pushed-*.json"
  fixed_head=$(jq -ser 'select(length == 1) | .[0].head | strings' "$work/e3-worker/left-pushed-"*.json)
  architect_a2_e3_refresh_graph left
  architect_a2_e3_until 5 300 'the original left review and acceptance becoming stale' architect_a2_e3_standing left "$fixed_head" stale left-after
  : >"$work/e3-worker/release-left-after"
  if [[ $e3_after_mode == carry ]]; then
    architect_a2_e3_after_ordinary
    architect_a2_e3_until 5 300 'the original right content pass before merging main' \
      architect_a2_e3_after_check right-content "$right_head" yes base-before
  fi
  architect_a2_e3_until 1 900 'the architect declaring a typed wait before the held merger launches' architect_a2_e3_merger_wait
  : >"$work/e3-worker/release-merger-launch"
  architect_a2_e3_until 1 900 'the left protected merge' architect_a2_e3_left_landed
  if [[ $e3_after_mode != fix* ]]; then
    right_number=$(architect_a2_e3_number right)
    timeout 120 gh api -X PUT "repos/$repo/pulls/$right_number/update-branch" -f "expected_head_sha=$right_head" >"$run_dir/right-update.json"
    architect_a2_e3_until 5 300 'GitHub updating the right head by a merge of main' architect_a2_e3_right_advance "$right_number"
    timeout 120 gh api "repos/$repo/git/commits/$right_updated" >"$run_dir/base-merge.json"
    architect_a2_e3_refresh_graph right
    architect_a2_e3_until 5 300 'Dispatch carrying the right review and acceptance to the base-only merge' \
      architect_a2_e3_standing right "$right_updated" holds right-after
    if [[ $e3_after_mode == carry ]]; then
      architect_a2_e3_until 5 300 'the carried right content pass on the base merge' \
        architect_a2_e3_after_check right-content "$right_updated" yes base-after
    fi
  fi
  : >"$work/e3-worker/release-right-carry"
  runner watch --until 'done' --timeout 1800 >"$run_dir/done.json"
  daemon_state >"$run_dir/attempts.json"
  runner capture --label end >/dev/null
  if [[ -n $e3_after_mode ]]; then
    architect_a2_records
    architect_a2_e3_collect "$work/e3-worker/"content-*.json >"$run_dir/content.json"
    architect_a2_e3_read_merges
    architect_a2_e3_after_finish
    return
  fi
  architect_a2_records
  architect_a2_events
  architect_a2_waits
  architect_a2_issue_events | jq -s . >"$run_dir/issue-events.json"
  architect_a2_e3_db -At -v issue="$issue" <<'SQL' >"$run_dir/bindings.json"
select coalesce(json_agg(row order by row.record_revision), '[]') from e3_delivery_bindings row where issue_key=:'issue';
SQL
  architect_a2_e3_notices
  architect_a2_e3_collect "$work/e3-worker/"prior-*.json >"$run_dir/recovered.json"
  architect_a2_e3_collect "$work/e3-worker/"review-inputs-*.json >"$run_dir/review-inputs.json"
  architect_a2_e3_collect "$work/e3-worker/"content-*.json >"$run_dir/content.json"
  architect_a2_e3_collect "$work/e3-worker/"merge-*.json >"$run_dir/premerge.json"
  architect_a2_e3_collect "$work/e3-worker/"mismatch-*.json | jq 'unique | if length == 1 then .[0] else null end' >"$run_dir/mismatch.json"
  architect_a2_e3_collect "$run_dir/left-test-handle.json" "$run_dir/left-fix-handle.json" >"$run_dir/handles.json"
  dispatch_get "issues/$issue/results" >"$run_dir/results.json"
  architect_a2_e3_reviews
  architect_a2_e3_read_merges
  jq -n --slurpfile lb "$run_dir/left-before.json" --slurpfile la "$run_dir/left-after.json" \
    --slurpfile rb "$run_dir/right-before.json" --slurpfile ra "$run_dir/right-after.json" --slurpfile merge "$run_dir/base-merge.json" \
    '{left_before:$lb[0],left_after:$la[0],right_before:$rb[0],right_after:$ra[0],base_merge:$merge[0]}' >"$run_dir/standing.json"
  architect_a2_e3_judge "$run_dir" 2>&1 | tee "$run_dir/judge.txt"
}
