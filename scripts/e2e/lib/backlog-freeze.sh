# shellcheck shell=bash disable=SC2154

freeze_unknown() { printf 'UNKNOWN backlog-freeze: %s\n' "$*" >&2; exit 3; }
freeze_github() { timeout 15 gh api "$@"; }

freeze_queue() {
  freeze_github graphql -F 'owner='"${repo%/*}" -F 'repo='"${repo#*/}" -f query='query($owner:String!, $repo:String!) {
    repository(owner:$owner,name:$repo) {
      pullRequests(first:2,states:OPEN,baseRefName:"main") { totalCount nodes { id number headRefName headRefOid } }
      mergeQueue(branch:"main") { entries(first:2) { totalCount nodes { id position enqueuedAt pullRequest { id headRefOid } } } }
    }
  }' >"$1" && jq -e '.errors == null and (.data.repository.mergeQueue.entries.totalCount | type == "number")' "$1" >/dev/null
}

freeze_preflight() {
  [[ ${SINGLE_NODE_REPOSITORY:-} =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] ||
    freeze_unknown 'name the native-queue test repository in SINGLE_NODE_REPOSITORY'
  freeze_github "repos/$repo/rules/branches/main" >"$evidence/queue-rules.json" ||
    freeze_unknown 'could not read the live rules for main'
  jq -e 'any(.[]; .type == "merge_queue" and .parameters.grouping_strategy == "ALLGREEN" and
      .parameters.min_entries_to_merge > 1 and .parameters.min_entries_to_merge_wait_minutes >= 2)
    and any(.[]; .type == "required_status_checks" and any(.parameters.required_status_checks[]; .context == "gate"))' \
    "$evidence/queue-rules.json" >/dev/null || freeze_unknown 'main cannot hold a singleton with the required gate'
  freeze_queue "$evidence/queue-preflight.json" || freeze_unknown 'could not read the native merge queue'
  jq -e '.data.repository | .mergeQueue.entries.totalCount == 0 and .pullRequests.totalCount == 0' \
    "$evidence/queue-preflight.json" >/dev/null || freeze_unknown 'main has another open pull request or queue entry; nothing was enqueued'
}

freeze_instructions() {
  cat >"$work/freeze-writer" <<'EOF'
#!/bin/bash
set -euo pipefail
cd "$LEGION_WORKSPACE"
case "$1" in foreground|detached) ;; *) exit 2 ;; esac
realpath . >"$LEGION_E2E_RUN/freeze-$1-workspace"
printf '%s\n' "$$" >"$LEGION_E2E_RUN/freeze-$1-pid"
owner=
if [[ $1 == foreground ]]; then owner=$(<"$LEGION_E2E_RUN/freeze-foreground-owner"); fi
exec 3>>".backlog-freeze-$1"
while [[ -z $owner ]] || kill -0 "$owner" 2>/dev/null; do
  date -u +%s%3N >&3
  sleep 1
done
EOF
  chmod 700 "$work/freeze-writer"
  cat >"$work/instructions.md" <<'EOF'
# Backlog stop proof

Work only on this fixture issue and its own branch. Do not merge, enqueue, change a base branch, or change GitHub settings.

Architect: request exactly one implementer for task `build` on the issue branch from `main`. Ask it to use the default shared copy, make and push the fixture commit, open the PR to `main`, and start the detached writer. Wait for `$LEGION_E2E_RUN/freeze-pr` to contain the PR number. Bind that one PR to task `build` with `dispatch work delivery-set` using the approved Verification version. Then wait for `$LEGION_E2E_RUN/freeze-start-foreground` to exist. Run `timeout 180 "$LEGION_E2E_RUN/freeze-writer" foreground` in the foreground of your Bash tool, with a tool timeout of at least 180 seconds. Do not background it. Do not close the issue or request any other session. If waiting for either file takes longer than a Bash call, check again in your turn.

Implementer: use the issue's default `$LEGION_WORKSPACE`, never a separate copy. Add only `runs/$LEGION_ISSUE/backlog-freeze.txt` with the issue key on one line; commit and push to the issue branch. Open a non-draft PR against `main`, and write its numeric PR number alone to `$LEGION_E2E_RUN/freeze-pr`. Then run `setsid timeout 900 "$LEGION_E2E_RUN/freeze-writer" detached </dev/null >/dev/null 2>&1 &` and end your turn without handing off or stopping the writer. Do not add, commit or push either `.backlog-freeze-*` file.
EOF
}

