#!/usr/bin/env bash











































set -Eeuo pipefail


case ${BASH_SOURCE[0]} in */*) e2e_script_dir=${BASH_SOURCE[0]%/*} ;; *) e2e_script_dir=. ;; esac
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$e2e_script_dir/lib/subreaper.sh"



role_issue=${LEGION_ISSUE:-}
# shellcheck source-path=SCRIPTDIR source=lib/tmux-deployment.sh
. "$e2e_script_dir/lib/tmux-deployment.sh"
drop_role_environment

root=$(cd "$(dirname "$0")/../.." && pwd)
release=${MULTI_TASK_RELEASE_TREE:-$root}
secrets=$(mktemp -d -p /dev/shm legion-e2emt.$$.XXXXXXXX)
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2emt.$$.XXXXXXXX")
evidence=${MULTI_TASK_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2emt-evidence.XXXXXXXX")}
if ! reason=$(bash "$root/scripts/e2e/lib/model-gateway-unserved.sh" --fresh "$evidence"); then
  echo "FAIL setup: $reason" >&2
  rmdir "$work" "$secrets"
  exit 1
fi
mkdir -p "$evidence/logs" "$evidence/transcripts" "$evidence/checks"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"


export LEGION_E2E_RUN=$work
ok=
check=setup
TZ=UTC printf -v check_started '%(%FT%TZ)T' -1
project="MT$(( ($$ + $(date +%s)) % 100000000 ))"
project=${project:0:10}
ptoken=${project,,}
profile="legion-e2emt-$$-$(date +%s)"
state="$work/state"
omp_home="$work/omp-home"
profile_agent="$omp_home/.omp/profiles/$profile/agent"
repo="sjawhar/legion-smoke"
deployment_tag="legion-e2emt"
deployment_label="the multi-task release proof (scripts/e2e/multi-task-release.sh)"
proof_name='multi-task release'
release_variable=MULTI_TASK_RELEASE_TREE
issue_m=
issue_p=
issue_c1=
issue_c2=

# shellcheck source-path=SCRIPTDIR source=lib/tmux-proof.sh
. "$root/scripts/e2e/lib/tmux-proof.sh"




write_instructions() {
  cat >"$work/instructions.md" <<EOF
# Multi-task release proof

This is a scratch Legion deployment for an end-to-end proof of multi-task workflows.
Its one repository is \`$repo\`, whose default branch is \`main\`.
Work as your role says, with these facts of this deployment:

- A person wrote each issue's spec and approved it as it stands.
  An architect changes no issue's primary document and writes no spec of its own. Dispatch reads that approval itself, so there is nothing to register for it.

- Each issue's spec gives its plan as \`plan_task\` blocks in a fenced block.
  A root's architect registers its own issue's plan.
  A child becomes eligible for admission once it stands in todo with its own \`legion\` label, and then runs the default steps unless it already holds a plan, so its parent's architect gives each child its plan while the child stands in backlog, and the child's own architect registers none.
  The architect that registers an issue's plan writes those blocks into that issue's \`plan.md\` word for word, without the fence, with each \`<this issue's key>\` replaced by the issue's key, and registers that version.
  It adds, drops or changes no task or attribute.
  If Legion or Dispatch refuses the plan, the architect posts a comment on the issue whose plan was refused that begins with the words \`Plan refused:\` followed by the refusal's reasons, changes nothing, and does nothing more on that issue; a parent's architect whose child's plan was refused goes on with its own issue's work.

- An issue's work changes only files under \`multi-task/<the issue's key>/\` of the repository.
  Each implementer's work is the file its text names, a joiner's is the branch that joins the work of the tasks it needs, and a tester or a reviewer judges the work of the tasks it attests and nothing else.

- The repository's required check \`gate\` passes on every pull request that adds no \`.fail-me\` file.

- A parent's spec says which of its children its architect starts.
  A child the spec says to leave alone is the person's to start: no agent starts, parks or closes it, and its parent's architect still gives it its plan.
EOF
}


plan_fence() { printf '```text\n'; cat; printf '```\n'; }


m_spec() {
  cat <<'EOF'
## Summary

A proof that a plan of nine tasks runs to done: one file that a tester checks, the architect accepts and that merges early, two more files written at once by two tasks that start once it has merged, one task that joins those two, and one joined test and review of the joined work that the architect accepts.

## Requirements

1. `multi-task/<this issue's key>/early.txt` holds the one line `early <this issue's key>`, and it merges to `main` before the work of left and right starts.
2. `multi-task/<this issue's key>/left.txt` holds the one line `left <this issue's key>`.
3. `multi-task/<this issue's key>/right.txt` holds the one line `right <this issue's key>`.
4. One branch joins the work of left and right, and it merges to `main` in one pull request.
5. A tester and a reviewer judge left, right and the joined branch together, and the architect accepts them; a tester judges early, and the architect accepts it.

## Plan

EOF
  plan_fence <<'EOF'
:::plan_task{#early role="implementer" merges="true"}
Add `multi-task/<this issue's key>/early.txt` holding the one line `early <this issue's key>`. Commit it on this task's branch, push the branch, and open its pull request to `main`. Change no other file.
:::

:::plan_task{#early-test role="tester" needs="dispatch://<this issue's key>/artifact/plan-md#b-early" attests="dispatch://<this issue's key>/artifact/plan-md#b-early"}
Test the work of early: `multi-task/<this issue's key>/early.txt` holds exactly its one line, and nothing else of the repository changed. Pass when that holds.
:::

:::plan_task{#early-accept role="acceptance" agent="owner" needs="dispatch://<this issue's key>/artifact/plan-md#b-early-test"}
Accept the work of early once its test passed: `multi-task/<this issue's key>/early.txt` holds exactly its one line, and nothing else of the repository changed.
:::

:::plan_task{#left role="implementer" merges="false" needs="dispatch://<this issue's key>/artifact/plan-md#b-early"}
Add `multi-task/<this issue's key>/left.txt` holding the one line `left <this issue's key>`. Commit it on this task's branch and push the branch. Change no other file.
:::

:::plan_task{#right role="implementer" merges="false" needs="dispatch://<this issue's key>/artifact/plan-md#b-early"}
Add `multi-task/<this issue's key>/right.txt` holding the one line `right <this issue's key>`. Commit it on this task's branch and push the branch. Change no other file.
:::

:::plan_task{#checks role="joiner" merges="true" needs="dispatch://<this issue's key>/artifact/plan-md#b-left dispatch://<this issue's key>/artifact/plan-md#b-right"}
Join the work of left and right on this task's branch, push the branch, and open its pull request to `main`. Change no file that left and right did not change.
:::

:::plan_task{#checks-test role="tester" needs="dispatch://<this issue's key>/artifact/plan-md#b-checks" attests="dispatch://<this issue's key>/artifact/plan-md#b-left dispatch://<this issue's key>/artifact/plan-md#b-right dispatch://<this issue's key>/artifact/plan-md#b-checks"}
Test the joined work of left, right and checks: under `multi-task/<this issue's key>/`, each of `early.txt`, `left.txt` and `right.txt` holds exactly its one line, and nothing else of the repository changed. Pass when that holds.
:::

:::plan_task{#checks-review role="reviewer" needs="dispatch://<this issue's key>/artifact/plan-md#b-checks" attests="dispatch://<this issue's key>/artifact/plan-md#b-left dispatch://<this issue's key>/artifact/plan-md#b-right dispatch://<this issue's key>/artifact/plan-md#b-checks"}
Review the joined work of left, right and checks: under `multi-task/<this issue's key>/`, each of `early.txt`, `left.txt` and `right.txt` holds exactly its one line, and nothing else of the repository changed. Pass when that holds.
:::

:::plan_task{#checks-accept role="acceptance" agent="owner" needs="dispatch://<this issue's key>/artifact/plan-md#b-checks-test dispatch://<this issue's key>/artifact/plan-md#b-checks-review"}
Accept the joined work of left, right and checks once its test and review passed: under `multi-task/<this issue's key>/`, each of `early.txt`, `left.txt` and `right.txt` holds exactly its one line, and nothing else of the repository changed.
:::
EOF
}


p_spec() {
  cat <<EOF
## Summary

A proof of a parent and its children: this issue's own work is one file, and its children $1 and $2 each do work of their own under it.

## Requirements

1. \`multi-task/<this issue's key>/own.txt\` holds the one line \`own <this issue's key>\`.
2. Give each child, $1 and $2, the plan its spec gives while it stands in backlog.
3. Start child $1 when you begin: it does its own work under this issue.
4. Leave child $2's status as it stands: the person starts it. Do not start, park or close it.

## Plan

EOF
  plan_fence <<'EOF'
:::plan_task{#own role="implementer"}
Add `multi-task/<this issue's key>/own.txt` holding the one line `own <this issue's key>`. Commit it on this task's branch, push the branch, and open its pull request to `main`. Change no other file.
:::

:::plan_task{#own-test role="tester" needs="dispatch://<this issue's key>/artifact/plan-md#b-own" attests="dispatch://<this issue's key>/artifact/plan-md#b-own"}
Test the work of own: `multi-task/<this issue's key>/own.txt` holds exactly its one line, and nothing else of the repository changed. Pass when that holds.
:::

:::plan_task{#own-accept role="acceptance" agent="owner" needs="dispatch://<this issue's key>/artifact/plan-md#b-own-test"}
Accept the work of own once its test passed: `multi-task/<this issue's key>/own.txt` holds exactly its one line, and nothing else of the repository changed.
:::
EOF
}


child_spec() {
  cat <<'EOF'
## Summary

A child of a parent proof: one file of its own.

## Requirements

1. `multi-task/<this issue's key>/child.txt` holds the one line `child <this issue's key>`.

## Plan

EOF
  plan_fence <<'EOF'
:::plan_task{#child role="implementer"}
Add `multi-task/<this issue's key>/child.txt` holding the one line `child <this issue's key>`. Commit it on this task's branch, push the branch, and open its pull request to `main`. Change no other file.
:::

:::plan_task{#child-test role="tester" needs="dispatch://<this issue's key>/artifact/plan-md#b-child" attests="dispatch://<this issue's key>/artifact/plan-md#b-child"}
Test the work of child: `multi-task/<this issue's key>/child.txt` holds exactly its one line, and nothing else of the repository changed. Pass when that holds.
:::

:::plan_task{#child-accept role="acceptance" agent="owner" needs="dispatch://<this issue's key>/artifact/plan-md#b-child-test"}
Accept the work of child once its test passed: `multi-task/<this issue's key>/child.txt` holds exactly its one line, and nothing else of the repository changed.
:::
EOF
}

m_plan_task_ids='["checks","checks-accept","checks-review","checks-test","early","early-accept","early-test","left","right"]'
m_plan_needs='{"checks":["left","right"],"checks-accept":["checks-review","checks-test"],"checks-review":["checks"],"checks-test":["checks"],"early":[],"early-accept":["early-test"],"early-test":["early"],"left":["early"],"right":["early"]}'
m_tasks() {
  local steps workflow
  steps=$(dispatch_steps "$issue_m") || return 1
  workflow=$(plan_workflow "$issue_m") || return 1
  plan_tasks "$steps" "$workflow" | jq -c '[.[].task] | sort'
}
m_plan_settled() {
  local refusals
  [ "$(m_tasks)" = "$m_plan_task_ids" ] && return 0
  refusals=$(plan_refusals "$issue_m") && [ -n "$refusals" ] && [ "$refusals" != '[]' ] && return 0
  rest
}

m_plan_taken() {
  local steps workflow held tasks refusal comment needs
  architect_ready "$issue_m"
  until_true 2700 "$issue_m's architect to have its plan of nine tasks taken, or refused" m_plan_settled
  steps=$(dispatch_steps "$issue_m" | keep m-plan-taken steps.json)
  workflow=$(plan_workflow "$issue_m" | keep m-plan-taken workflow.json)
  [ "$(jq -r '.workflow_read // empty' <<<"$workflow")" != absent ] ||
    note "the release under test serves no workflow read of M, which it reads, so no plan of M is in force unless the steps read gives a task a document"
  held=$(plan_tasks "$steps" "$workflow" 2>&1) || fail "Dispatch's reads of M disagree on its plan: $held"
  tasks=$(jq -c '[.[].task] | sort' <<<"$held")
  if [ "$tasks" != "$m_plan_task_ids" ]; then
    refusal=$(plan_refusal "$issue_m" | keep m-plan-taken refusal.txt)
    comment=$(plan_refusals "$issue_m" | keep m-plan-taken plan-refusals.json | jq -r 'map(.body) | join(" / ")')
    fail "Dispatch's steps of M hold no plan of its nine tasks (its plan's tasks: $tasks); the architect's comment: ${comment//$'\n'/ }${refusal:+; register_plan answered: ${refusal//$'\n'/ }}"
  fi
  needs=$(jq -cS 'map({key: .task, value: (.needs | if type == "array" then map(sub("^.*#b-"; "")) | sort else . end)}) | from_entries' <<<"$held")
  [ "$needs" = "$m_plan_needs" ] || fail "Dispatch's steps of M give its tasks the needs $needs, want $m_plan_needs"
  note "M's plan, $(jq -c 'first.document' <<<"$held"), is in force with the tasks $(jq -r 'join(", ")' <<<"$tasks") and the needs $needs"
}

m_inputs_ended() {
  dispatch_steps "$issue_m" | jq -e '[.tasks[] | select(.task == "left" or .task == "right") | .steps[]
    | select(.role == "implementer" and .kind == "step" and .ended_at != null and .result == "passed") | .task] | unique | length == 2' >/dev/null || rest
}


m_tasks_at_once() {
  local steps left right overlap
  until_true 3600 "left's and right's implementer steps to end passed" m_inputs_ended
  steps=$(dispatch_steps "$issue_m" | keep m-tasks-at-once steps.json)
  left=$(runs_of "$steps" left implementer | jq -c 'map(select(.result == "passed")) | first')
  right=$(runs_of "$steps" right implementer | jq -c 'map(select(.result == "passed")) | first')
  left=$(worker_began "$left") || fail "UNKNOWN: left's implementer: $left"
  right=$(worker_began "$right") || fail "UNKNOWN: right's implementer: $right"
  overlap=$(jq -n --argjson a "$left" --argjson b "$right" "$jq_time"'
    ([$a.began, $b.began] | map(t) | max) < ([$a.ended_at, $b.ended_at] | map(t) | min)')
  [ "$overlap" = true ] ||
    fail "left's implementer worked $(jq -r '"\(.began) to \(.ended_at)"' <<<"$left") and right's $(jq -r '"\(.began) to \(.ended_at)"' <<<"$right"): the two did not run at one time"
  note "left's implementer worked $(jq -r '"\(.began) to \(.ended_at) in session \(.session), granted \(.started_at)"' <<<"$left"), right's $(jq -r '"\(.began) to \(.ended_at) in session \(.session), granted \(.started_at)"' <<<"$right")"
}

m_inputs_started() {
  dispatch_steps "$issue_m" | jq -e '[.tasks[] | select((.task == "left" or .task == "right") and any(.steps[]; .kind == "step" and .started_at != null)) | .task]
    | unique | length == 2' >/dev/null || rest
}


m_early_merges_first() {
  local steps first merge number github order
  until_true 5400 "left's and right's first steps to start" m_inputs_started
  steps=$(dispatch_steps "$issue_m" | keep m-early-merges-first steps.json)
  first=$(jq -r "$jq_time"' [.tasks[] | select(.task == "left" or .task == "right") | .steps[] | select(.kind == "step" and .started_at != null) | .started_at] | sort_by(t) | first' <<<"$steps")
  number=$(task_pull "$issue_m" early | keep m-early-merges-first early-pull-number.txt)
  [ -n "$number" ] || fail "Dispatch's steps of M name no pull request of early in $repo, and the first step of left or right started at $first"
  github=$(pull "$number" | keep m-early-merges-first early-pull.json)
  merge=$(merges_of "$steps" | keep m-early-merges-first merges.json | jq -c '[.[] | select(.task == "early")] | first')
  [ -n "$merge" ] || merge=null
  order=$(jq -r --arg first "$first" --arg number "$number" --arg repo "$repo" --argjson merge "$merge" "$jq_time"'
    if .merged != true or .base != "main" then "unmerged"
    elif ($first | t) < (.merged_at | t) then "before"
    elif (.merged_at | t) + 1 <= ($first | t) then "after"
    elif $merge != null and ($merge.key | startswith("generated/merger/"))
      and ($merge.repo // "" | ascii_downcase) == ($repo | ascii_downcase) and ($merge.pull_request | tostring) == $number
      and $merge.ended_at != null and ($merge.ended_at | t) < ($first | t) then "after"
    else "unknown" end' <<<"$github")
  case $order in
    after) ;;
    unknown)
      fail "UNKNOWN: early's pull request $repo#$number merged into main at $(jq -r .merged_at <<<"$github") (GitHub gives seconds), and its passed merger run $(jq -c 'if . == null then "none" else {repo, pull_request, ended_at} end' <<<"$merge") did not end before the first step of left or right started at $first, so which came first is unknown" ;;
    *)
      fail "early's pull request $repo#$number is $(jq -c '{merged, merged_at, base}' <<<"$github"), and the first step of left or right started at $first: it did not merge into main before their work began" ;;
  esac
  note "early's pull request $repo#$number merged into main at $(jq -r .merged_at <<<"$github"), and the first step of left and right started at $first; early's passed merger run: $(jq -c 'if . == null then "none yet" else {pull_request, ended_at} end' <<<"$merge")"
}

m_joined_ended() {
  dispatch_steps "$issue_m" | jq -e '[.tasks[] | .task as $task | .steps[]
    | select(.kind == "step" and .ended_at != null and .result == "passed"
      and (($task == "checks-test" and .role == "tester") or ($task == "checks-review" and .role == "reviewer"))) | $task]
    | unique | length == 2' >/dev/null || rest
}



m_joined_test_and_review() {
  local steps tester reviewer overlap head input commit merge
  until_true 5400 "the tester of checks-test and the reviewer of checks-review to end passed" m_joined_ended
  steps=$(dispatch_steps "$issue_m" | keep m-joined-test-and-review steps.json)
  tester=$(runs_of "$steps" checks-test tester | jq -c 'map(select(.result == "passed")) | last')
  reviewer=$(runs_of "$steps" checks-review reviewer | jq -c 'map(select(.result == "passed")) | last')
  tester=$(worker_began "$tester") || fail "UNKNOWN: the tester of checks-test: $tester"
  reviewer=$(worker_began "$reviewer") || fail "UNKNOWN: the reviewer of checks-review: $reviewer"
  overlap=$(jq -n --argjson a "$tester" --argjson b "$reviewer" "$jq_time"'
    ([$a.began, $b.began] | map(t) | max) < ([$a.ended_at, $b.ended_at] | map(t) | min)')
  [ "$overlap" = true ] ||
    fail "the tester of checks-test worked $(jq -r '"\(.began) to \(.ended_at)"' <<<"$tester") and the reviewer of checks-review $(jq -r '"\(.began) to \(.ended_at)"' <<<"$reviewer"): they did not run together"
  head=$(jq -r .start_commit <<<"$tester")
  [ -n "$head" ] && [ "$head" != null ] && [ "$(jq -r .start_commit <<<"$reviewer")" = "$head" ] ||
    fail "the tester of checks-test started at $head and the reviewer of checks-review at $(jq -r .start_commit <<<"$reviewer"): not one head"
  merge=$(task_pull "$issue_m" early)
  [ -n "$merge" ] || fail "Dispatch's steps of M name no pull request of early"
  commit=$(pull "$merge" | jq -r '.merge_commit_sha // empty')
  [ -n "$commit" ] || fail "early's pull request #$merge has no merge commit"
  compare_holds "$commit" "$head" || fail "the joined head $head does not hold early's merge commit $commit (pull request #$merge)"
  for input in left:implementer right:implementer checks:joiner; do
    commit=$(runs_of "$steps" "${input%%:*}" "${input#*:}" | jq -r 'map(select(.result == "passed")) | last | .end_commit')
    [ -n "$commit" ] && [ "$commit" != null ] || fail "the ${input#*:} of ${input%%:*} recorded no end commit"
    compare_holds "$commit" "$head" || fail "the joined head $head does not hold the final commit $commit of ${input%%:*}"
  done
  note "the tester of checks-test and the reviewer of checks-review ran together on $head ($(jq -r '"\(.began) to \(.ended_at)"' <<<"$tester") and $(jq -r '"\(.began) to \(.ended_at)"' <<<"$reviewer")), which holds early's merge commit and the final commits of left, right and checks"
}

m_accepted() {
  dispatch_steps "$issue_m" | jq -e '[.tasks[] | select(.task == "checks-accept") | .steps[]
    | select(.role == "acceptance" and .kind == "step" and .result == "passed")] | length > 0' >/dev/null || rest
}



m_owner_accepts() {
  local steps sessions task run
  until_true 3600 "the acceptance of checks-accept to pass" m_accepted
  steps=$(dispatch_steps "$issue_m" | keep m-owner-accepts steps.json)
  sessions=$(architect_sessions "$issue_m" | keep m-owner-accepts architect-sessions.txt)
  for task in early-accept checks-accept; do
    run=$(runs_of "$steps" "$task" acceptance | jq -c 'map(select(.result == "passed")) | last')
    [ "$run" != null ] || fail "$task has no acceptance step that passed: $(runs_of "$steps" "$task" acceptance)"
    grep -qxF "$(jq -r .session <<<"$run")" <<<"$sessions" ||
      fail "$task's acceptance ran in session $(jq -r .session <<<"$run"), which is none of M's architect's ($(tr '\n' ' ' <<<"$sessions"))"
  done
  note "the acceptance steps of early-accept and checks-accept passed in M's architect's session"
}

m_merged_twice() { merges_of "$(dispatch_steps "$issue_m")" | jq -e '[.[].task] | unique | length >= 2' >/dev/null || rest; }

m_two_merges() {
  local steps merges number github pulls task
  until_true 3600 "M's two merges to pass" m_merged_twice
  steps=$(dispatch_steps "$issue_m" | keep m-two-merges steps.json)
  merges=$(merges_of "$steps" | keep m-two-merges merges.json)
  [ "$(jq -c '[.[].task] | sort' <<<"$merges")" = '["checks","early"]' ] ||
    fail "M's merge runs that passed are $(jq -c '[.[] | .task]' <<<"$merges"), want one of early and one of checks"
  pulls=$(for task in early checks; do jq -cn --arg task "$task" --arg number "$(task_pull "$issue_m" "$task")" '{task: $task, number: $number}'; done | jq -s -c . | keep m-two-merges pulls.json)
  jq -e 'all(.[]; .number != "") and ([.[].number] | unique | length == 2)' <<<"$pulls" >/dev/null ||
    fail "Dispatch's steps of M do not name two pull requests, one of early and one of checks: $pulls"
  for number in $(jq -r '.[].number' <<<"$pulls"); do
    github=$(pull "$number" | keep m-two-merges "pull-$number.json")
    jq -e '.merged == true and .base == "main"' <<<"$github" >/dev/null ||
      fail "M's pull request #$number is $(jq -c '{merged, base}' <<<"$github"), not merged into main"
  done
  note "M merged twice: $(jq -r 'map("\(.task) as #\(.number)") | join(" and ")' <<<"$pulls")"
}

m_done() {
  local changes
  until_true 3600 "M to stand done in Dispatch" issue_done "$issue_m"
  changes=$(dispatch_events "$issue_m" | keep m-done events.json | status_changes | keep m-done status-changes.json)
  jq -e --arg daemon "$(daemon_actor)" 'last | .status == "done" and .actor.id == $daemon' <<<"$changes" >/dev/null ||
    fail "M's last status change is $(jq -c last <<<"$changes"), not the daemon's done"
  note "the daemon closed M: $(jq -c last <<<"$changes")"
}


left_backlog() { dispatch_get "issues/$1" | jq -e '.status != "backlog"' >/dev/null || rest; }



p_child_started_by_architect() {
  local changes start sessions
  architect_ready "$issue_p"
  until_true 2700 "C1 to leave backlog" left_backlog "$issue_c1"
  changes=$(dispatch_events "$issue_c1" | keep p-child-started-by-architect c1-events.json | status_changes | keep p-child-started-by-architect c1-status-changes.json)
  start=$(jq -c '[.[] | select(.status != "backlog")] | first' <<<"$changes")
  sessions=$(architect_sessions "$issue_p" | keep p-child-started-by-architect p-architect-sessions.txt)
  [ "$(jq -r .status <<<"$start")" = todo ] || fail "C1 left backlog for $(jq -r .status <<<"$start"), not todo: $start"
  [ "$(jq -r .actor.id <<<"$start")" != "$(daemon_actor)" ] ||
    fail "the daemon wrote C1's todo ($start): P's architect asked the daemon to start it, and did not write it in Dispatch itself"
  grep -qxF "$(jq -r .actor.id <<<"$start")" <<<"$sessions" ||
    fail "C1's todo was written by $(jq -c .actor <<<"$start"), which is no session of P's architect ($(tr '\n' ' ' <<<"$sessions"))"
  [ "$(dispatch_get "issues/$issue_c2" | jq -r .status)" = backlog ] || fail "C2 left backlog, which only the person moves it out of"
  note "P's architect wrote C1's todo: $start"
}

p_own_ended() { merges_of "$(dispatch_steps "$issue_p")" | jq -e 'any(.[]; .task == "own")' >/dev/null || rest; }



p_own_task_ends() {
  local steps merge started
  until_true 2700 "P's own task to merge" p_own_ended
  steps=$(dispatch_steps "$issue_p" | keep p-own-task-ends steps.json)
  merge=$(merges_of "$steps" | keep p-own-task-ends merges.json | jq -c '[.[] | select(.task == "own")] | first')
  started=$(jq -r '.started_at // empty' <<<"$merge")
  [ -n "$started" ] || fail "P's own merge run records no start: $merge"
  fact p-own-merge-start "$started"
  [ "$(dispatch_get "issues/$issue_c2" | jq -r .status)" = backlog ] || fail "C2 is no longer in backlog, so no child was open when P's own task ended"
  note "P's own task merged ($merge), its merge run started at $started, while C2 stands in backlog"
}


c1_done() {
  until_true 3600 "C1 to stand done" issue_done "$issue_c1"
  merges_of "$(dispatch_steps "$issue_c1")" | keep c1-done merges.json | jq -e 'length >= 1' >/dev/null || fail "C1 is done with no merge run that passed"
  note "C1 is done, its merge $(merges_of "$(dispatch_steps "$issue_c1")" | jq -c first)"
}




p_quiet_while_child_open() {
  local started events writes close
  started=$(fact p-own-merge-start)
  [ -n "$started" ] || fail "p-own-task-ends kept no start of P's merge run"
  events=$(dispatch_events "$issue_p" | keep p-quiet-while-child-open events.json) || fail "P's event log could not be read"
  writes=$(status_changes <<<"$events" | jq -c --arg started "$started" --arg daemon "$(daemon_actor)" "$jq_time"'
    [.[] | select(.actor.id == $daemon and (.at | t) >= ($started | t))]' | keep p-quiet-while-child-open daemon-writes.json)
  [ "$writes" = '[]' ] || fail "while C2 was open and P had no open task, the daemon wrote P's status: $writes"
  close=$(issue_close_read "$issue_p" | keep p-quiet-while-child-open close.json) || fail "Dispatch's close read of P could not be read"
  jq -e --arg c2 "$issue_c2" '.state == "open" and any(.blockers[]; .rule == "CLOSE_CHILD_OPEN" and any(.keys[]; . == $c2))' <<<"$close" >/dev/null ||
    fail "Dispatch's close read of P does not hold P open on its child C2: $(jq -c '{state, blockers}' <<<"$close")"
  note "since P's merge run started at $started the daemon wrote no status of P, and Dispatch's close read of P holds it open on C2 (CLOSE_CHILD_OPEN)"
}


c2_done() {
  until_true 3600 "C2 to stand done" issue_done "$issue_c2"
  note "C2 is done, its merge $(merges_of "$(dispatch_steps "$issue_c2")" | keep c2-done merges.json | jq -c first)"
}





p_done_once() {
  local changes steps merge started closed key last dones
  until_true 1800 "P to stand done" issue_done "$issue_p"
  steps=$(dispatch_steps "$issue_p" | keep p-done-once steps.json) || fail "P's steps could not be read"
  merge=$(merges_of "$steps" | keep p-done-once merges.json | jq -c '[.[] | select(.task == "own")] | first // empty') ||
    fail "P's merge runs could not be read"
  [ -n "$merge" ] || fail "P stands done, and Dispatch's steps of P hold no merge run of its own task that passed"
  started=$(jq -r '.started_at // empty' <<<"$merge")
  [ -n "$started" ] || fail "P's own merge run records no start: $merge"
  changes=$(dispatch_events "$issue_p" | keep p-done-once events.json | status_changes | keep p-done-once status-changes.json) ||
    fail "P's event log could not be read"
  dones=$(jq -c --arg daemon "$(daemon_actor)" '[.[] | select(.status == "done" and .actor.id == $daemon)]' <<<"$changes")
  [ "$(jq length <<<"$dones")" = 1 ] || fail "the daemon wrote P done $(jq length <<<"$dones") times: $dones"
  closed=
  for key in "$issue_c1" "$issue_c2"; do
    last=$(dispatch_events "$key" | status_changes | jq -r '[.[] | select(.status == "done")] | last | .at // empty') ||
      fail "$key's event log could not be read"
    [ -n "$last" ] || fail "$key's event log holds no move to done"
    closed=$(jq -rn --arg a "${closed:-$last}" --arg b "$last" "$jq_time"' if ($a | t) > ($b | t) then $a else $b end')
  done
  jq -e --arg closed "$closed" "$jq_time"' .[0].at | t > ($closed | t)' <<<"$dones" >/dev/null ||
    fail "the daemon wrote P done at $(jq -r '.[0].at' <<<"$dones"), before its last child closed at $closed"
  jq -e --arg started "$started" --arg closed "$closed" --arg daemon "$(daemon_actor)" "$jq_time"'
    all(.[] | select(.actor.id == $daemon and (.at | t) >= ($started | t)); .status == "done" or (.status == "testing" and (.at | t) > ($closed | t)))' <<<"$changes" >/dev/null ||
    fail "since P's merge run started at $started the daemon wrote P statuses other than done and a testing after its last child closed at $closed: $(jq -c --arg started "$started" --arg daemon "$(daemon_actor)" "$jq_time"'[.[] | select(.actor.id == $daemon and (.at | t) >= ($started | t))]' <<<"$changes")"
  note "the daemon wrote P done once, at $(jq -r '.[0].at' <<<"$dones"), after its last child closed at $closed, and since P's merge run started at $started wrote P no other status, but for any testing after that close"
}



p_tree_closes_at_once() {
  local state
  state=$(daemon_state | keep p-tree-closes-at-once state.json)
  jq -e --arg p "$issue_p" '.issues[$p] != null' <<<"$state" >/dev/null || fail "the daemon's state holds no record of P"
  jq -e --arg p "$issue_p" '.issues[$p] | (.lingerUntil // null) == null' <<<"$state" >/dev/null ||
    fail "P's tree lingers until $(jq -r --arg p "$issue_p" '.issues[$p].lingerUntil' <<<"$state")"
  jq -e --arg p "$issue_p" '(.issues[$p].treeRuns // false) == false and ((.admission.trees // []) | index($p) | not)' <<<"$state" >/dev/null ||
    fail "P's tree still runs: treeRuns $(jq -c --arg p "$issue_p" '.issues[$p].treeRuns' <<<"$state"), admission trees $(jq -c '.admission.trees' <<<"$state")"
  jq -e --arg p "$issue_p" --arg c1 "$issue_c1" --arg c2 "$issue_c2" '[.issues[$c1].tree, .issues[$c2].tree] == [$p, $p]' <<<"$state" >/dev/null ||
    fail "a child of P left P's tree: $(jq -c --arg c1 "$issue_c1" --arg c2 "$issue_c2" '{c1: .issues[$c1].tree, c2: .issues[$c2].tree}' <<<"$state")"
  note "P's tree closed at once with no linger, and C1 and C2 stand in it"
}

person_issue() {
  local payload
  payload=$(jq -cn --arg project "$project" --arg title "$1" --arg spec "$2" --arg parent "${3:-}" \
    '{project:$project,title:$title,spec:$spec,force:true} + (if $parent == "" then {} else {parent:$parent} end)')
  dispatch_human POST /api/v2/issues "$payload" | jq -er .key
}
hand_to_legion() {
  set_status "$1" todo
  dispatch_human PATCH "/api/v2/issues/$1" '{"labels":["legion"]}' >/dev/null
}

proof_prerequisites
proof_rig



begin issues
issue_p=$(person_issue "Parent proof $project" "$(p_spec "First child" "Second child")")
issue_c1=$(person_issue "First child" "$(child_spec)" "$issue_p")
issue_c2=$(person_issue "Second child" "$(child_spec)" "$issue_p")
set_status "$issue_c1" backlog
set_status "$issue_c2" backlog
issue_m=$(person_issue "Multi-task proof $project" "$(m_spec)")
hand_to_legion "$issue_m"
hand_to_legion "$issue_p"
printf '%s\n' "M=$issue_m" "P=$issue_p" "C1=$issue_c1" "C2=$issue_c2" >"$evidence/issues.txt"
note "M is $issue_m; P is $issue_p, with C1 $issue_c1 and C2 $issue_c2 in backlog under it; M and P are in todo with the legion label"
pass




scenario p-child-started-by-architect -- p_child_started_by_architect
scenario m-plan-taken -- m_plan_taken
scenario p-own-task-ends -- p_own_task_ends
scenario m-tasks-at-once m-plan-taken -- m_tasks_at_once
scenario m-early-merges-first m-plan-taken -- m_early_merges_first
scenario m-joined-test-and-review m-plan-taken -- m_joined_test_and_review
scenario m-owner-accepts m-joined-test-and-review -- m_owner_accepts
scenario m-two-merges m-plan-taken -- m_two_merges
scenario m-done m-two-merges -- m_done
scenario c1-done -- c1_done
scenario p-quiet-while-child-open p-own-task-ends -- p_quiet_while_child_open
begin start-second-child
hand_to_legion "$issue_c2"
note "the person moved C2 to todo and labeled it legion"
pass
scenario c2-done -- c2_done
scenario p-done-once c1-done c2-done -- p_done_once
scenario p-tree-closes-at-once p-done-once -- p_tree_closes_at_once
scenario every-launch-endpoint-checked -- every_launch_endpoint_checked

proof_verdict
