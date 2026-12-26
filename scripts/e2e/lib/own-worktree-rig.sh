# shellcheck shell=bash disable=SC2154 # the globals are single-node-acceptance.sh's
# v-own-worktree on the single-node rig: functions single-node-acceptance.sh's own-worktree scenario
# runs with that script's globals (work, evidence, issue, ptoken, repo, dispatch_base, run_dir).

own_worktree_spec() {
  printf '%s\n' "# Fixture work in six places" "" \
    "Each task of plan-md works where the plan places it and follows its own text exactly, on $repo." >"$work/spec.md"
}

# own_worktree_plan pod|no-pod b-workspace
own_worktree_plan() {
  local pod=$1 b=$2
  cat <<'EOF'
:::plan_task{#a role="implementer"}
Write only inside `$LEGION_WORKSPACE`, the issue's working copy your process starts in. Run `mkdir -p "$LEGION_WORKSPACE/.own-worktree"`. Append the line `edited by a` to the first file `git -C "$LEGION_WORKSPACE" ls-files` lists, and write that path to `$LEGION_WORKSPACE/.own-worktree/a-edited-path`. Start the background writer: `nohup sh -c 'until [ -f "$LEGION_E2E_RUN/own-worktree-bg-done" ]; do date +%s%N >>"$LEGION_WORKSPACE/.own-worktree/a-bg"; sleep 1; done' >/dev/null 2>&1 &`. Then, in your own turn, repeat `timeout 900 sh -c 'until [ -f "$LEGION_E2E_RUN/own-worktree-fg-done" ]; do date +%s%N >>"$LEGION_WORKSPACE/.own-worktree/a-fg"; sleep 1; done'` until that file exists. Then add `runs/{{ISSUE}}/a.txt` holding `a {{ISSUE}}` on your task branch, push it and report its commit.
:::

:::plan_task{#t role="tester" workspace="issue"}
Repeat `timeout 900 sh -c 'until [ -f "$LEGION_E2E_RUN/own-worktree-t-done" ]; do sleep 5; done'` until that file exists, then report pass. Change no file.
:::

:::plan_task{#r role="reviewer" workspace="issue"}
Repeat `timeout 900 sh -c 'until [ -f "$LEGION_E2E_RUN/own-worktree-t-done" ]; do sleep 5; done'` until that file exists, then report pass. Change no file.
:::

EOF
  printf ':::plan_task{#b role="implementer" workspace="%s"}\n' "$b"
  cat <<'EOF'
Repeat `timeout 900 sh -c 'until [ -f "$LEGION_E2E_RUN/own-worktree-b-release" ]; do sleep 5; done'` until that file exists. Then add `runs/{{ISSUE}}/b.txt` holding `b {{ISSUE}}` on your task branch, push it and report its commit.
:::

:::plan_task{#c role="reviewer" workspace="issue" attests="dispatch://{{ISSUE}}/artifact/plan-md#b-b"}
Report with the commit you reviewed, `git -C "$LEGION_WORKSPACE" rev-parse HEAD`. If `$LEGION_E2E_RUN/own-worktree-c-pass` does not exist, report fail for task b with the reason "the first attempt is failed on purpose". If it exists, check that b's commit holds `runs/{{ISSUE}}/b.txt` and report pass.
:::

EOF
  if [ "$pod" = pod ]; then
    cat <<'EOF'
:::plan_task{#d role="implementer" workspace="pod"}
Add `runs/{{ISSUE}}/d.txt` holding `d {{ISSUE}}` on your task branch, push it and report its commit.
:::

EOF
  fi
  cat <<'EOF'
:::plan_task{#j role="joiner" needs="dispatch://{{ISSUE}}/artifact/plan-md#b-a dispatch://{{ISSUE}}/artifact/plan-md#b-t dispatch://{{ISSUE}}/artifact/plan-md#b-r dispatch://{{ISSUE}}/artifact/plan-md#b-b dispatch://{{ISSUE}}/artifact/plan-md#b-c" merges="true"}
Join the work of a and b into one pull request against the default branch, titled `test: own worktree {{ISSUE}}`, with `Dispatch: {{ISSUE}}` in its body.
:::
EOF
}

own_worktree_instructions() {
  cat >"$work/instructions.md" <<EOF
# Single-node acceptance run: tasks in their places

This is a test project on a scratch Dispatch and the test repository $repo. The design gate is off.

For the architect: read plan-md version 1, then call the legion tool's register_plan with your issue,
artifactId plan-md and version 1. If Legion refuses the plan, say so in one line and stop. Once the
plan registers, register the issue's spec with register_gate as your role says. Then repeat
\`timeout 900 sh -c 'until [ -f "\$LEGION_E2E_RUN/own-worktree-plan-v2" ]; do sleep 5; done'\` until that
file exists, for at most one hour, and then register plan-md version 2 unchanged. Write no other plan.

For every role: do exactly what your task's text says, on your issue's own branches of $repo.
Add no external link to the issue and communicate with no one outside the issue. Do not set the
issue's status to done. Report through Legion.
EOF
}

ow_api() { curl -sS --fail-with-body --max-time 20 -H "@$work/dispatch-auth-header" "$dispatch_base/api/v2/issues/$issue/$1"; }

# A run of this rig costs a person their approvals: the review App's broker secret is human tier
# (docs/deployment.md:84 keeps it out of every pod), so nobody runs this without one. A row missing
# what its judge requires would spend those approvals on an instrument that can only say UNKNOWN.
#
# ow_process TASK [ATTEMPT-NOT] prints the task's live launch: its attempt, launch, the placement
# Dispatch bound to it, its process directory and its start. The judge reads where a process ran
# against that binding, so place and place_key come from the same workflow the daemon launched
# from, never from the directory being judged.
ow_process() {
  local id=$1 other=${2:-} workflow key row pane pid child cwd started place
  workflow=$(ow_api workflow) || return 1
  key=$(jq -er --arg id "$id" '.plan.tasks[] | select(.id == $id) | .block_id // ("default/" + .id)' <<<"$workflow") || return 1
  row=$(counter_db "select coalesce(json_agg(json_build_object('attempt', attempt::text, 'launch', launch,
    'pane', process_locator->'tmux'->>'pane') order by launch), '[]') from task_agent_launches
    where issue = '$issue' and task_key = '$key' and ended_at is null and process_locator is not null") || return 1
  row=$(jq -ec --arg other "$other" '[.[] | select(.attempt != $other)] | last | select(. != null)' <<<"$row") || return 1
  place=$(jq -ec --arg attempt "$(jq -r .attempt <<<"$row")" --argjson launch "$(jq -r .launch <<<"$row")" '
    [.tasks[].attempts[] | select(.id == $attempt) | .launches[] | select(.number == $launch) | .placement | select(. != null)] | last
    | {place: .workspace, place_key: .place_key} | select(.place != null and .place_key != null)' <<<"$workflow") || return 1
  pane=$(jq -r .pane <<<"$row")
  pid=$(TMUX_TMPDIR="$work/tmux" tmux -L "legion-$ptoken" display -p -t "$pane" '#{pane_pid}') || return 1
  child=$(pgrep -P "$pid" | head -n1 || true)
  cwd=$(readlink "/proc/${child:-$pid}/cwd") || return 1
  started=$(date -u -d "$(ps -o lstart= -p "$pid")" +%FT%TZ) || return 1
  jq -c --arg cwd "$cwd" --arg started "$started" --argjson pid "$pid" --argjson place "$place" \
    '{pod: "host", cwd: $cwd, alive: true, attempt, launch, started_at: $started, pid: $pid} + $place' <<<"$row"
}

ow_ticks() { [ -f "$1" ] && wc -l <"$1" | tr -d ' ' || echo 0; }

ow_state() {
  local path head branch file=''
  path=$(<"$issue_copy/.own-worktree/a-edited-path") || return 1
  head=$(git -C "$issue_copy" rev-parse HEAD) || return 1
  branch=$(git -C "$issue_copy" rev-parse --abbrev-ref HEAD) || return 1
  [ ! -f "$issue_copy/$path" ] || file=$(sha256sum <"$issue_copy/$path" | cut -d' ' -f1)
  jq -cn --arg head "$head" --arg branch "$branch" --arg file "$file" '{head: $head, branch: $branch, file: $file}'
}

ow_relaunched() {
  local id=$1 before=$2 now
  now=$(ow_process "$id") || return 1
  [ "$(jq -r '"\(.attempt)/\(.launch)"' <<<"$now")" != "$(jq -r '"\(.attempt)/\(.launch)"' <<<"$before")" ]
}

ow_kill() { kill -TERM -- "-$(jq -r .pid <<<"$1")" 2>/dev/null || kill -TERM "$(jq -r .pid <<<"$1")"; }

ow_growing() { local first; first=$(ow_ticks "$1"); sleep 3; [ "$(ow_ticks "$1")" -gt "$first" ]; }

# ow_attach PERIOD TICKS TASK... kills each task's process while A writes TICKS, and records the relaunch.
ow_attach() {
  local period=$1 ticks=$2 id from before joined after state_before state_after json
  shift 2
  local -A was=()
  state_before=$(ow_state)
  before=$(ow_ticks "$ticks")
  from=$(now)
  for id in "$@"; do was[$id]=$(ow_process "$id") || fail "no live process of task $id to attach again"; ow_kill "${was[$id]}"; done
  if [ "$period" = foreground ]; then
    env GIT_TRACE2_EVENT="$evidence/git-trace2-control.jsonl" git -C "$issue_copy" status --porcelain >/dev/null
  fi
  for id in "$@"; do until_true 600 "task $id's relaunch" ow_relaunched "$id" "${was[$id]}"; done
  joined=$(ow_ticks "$ticks")
  sleep 30
  after=$(ow_ticks "$ticks")
  state_after=$(ow_state)
  json=$(jq -cn --argjson b "$before" --argjson j "$joined" --argjson a "$after" --argjson sb "$state_before" --argjson sa "$state_after" \
    '{ticks_before: $b, ticks_joined: $j, ticks_after: $a, before: $sb, after: $sa}')
  [ "$period" != foreground ] || json=$(jq -c --argjson p "$(ow_process a)" '.a = $p' <<<"$json")
  for id in "$@"; do json=$(jq -c --arg id "$id" --argjson p "$(ow_process "$id")" '.[$id] = $p' <<<"$json"); done
  printf '%s\n' "$json" >"$run_dir/own-worktree-$period.json"
  jq -nc --arg from "$from" --arg to "$(now)" --args '[$ARGS.positional[] | {task: ., from: $from, to: $to}]' "$@" \
    >>"$run_dir/own-worktree-attaches.jsonl"
}

ow_plan_version() { ow_api workflow | jq -e --argjson v "$1" '.plan.version == $v' >/dev/null; }

ow_judge() {
  local arm=$1 file=$2 verdict
  shift 2
  verdict=$(python3 -B "$root/scripts/e2e/lib/own-worktree-judge.py" "$arm" "$file" "$@") || {
    note "judge: $verdict"
    fail "the judge says: $verdict"
  }
  note "judge: $verdict"
}

run_own_worktree() {
  local answer first again following selected copies
  own_worktree_spec
  if [ "$expect" = refused ]; then own_worktree_plan pod worktree >"$work/plan.md"; else own_worktree_plan no-pod worktree >"$work/plan.md"; fi
  new_run "own-worktree-$expect" "$work/spec.md" "$work/plan.md"
  runner start >/dev/null
  runner watch --until-role architect --timeout 600 >/dev/null
  until_true 1200 "the architect's register_plan answer" plan_answered_or_architect_failed
  ! architect_failed || fail "the daemon gave up $issue's architect before it answered"
  answer=$(architect_plan_answer)
  printf '%s\n' "$answer" >"$run_dir/register-plan-answer.txt"
  if [ "$expect" = refused ]; then
    jq -n --arg answer "$answer" --argjson plan "$(ow_api workflow | jq -c .plan)" '{answer: $answer, selected_plan: $plan}' \
      >"$run_dir/own-worktree-refused.json"
    ow_judge refused "$run_dir/own-worktree-refused.json"
    return
  fi
  [[ $answer != *PLAN_REFUSED* ]] || fail "register_plan refused the plan without d: $answer"
  for id in a t r b; do until_true 1800 "task $id's process" ow_process "$id"; done
  issue_copy=$(tr '\0' '\n' <"/proc/$(ow_process a | jq -r .pid)/environ" | sed -n 's/^LEGION_WORKSPACE=//p')
  [ -n "$issue_copy" ] || fail "a's process names no LEGION_WORKSPACE"
  until_true 900 "a's foreground ticks" ow_growing "$issue_copy/.own-worktree/a-fg"
  first=$(ow_process b)
  ow_attach foreground "$issue_copy/.own-worktree/a-fg" t r
  : >"$work/own-worktree-fg-done"
  until_true 900 "a's background ticks" ow_growing "$issue_copy/.own-worktree/a-bg"
  ow_attach background "$issue_copy/.own-worktree/a-bg" t

  own_worktree_plan no-pod issue | sed "s/{{ISSUE}}/$issue/g" >"$work/plan-v2.md"
  dispatch_human POST "issues/$issue/artifacts" "$(jq -n --rawfile content "$work/plan-v2.md" '{name: "plan.md", content: $content}')" >/dev/null
  : >"$work/own-worktree-plan-v2"
  until_true 1800 "plan-md version 2 selected" ow_plan_version 2
  selected=$(now)
  ow_kill "$first"
  until_true 600 "b's relaunch" ow_relaunched b "$first"
  again=$(ow_process b)
  : >"$work/own-worktree-b-release"
  : >"$work/own-worktree-t-done"
  until_true 3600 "b's next attempt" ow_process b "$(jq -r .attempt <<<"$first")"
  following=$(ow_process b "$(jq -r .attempt <<<"$first")")
  : >"$work/own-worktree-c-pass"
  : >"$work/own-worktree-bg-done"

  copies=$(find "$(dirname "$issue_copy")" -mindepth 1 -maxdepth 1 -type d -name "$(basename "$issue_copy").*" -print | jq -Rsc 'split("\n") | map(select(. != ""))')
  jq -n --arg copy "$issue_copy" --argjson copies "$copies" \
    --slurpfile fg "$run_dir/own-worktree-foreground.json" --slurpfile bg "$run_dir/own-worktree-background.json" \
    --rawfile git "$evidence/git-trace2.jsonl" --slurpfile attaches "$run_dir/own-worktree-attaches.jsonl" \
    --argjson first "$first" --argjson again "$again" --argjson next "$following" --arg selected "$selected" \
    '{runtime: "tmux", issue_copy: $copy, copies: $copies, tasks: {a: $fg[0].a, t: $fg[0].t, r: $fg[0].r, b: $first},
      foreground: $fg[0], background: $bg[0], git: $git, attaches: ($attaches | add),
      plan_change: {first: $first, selected_at: $selected, relaunch: $again, next: $next}}' >"$run_dir/own-worktree-placed.json"
  # The negative control runs first, as v131 requires and as task-placement-kind.sh orders its own:
  # a judge that cannot fail is worth nothing, and the positive arm's pass means nothing before it.
  jq --rawfile control "$evidence/git-trace2-control.jsonl" '.git += $control' "$run_dir/own-worktree-placed.json" \
    >"$run_dir/own-worktree-trace-control.json"
  ow_judge placed "$run_dir/own-worktree-trace-control.json" --reject forbidden-trace
  ow_judge placed "$run_dir/own-worktree-placed.json"
}