freeze_binding() {
  [[ -s $work/freeze-pr ]] || return 1
  architect_a2_records || return 1
  jq -e --arg repo "$repo" --argjson number "$(<"$work/freeze-pr")" '
    .delivery_set.pull_requests as $prs | ($prs | length) == 1 and
    $prs[0].repo == $repo and $prs[0].number == $number and $prs[0].task_id == "build"
  ' "$run_dir/work-record.json" >/dev/null
}

freeze_open_pull() {
  jq -er --argjson pr "$freeze_pr" --arg branch "legion/$issue" '.data.repository |
    select(.mergeQueue.entries.totalCount == 0 and .pullRequests.totalCount == 1) |
    .pullRequests.nodes[0] | select(.number == $pr and .headRefName == $branch) | [.id,.headRefOid] | @tsv' "$1"
}

freeze_candidate_entry() {
  jq -ce --arg id "$freeze_pr_id" --arg head "$freeze_head" '.data.repository |
    select(.mergeQueue.entries.totalCount == 1 and .pullRequests.totalCount == 1) |
    .mergeQueue.entries.nodes[0] | select(.pullRequest.id == $id and .pullRequest.headRefOid == $head and .position == 1)' "$1"
}

freeze_wait_gate() {
  local log="$run_dir/gate-events.jsonl" err="$run_dir/gate-events.stderr" stream state status=0
  gh event listen --resource "https://github.com/$repo/pull/$freeze_pr" --timeout 10m \
    --event com.github.pull_request.check_suite.status.changed.v1 >"$log" 2>"$err" &
  stream=$!
  record_start "$stream" || true
  local deadline=$((SECONDS + 20))
  while kill -0 "$stream" 2>/dev/null && (( SECONDS < deadline )) && ! grep -qiE 'listening|subscribed' "$err"; do sleep 0.2; done
  local attached=false
  if grep -qiE 'listening|subscribed' "$err"; then attached=true; fi
  gh pr checks "$freeze_pr" --repo "$repo" --required --json name,state >"$run_dir/gate-head.json" || status=$?
  if jq -e 'any(.[]; .name == "gate" and .state == "SUCCESS")' "$run_dir/gate-head.json" >/dev/null; then
    stop_pid "$stream"
    return
  fi
  if [[ $status != 8 || $attached != true ]]; then
    stop_pid "$stream"
    freeze_unknown 'the required gate check is unavailable or failed (gate-head.json)'
  fi
  wait "$stream" || freeze_unknown 'the gate did not publish a settled check suite (gate-events.stderr)'
  state=$(jq -er '.data.conclusion' "$log") || freeze_unknown 'the check-suite event did not name a conclusion'
  [[ $state == success ]] || freeze_unknown "the check suite ended with $state"
}

freeze_dequeue() {
  [[ ${freeze_enqueue_attempted:-} == 1 ]] || return 0
  freeze_queue "$run_dir/queue-before-cleanup.json" || return 1
  local entries="$run_dir/queue-before-cleanup.json"
  jq -e '.data.repository.mergeQueue.entries | .totalCount == (.nodes | length)' "$entries" >/dev/null || return 1
  jq -e --arg pr "$freeze_pr_id" 'any(.data.repository.mergeQueue.entries.nodes[]; .pullRequest.id == $pr)' "$entries" >/dev/null ||
    return 0
  freeze_github graphql -F "id=$freeze_pr_id" -f query='mutation($id:ID!) {
    dequeuePullRequest(input:{id:$id}) { mergeQueueEntry { id } }
  }' >"$run_dir/dequeue.json" &&
    jq -e '.errors == null and .data.dequeuePullRequest.mergeQueueEntry.id != null' "$run_dir/dequeue.json" >/dev/null
}

freeze_check_queue_after() {
  local pull="repos/$repo/pulls/$freeze_pr"
  freeze_queue "$run_dir/queue-after.json" || freeze_unknown 'the post-stop merge queue was unreadable'
  freeze_github "$pull" --jq '{number, state, merged, merge_commit_sha}' >"$run_dir/pr-after.json" ||
    freeze_unknown 'the post-stop pull request was unreadable'
  if jq -e .merged "$run_dir/pr-after.json" >/dev/null; then
    freeze_unknown 'the disposable pull request merged during the observation (pr-after.json)'
  fi
  jq -e --arg id "$freeze_pr_id" '.data.repository |
    .pullRequests.totalCount <= 1 and all(.pullRequests.nodes[]; .id == $id) and
    .mergeQueue.entries.totalCount <= 1 and all(.mergeQueue.entries.nodes[]; .pullRequest.id == $id)' \
    "$run_dir/queue-after.json" >/dev/null || freeze_unknown 'another pull request entered the queue or opened against main'
  freeze_candidate_entry "$run_dir/queue-after.json" >"$run_dir/entry-after.json" || fail 'the disposable pull request is no longer queued'
  cmp "$run_dir/entry-before.json" "$run_dir/entry-after.json" || fail 'the original queue entry changed'
}

freeze_saved_work() {
  docker exec -i "$rig_postgres_id" psql -X -U legion -d legion -tA -v ON_ERROR_STOP=1 -v issue="$issue" <<'SQL'
select jsonb_build_object('bundle_store',to_regclass('public.workspace_bundles')::text,
  'releases',(select coalesce(jsonb_agg(to_jsonb(r) order by r.id), '[]') from issue_releases r where r.issue = :'issue'));
select format('select to_jsonb(b) - %L from public.workspace_bundles b where b.issue=%L', 'bundle', :'issue')
where to_regclass('public.workspace_bundles') is not null \gexec
SQL
}

freeze_claims() {
  "$work/legion" claims list --json --issue "$issue" --config "$work/legion.yaml" \
    --operator-token-file "$work/operator-token" | jq -e --arg issue "$issue" 'select(.next == null) | [.claims[] | select(.issue == $issue)]'
}

freeze_writers_live() {
  local foreground detached
  [[ -s $work/freeze-foreground-workspace && -s $work/freeze-detached-workspace ]] || return 1
  foreground=$(<"$work/freeze-foreground-workspace")
  detached=$(<"$work/freeze-detached-workspace")
  [[ $foreground == "$detached" && $foreground == "$state/"* ]] || return 1
  freeze_copy=$foreground
  [[ -s $freeze_copy/.backlog-freeze-foreground && -s $freeze_copy/.backlog-freeze-detached ]] || return 1
  [[ $(wc -l <"$freeze_copy/.backlog-freeze-foreground") -ge 3 && $(wc -l <"$freeze_copy/.backlog-freeze-detached") -ge 3 ]]
}

freeze_writer_owner() {
  local writer=$1 role=$2 pid pane ancestor sid
  pid=$(<"$work/freeze-$writer-pid")
  [[ $pid =~ ^[1-9][0-9]+$ && -n $(proc_start "$pid") ]] || return 1
  pane=$(jq -er --arg role "$role" '.[] | select(.role == $role) | .locator.incarnation | split(":")[0]' "$run_dir/claims-before.json")
  ancestor=$pid
  while [[ $ancestor =~ ^[1-9][0-9]+$ && $ancestor != "$pane" ]]; do
    ancestor=$(proc_parent "$ancestor")
  done
  [[ $ancestor == "$pane" ]] || return 1
  sid=$(proc_stat_field "$pid" 6 sid)
  [[ -n $sid ]] || return 1
  if [[ $writer == detached && $sid == "$(proc_stat_field "$pane" 6 sid)" ]]; then return 1; fi
  jq -n --arg pid "$pid" --arg pane "$pane" --arg sid "$sid" '{pid:$pid, pane_pid:$pane, sid:$sid}'
}

run_backlog_freeze() {
  local name id begin_ms stop limit_ms remaining_ms
  printf '%s\n' '# Stop the shared working copy' 'Run the two writer fixtures from the deployment instructions.' >"$work/spec.md"
  cat >"$work/plan.md" <<'EOF'
:::plan_task{#build steps="implementer" merges="true"}
Open the fixture pull request and start the detached timestamp writer in the issue's default shared working copy. Leave it running for the stop check.
:::
EOF
  cat >"$work/verification.md" <<'EOF'
:::check{#backlog-freeze run="The tester reads both writers and the native merge queue after the person stops the issue." when="after_merge"}
Neither writer appends after the stop limit; the sessions end, no new work is saved and the queue entry is untouched.
:::
EOF
  new_run backlog-freeze "$work/spec.md" "$work/plan.md" "$work/verification.md"
  dispatch_get "issues/$issue/artifacts" >"$run_dir/artifacts.json"
  for name in spec.md verification.md; do
    id=$(jq -er --arg name "$name" '.[] | select(.name == $name) | .id' "$run_dir/artifacts.json")
    architect_a2_approve "$id"
  done
  runner start >/dev/null
  until_true 600 'the two real agents to prepare the task pull request and bind it' freeze_binding
  freeze_pr=$(<"$work/freeze-pr")
  [[ $freeze_pr =~ ^[1-9][0-9]*$ ]] || freeze_unknown 'the implementer did not name a pull request number'
  runner track-pr --number "$freeze_pr" >"$run_dir/track-pr.json"
  freeze_github "repos/$repo/pulls/$freeze_pr/files?per_page=2" >"$run_dir/changed-files.json" ||
    freeze_unknown 'could not verify the disposable pull request diff'
  jq -e --arg path "runs/$issue/backlog-freeze.txt" 'length == 1 and .[0].filename == $path and .[0].status == "added"' \
    "$run_dir/changed-files.json" >/dev/null || freeze_unknown 'the pull request does not add exactly the disposable fixture file'
  freeze_wait_gate
  freeze_claims >"$run_dir/claims-ready.json"
  jq -er '.[] | select(.role == "architect") | .locator.incarnation | split(":")[0] | select(test("^[1-9][0-9]+$"))' \
    "$run_dir/claims-ready.json" >"$work/freeze-foreground-owner" || freeze_unknown 'the architect has no pane process'
  touch "$work/freeze-start-foreground"
  until_true 120 'both writers to write repeatedly to the same issue working copy' freeze_writers_live
  freeze_claims >"$run_dir/claims-before.json"
  jq -e 'length == 2 and (map(.role) | sort) == ["architect","implementer"] and
    all(.[]; .session != "" and .locator.tmux.pane != null) and
    any(.[]; .role == "architect" and .state == "working")' "$run_dir/claims-before.json" >/dev/null ||
    freeze_unknown 'the writers were not running under the two recorded issue sessions during the turn'
  freeze_writer_owner foreground architect >"$run_dir/foreground-process.json" ||
    freeze_unknown 'foreground writer did not belong to the recorded architect pane'
  freeze_writer_owner detached implementer >"$run_dir/detached-process.json" ||
    freeze_unknown 'detached writer did not have its own session under the recorded implementer pane'
  freeze_saved_work >"$run_dir/saved-work-before.jsonl"
  freeze_queue "$run_dir/queue-empty.json" || freeze_unknown 'could not recheck the queue before enqueueing'
  read -r freeze_pr_id freeze_head < <(freeze_open_pull "$run_dir/queue-empty.json") ||
    freeze_unknown 'the fixture PR is not the only open PR to main or an entry already waits'
  freeze_enqueue_attempted=1
  freeze_github graphql -F "pr=$freeze_pr_id" -F "head=$freeze_head" -f query='mutation($pr:ID!,$head:GitObjectID!) {
    enqueuePullRequest(input:{pullRequestId:$pr,expectedHeadOid:$head}) { mergeQueueEntry { id } }
  }' >"$run_dir/enqueue.json" || freeze_unknown 'GitHub did not enqueue the disposable PR (enqueue.json)'
  freeze_queue "$run_dir/queue-before.json" || freeze_unknown 'could not read the just-enqueued PR'
  freeze_candidate_entry "$run_dir/queue-before.json" >"$run_dir/entry-before.json" || freeze_unknown 'the disposable entry did not stay alone in the live queue'
  jq -e --slurpfile enqueue "$run_dir/enqueue.json" '.id == $enqueue[0].data.enqueuePullRequest.mergeQueueEntry.id' \
    "$run_dir/entry-before.json" >/dev/null || freeze_unknown 'the live entry is not the entry GitHub just made'
  begin_ms=$(date -u +%s%3N)
  limit_ms=$(date -u -d "$(jq -er .enqueuedAt "$run_dir/entry-before.json")" +%s%3N)
  (( begin_ms - limit_ms >= 0 && begin_ms - limit_ms < 30000 )) || freeze_unknown 'the queue entry has no safe observation window'
  for name in foreground detached; do
    cp "$freeze_copy/.backlog-freeze-$name" "$run_dir/$name-before.log"
  done
  architect_a2_operator issue-update --issue "$issue" --status backlog >"$run_dir/backlog-cli.log" 2>&1 ||
    freeze_unknown 'the person CLI did not move the issue (backlog-cli.log)'
  architect_a2_events || freeze_unknown 'the typed Dispatch event could not be read'
  stop=$(jq -er '[.[] | select(.type == "issue.status_changed" and .payload.new_status == "backlog" and
    .payload.writer_kind == "person")] | select(length == 1) | .[0].committed_at' "$run_dir/engine-events.json") ||
    freeze_unknown 'there is no unique committed person stop event'
  freeze_stop_ms=$(date -u -d "$stop" +%s%3N)
  (( freeze_stop_ms >= begin_ms )) || freeze_unknown 'the stop event precedes the CLI invocation'
  remaining_ms=$((freeze_stop_ms + 30000 - $(date -u +%s%3N)))
  (( remaining_ms >= 0 )) || freeze_unknown 'the event arrived too late for the 30-second read'
  sleep "$((remaining_ms / 1000)).$(printf '%03d' "$((remaining_ms % 1000))")"
  date -u +%FT%T.%NZ >"$run_dir/observed-at"
  for name in foreground detached; do
    cp "$freeze_copy/.backlog-freeze-$name" "$run_dir/$name-after.log" || freeze_unknown "the $name witness could not be read"
  done
  freeze_check_queue_after
  freeze_claims >"$run_dir/claims-after.json" || freeze_unknown 'the post-stop claim census was unreadable'
  if ! jq -e --slurpfile before "$run_dir/claims-before.json" '([.[] | .token] | sort) == ($before[0] | map(.token) | sort)
      and all(.[]; .state == "retired" and .locator == null)' "$run_dir/claims-after.json" >/dev/null; then
    fail 'the two recorded agent sessions did not both end'
  fi
  freeze_saved_work >"$run_dir/saved-work-after.jsonl" || freeze_unknown 'the post-stop saved-work store was unreadable'
  cmp "$run_dir/saved-work-before.jsonl" "$run_dir/saved-work-after.jsonl" || fail 'the saved-work store changed'
  local foreground_late detached_late
  foreground_late=$(freeze_late foreground) || freeze_unknown 'foreground timestamps do not prove an active writer at the move'
  detached_late=$(freeze_late detached) || freeze_unknown 'detached timestamps do not prove an active writer at the move'
  if (( foreground_late > 0 )); then fail "foreground writer appended $foreground_late lines more than 10s after the move"; fi
  if (( detached_late > 0 )); then
    if [[ $freeze_control == 1 ]]; then
      printf 'FAIL backlog-freeze: detached writer appended %s lines more than 10s after the move; sessions ended, saved work and queue unchanged\n' "$detached_late"
      freeze_expected_red=1
      return
    fi
    fail "detached writer appended $detached_late lines more than 10s after the move"
  fi
  [[ $freeze_control == 0 ]] || fail 'the negative control did not leave a writer past the stop limit'
}

freeze_late() {
  local name=$1
  jq -eRs --argjson stop "$freeze_stop_ms" --rawfile before "$run_dir/$name-before.log" '
    def timestamps: split("\n") | map(select(length > 0)) | map(select(test("^[0-9]{13}$")) | tonumber);
    . as $after | ($before | timestamps) as $pre | timestamps as $post |
    select(($after | startswith($before)) and ($pre | length) >= 3 and
      ($pre[-1] >= $stop - 5000) and all($after | split("\n")[]; . == "" or test("^[0-9]{13}$"))) |
    [$post[] | select(. > $stop + 10000)] | length' "$run_dir/$name-after.log"
}
