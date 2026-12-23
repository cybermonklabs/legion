#!/usr/bin/env bash
# The multi-task workflow's live proof on a release. A real Go daemon built from the release under
# test drives two trees of a scratch Dispatch deployment to done on tmux, with real Oh My Pi agents
# on a model route and the real smoke repository, and the run judges each step through the daemon's
# state route, `legion claims list`, the scratch Dispatch's JSON API and GitHub's API:
#   - M, an issue of four tasks whose plan its spec gives its architect: `early` (implementer,
#     merges), `left` and `right` (implementer each), and `checks`, which needs the three and runs
#     `tester+reviewer acceptance:owner`. Its checks hold that the architect's plan is in force, that
#     left's and right's implementer steps run at one time, that early's pull request merges before
#     checks starts, that checks' tester and reviewer run together at one head that holds the three
#     inputs, that the architect accepts, that two pull requests of M merge, and that M closes done.
#   - P, a parent whose own plan has one task, with two children the person files under it in
#     backlog, C1 and C2. Its checks hold that P's architect starts C1 by writing `todo` in Dispatch,
#     that P's own task ends while C2 stays open, that the daemon writes no status of P while a
#     child is open and P has no open task, that once the person starts C2 and both children close
#     the daemon writes P `done` once, and that P's tree closes at once, with no linger.
# The release under test is MULTI_TASK_RELEASE_TREE, a clean git checkout of a published release's
# tag or of any commit, by default this checkout: the run builds the daemon, the listener, Dispatch
# and both Oh My Pi plugins from that tree, and this checkout's script and libraries drive them. So
# one harness judges each release by the same checks: the run at main, the release before the one
# that carries the gates, and that release.
# GitHub cannot deliver its webhook events to the scratch rig, which has no public endpoint, so the
# run's github_relay stands in for that delivery alone: it posts the run's own pull requests, as
# GitHub's API answers them, to the run's own listener ("GitHub's deliveries, through a stand-in").
#
# Each scenario check prints `ok <check>`, `FAIL <check>: <why>` or `UNKNOWN <check>: <why>`, where a
# check that needs an earlier one that did not pass is not judged; a failed scenario check does not
# stop the next, since M and P are judged apart. The last line is `multi-task release e2e: PASS` or
# `multi-task release e2e: FAIL (<checks>)`, and the run exits 0 only on PASS.
#
# Run it as `LEGION_E2E_MODEL_ROUTE=<gateway|key-file> … bash scripts/e2e/multi-task-release.sh`,
# from the operator's own Oh My Pi session on a devbox, or in a Legion issue pod, as
# claude-backend-tmux.sh runs: its model route, its two GitHub routes, its proof human and its
# scratch deployment are lib/tmux-deployment.sh's, which both scripts share, and its header and
# scripts/e2e/docs/claude-backend-tmux.md say what each input means. Every agent of this run is an
# Oh My Pi pane on the run's profile, so the model route has no Claude Code half:
#   - `gateway`: the Hawk model gateway (LEGION_E2E_MODEL_GATEWAY_URL; lib/install-model-gateway.sh).
#   - `key-file`: the endpoint LEGION_E2E_MODEL_BASE_URL names (Anthropic's own when unset), keyed by
#     the 0600 file LEGION_E2E_ANTHROPIC_KEY_FILE, read afresh at each call
#     (lib/install-key-file-model-route.sh). A key the caller rewrites in place, such as a token it
#     refreshes, takes effect at the next call Oh My Pi makes after a refusal. LEGION_E2E_MODEL
#     (optional) names the one model every role runs, as anthropic/<id> (the installer's default
#     when unset), for an endpoint whose Claude ids are not Anthropic's.
# MULTI_TASK_EVIDENCE_DIR (optional) is the evidence directory, kept and printed.
set -Eeuo pipefail
# The run's shell is a child subreaper, so every process the run starts stays below it
# (lib/subreaper.sh).
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

# The Legion issue a role runs the script for, read before drop_role_environment drops LEGION_ISSUE:
# the reason the proof human's broker calls give names it (route_proof_human_gh).
role_issue=${LEGION_ISSUE:-}
# shellcheck source-path=SCRIPTDIR source=lib/tmux-deployment.sh
. "$(dirname "$0")/lib/tmux-deployment.sh"
drop_role_environment

root=$(cd "$(dirname "$0")/../.." && pwd)
release=${MULTI_TASK_RELEASE_TREE:-$root}
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2emt.$$.XXXXXXXX")
evidence=${MULTI_TASK_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2emt-evidence.XXXXXXXX")}
if ! reason=$(bash "$root/scripts/e2e/lib/model-gateway-unserved.sh" --fresh "$evidence"); then
  echo "FAIL setup: $reason" >&2
  rmdir "$work"
  exit 1
fi
mkdir -p "$evidence/logs" "$evidence/transcripts" "$evidence/checks"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# Every program the run execs from here on carries its mark, and the sweep in cleanup ends what
# carries it and nothing else (marked_processes, lib/process-tree.sh).
export LEGION_E2E_RUN=$work
ok=
check=setup
TZ=UTC printf -v check_started '%(%FT%TZ)T' -1 # when the current check began (lib/model-gateway-unserved.sh)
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
pg_container="legion-e2emt-pg-$$"
nats_container="legion-e2emt-nats-$$"
proof_name='multi-task release'
release_variable=MULTI_TASK_RELEASE_TREE
# The run's issues, set by the issues check: the multi-task issue, the parent and its two children.
issue_m=
issue_p=
issue_c1=
issue_c2=

# shellcheck source-path=SCRIPTDIR source=lib/tmux-proof.sh
. "$root/scripts/e2e/lib/tmux-proof.sh"

# ---- the scenario's issues -----------------------------------------------------------------------
# write_instructions writes the deployment's instructions, which every pane reads: the facts of this
# scratch deployment an agent needs to do its role's work on it, and no turn of anyone's scripted.
write_instructions() {
  cat >"$work/instructions.md" <<EOF
# Multi-task release proof

This is a scratch Legion deployment for an end-to-end proof of multi-task workflows.
Its one repository is \`$repo\`, whose default branch is \`main\`.
Work as your role says, with these facts of this deployment:

- A person wrote each issue's spec and approved it as it stands.
  An architect registers the gate on the issue's primary document unchanged, and writes no spec of its own.

- Each issue's spec gives its plan as \`plan_task\` blocks in a fenced block.
  A root's architect registers its own issue's plan.
  A child's work starts the moment it leaves backlog, on the default steps unless it already holds a plan, so its parent's architect gives each child its plan while the child stands in backlog, and the child's own architect registers none.
  The architect that registers an issue's plan writes those blocks into that issue's \`plan.md\` word for word, without the fence, with each \`<this issue's key>\` replaced by the issue's key, and registers that version.
  It adds, drops or changes no task, step or attribute.
  If Legion or Dispatch refuses the plan, the architect posts a comment on the issue whose plan was refused that begins with the words \`Plan refused:\` followed by the refusal's reasons, changes nothing, and does nothing more on that issue; a parent's architect whose child's plan was refused goes on with its own issue's work.

- An issue's work changes only files under \`multi-task/<the issue's key>/\` of the repository.
  Each task's work is the file its text names, and a tester or a reviewer judges that and nothing else.

- The repository's required check \`gate\` passes on every pull request that adds no \`.fail-me\` file.

- A parent's spec says which of its children its architect starts.
  A child the spec says to leave alone is the person's to start: no agent starts, parks or closes it, and its parent's architect still gives it its plan.
EOF
}

# plan_fence prints a fenced block of the plan_task blocks on stdin, as each spec below gives its plan.
plan_fence() { printf '```text\n'; cat; printf '```\n'; }

# m_spec prints the spec of M, the issue of four tasks.
m_spec() {
  cat <<'EOF'
## Summary

A proof that a plan of four tasks runs to done: three files written at once by three tasks, the first of which merges early, and one joined test and review of them that the architect accepts.

## Requirements

1. `multi-task/<this issue's key>/early.txt` holds the one line `early <this issue's key>`, and it merges to `main` before the joined test starts.
2. `multi-task/<this issue's key>/left.txt` holds the one line `left <this issue's key>`.
3. `multi-task/<this issue's key>/right.txt` holds the one line `right <this issue's key>`.
4. A tester and a reviewer judge the three files together, and the architect accepts them.

## Plan

EOF
  plan_fence <<'EOF'
:::plan_task{#early steps="implementer acceptance:owner" merges="true"}
Add `multi-task/<this issue's key>/early.txt` holding the one line `early <this issue's key>`. Commit it on this task's branch, push the branch, and open its pull request to `main`. Change no other file.
:::

:::plan_task{#left steps="implementer"}
Add `multi-task/<this issue's key>/left.txt` holding the one line `left <this issue's key>`. Commit it on this task's branch and push the branch. Change no other file.
:::

:::plan_task{#right steps="implementer"}
Add `multi-task/<this issue's key>/right.txt` holding the one line `right <this issue's key>`. Commit it on this task's branch and push the branch. Change no other file.
:::

:::plan_task{#checks needs="dispatch://<this issue's key>/artifact/plan-md#b-early dispatch://<this issue's key>/artifact/plan-md#b-left dispatch://<this issue's key>/artifact/plan-md#b-right" steps="tester+reviewer acceptance:owner"}
Test and review the work of early, left and right together: under `multi-task/<this issue's key>/`, each of `early.txt`, `left.txt` and `right.txt` holds exactly its one line, and nothing else of the repository changed. Pass when that holds.
:::
EOF
}

# p_spec FIRST SECOND prints the spec of P, the parent, whose children are FIRST and SECOND.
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
:::plan_task{#own steps="implementer tester acceptance:owner"}
Add `multi-task/<this issue's key>/own.txt` holding the one line `own <this issue's key>`. Commit it on this task's branch, push the branch, and open its pull request to `main`. Change no other file.
:::
EOF
}

# child_spec prints the spec of a child of P.
child_spec() {
  cat <<'EOF'
## Summary

A child of a parent proof: one file of its own.

## Requirements

1. `multi-task/<this issue's key>/child.txt` holds the one line `child <this issue's key>`.

## Plan

EOF
  plan_fence <<'EOF'
:::plan_task{#child steps="implementer tester acceptance:owner"}
Add `multi-task/<this issue's key>/child.txt` holding the one line `child <this issue's key>`. Commit it on this task's branch, push the branch, and open its pull request to `main`. Change no other file.
:::
EOF
}

# ---- M, the issue of four tasks -------------------------------------------------------------------
m_tasks() { record "$issue_m" | jq -c '[.tasks[]?.id] | sort'; }
# A read that fails settles nothing: an empty answer is not a refusal.
m_plan_settled() {
  local refusals
  [ "$(m_tasks)" = '["checks","early","left","right"]' ] && return 0
  refusals=$(plan_refusals "$issue_m") && [ -n "$refusals" ] && [ "$refusals" != '[]' ] && return 0
  rest
}
# The daemon writes a plan's tasks to Dispatch through its outbox, after its own record holds them.
m_steps_name_checks() { dispatch_steps "$issue_m" | jq -e 'any(.tasks[]; .task == "checks")' >/dev/null || rest; }
# m-plan-taken: the architect wrote and registered the spec's plan, and the daemon holds it in force:
# its record has the four tasks, and Dispatch's steps of M name checks' needs and steps as the spec
# gives them. A refused plan fails it with the architect's comment of the refusal, and the refusal
# register_plan answered where the architect's transcript holds one (a release whose Dispatch
# refuses the plan document itself never reaches register_plan).
m_plan_taken() {
  local steps refusal comment checks
  architect_ready "$issue_m"
  until_true 2700 "$issue_m's architect to have its plan of four tasks taken, or refused" m_plan_settled
  record "$issue_m" | keep m-plan-taken record.json >/dev/null
  if [ "$(m_tasks)" != '["checks","early","left","right"]' ]; then
    refusal=$(plan_refusal "$issue_m" | keep m-plan-taken refusal.txt)
    comment=$(plan_refusals "$issue_m" | keep m-plan-taken plan-refusals.json | jq -r 'map(.body) | join(" / ")')
    fail "the daemon holds no plan of M's four tasks (its tasks: $(m_tasks)); the architect's comment: ${comment//$'\n'/ }${refusal:+; register_plan answered: ${refusal//$'\n'/ }}"
  fi
  until_true 600 "Dispatch's steps of M to name checks" m_steps_name_checks
  steps=$(dispatch_steps "$issue_m" | keep m-plan-taken steps.json)
  # A need reads as its task's id, or as the block reference the plan wrote, whose block is the task.
  checks=$(jq -c '.tasks[] | select(.task == "checks") | {needs: (.needs | map(sub("^.*#b-"; "")) | sort), planned: [.planned[]?.name]}' <<<"$steps")
  [ "$checks" = '{"needs":["early","left","right"],"planned":["tester","reviewer","acceptance:owner"]}' ] ||
    fail "Dispatch's steps of M give checks $checks, want needs early, left and right and the steps tester, reviewer (joined) and acceptance:owner"
  note "M's plan, $(jq -c '[.tasks[] | select(.task == "checks") | .document][0]' <<<"$steps"), is in force with the tasks early, left, right and checks"
}

m_inputs_ended() {
  dispatch_steps "$issue_m" | jq -e '[.tasks[] | select(.task == "left" or .task == "right") | .steps[]
    | select(.role == "implementer" and .kind == "step" and .ended_at != null and .result == "passed") | .task] | unique | length == 2' >/dev/null || rest
}
# m-tasks-at-once: left's and right's implementer steps ran at one time, their intervals in
# Dispatch's step records overlapping: the later start before the earlier end.
m_tasks_at_once() {
  local steps left right overlap
  until_true 3600 "left's and right's implementer steps to end passed" m_inputs_ended
  steps=$(dispatch_steps "$issue_m" | keep m-tasks-at-once steps.json)
  left=$(runs_of "$steps" left implementer | jq -c 'map(select(.result == "passed")) | first')
  right=$(runs_of "$steps" right implementer | jq -c 'map(select(.result == "passed")) | first')
  overlap=$(jq -n --argjson a "$left" --argjson b "$right" "$jq_time"'
    ([$a.started_at, $b.started_at] | map(t) | max) < ([$a.ended_at, $b.ended_at] | map(t) | min)')
  [ "$overlap" = true ] ||
    fail "left's implementer ran $(jq -r '"\(.started_at) to \(.ended_at)"' <<<"$left") and right's $(jq -r '"\(.started_at) to \(.ended_at)"' <<<"$right"): the two did not run at one time"
  note "left's implementer ran $(jq -r '"\(.started_at) to \(.ended_at) in session \(.session)"' <<<"$left"), right's $(jq -r '"\(.started_at) to \(.ended_at) in session \(.session)"' <<<"$right")"
}

m_checks_started() { dispatch_steps "$issue_m" | jq -e '[.tasks[] | select(.task == "checks") | .steps[] | select(.started_at != null)] | length > 0' >/dev/null || rest; }
# m-early-merges-first: early's own pull request merged into main before checks' first step began:
# its merge run in Dispatch's records, and GitHub's merged_at against that start.
m_early_merges_first() {
  local steps first merge number github
  until_true 5400 "checks' first step to start" m_checks_started
  steps=$(dispatch_steps "$issue_m" | keep m-early-merges-first steps.json)
  first=$(jq -r "$jq_time"' [.tasks[] | select(.task == "checks") | .steps[] | select(.started_at != null) | .started_at] | sort_by(t) | first' <<<"$steps")
  merge=$(merges_of "$steps" | jq -c '[.[] | select(.task == "early")] | first')
  [ "$merge" != null ] || fail "early has no merge run that passed, and checks started at $first"
  number=$(task_pull "$issue_m" early | keep m-early-merges-first early-pull-number.txt)
  [ -n "$number" ] || fail "the daemon's record of M names no pull request of early: $(record "$issue_m" | jq -c '.tasks')"
  github=$(pull "$number" | keep m-early-merges-first early-pull.json)
  jq -e --arg first "$first" "$jq_time"' .merged == true and .base == "main" and ((.merged_at | t) < ($first | t))' <<<"$github" >/dev/null ||
    fail "early's pull request #$number is $(jq -c '{merged, merged_at, base}' <<<"$github"), and checks started at $first: it did not merge into main before checks began"
  note "early's pull request #$number merged into main at $(jq -r .merged_at <<<"$github"), and checks' first step started at $first"
}

m_joined_ended() {
  dispatch_steps "$issue_m" | jq -e '[.tasks[] | select(.task == "checks") | .steps[]
    | select((.role == "tester" or .role == "reviewer") and .kind == "step" and .ended_at != null and .result == "passed") | .role] | unique | length == 2' >/dev/null || rest
}
# m-joined-test-and-review: checks' tester and reviewer, joined, ran at one time on one head, and
# that head holds early's merge commit and the final commits of left and right (GitHub's compare of
# each to it).
m_joined_test_and_review() {
  local steps tester reviewer overlap head input commit merge
  until_true 5400 "checks' tester and reviewer steps to end passed" m_joined_ended
  steps=$(dispatch_steps "$issue_m" | keep m-joined-test-and-review steps.json)
  tester=$(runs_of "$steps" checks tester | jq -c 'map(select(.result == "passed")) | last')
  reviewer=$(runs_of "$steps" checks reviewer | jq -c 'map(select(.result == "passed")) | last')
  overlap=$(jq -n --argjson a "$tester" --argjson b "$reviewer" "$jq_time"'
    ([$a.started_at, $b.started_at] | map(t) | max) < ([$a.ended_at, $b.ended_at] | map(t) | min)')
  [ "$overlap" = true ] ||
    fail "checks' tester ran $(jq -r '"\(.started_at) to \(.ended_at)"' <<<"$tester") and its reviewer $(jq -r '"\(.started_at) to \(.ended_at)"' <<<"$reviewer"): they did not run together"
  head=$(jq -r .start_commit <<<"$tester")
  [ -n "$head" ] && [ "$head" != null ] && [ "$(jq -r .start_commit <<<"$reviewer")" = "$head" ] ||
    fail "checks' tester started at $head and its reviewer at $(jq -r .start_commit <<<"$reviewer"): not one head"
  # early merged into main before checks started, as a merge commit or a squash, so checks' head
  # holds the commit its pull request merged as; left's and right's final commits come in as they
  # are.
  merge=$(task_pull "$issue_m" early)
  [ -n "$merge" ] || fail "the daemon's record of M names no pull request of early"
  commit=$(pull "$merge" | jq -r '.merge_commit_sha // empty')
  [ -n "$commit" ] || fail "early's pull request #$merge has no merge commit"
  compare_holds "$commit" "$head" || fail "checks' head $head does not hold early's merge commit $commit (pull request #$merge)"
  for input in left right; do
    commit=$(runs_of "$steps" "$input" implementer | jq -r 'map(select(.result == "passed")) | last | .end_commit')
    [ -n "$commit" ] && [ "$commit" != null ] || fail "$input's implementer recorded no end commit"
    compare_holds "$commit" "$head" || fail "checks' head $head does not hold $input's final commit $commit"
  done
  note "checks' tester and reviewer ran together on $head ($(jq -r '"\(.started_at) to \(.ended_at)"' <<<"$tester") and $(jq -r '"\(.started_at) to \(.ended_at)"' <<<"$reviewer")), which holds early's merge commit and the final commits of left and right"
}

m_accepted() {
  dispatch_steps "$issue_m" | jq -e '[.tasks[] | select(.task == "checks") | .steps[]
    | select(.role == "acceptance" and .kind == "step" and .result == "passed")] | length > 0' >/dev/null || rest
}
# m-owner-accepts: the acceptance steps of early and of checks were run by M's architect, its own
# session, and passed. checks' acceptance starts only once its tester and reviewer have both passed,
# and takes the architect a turn, so the check waits for it first.
m_owner_accepts() {
  local steps sessions task run
  until_true 3600 "checks' acceptance to pass" m_accepted
  steps=$(dispatch_steps "$issue_m" | keep m-owner-accepts steps.json)
  sessions=$(architect_sessions "$issue_m" | keep m-owner-accepts architect-sessions.txt)
  for task in early checks; do
    run=$(runs_of "$steps" "$task" acceptance | jq -c 'map(select(.result == "passed")) | last')
    [ "$run" != null ] || fail "$task has no acceptance step that passed: $(runs_of "$steps" "$task" acceptance)"
    grep -qxF "$(jq -r .session <<<"$run")" <<<"$sessions" ||
      fail "$task's acceptance ran in session $(jq -r .session <<<"$run"), which is none of M's architect's ($(tr '\n' ' ' <<<"$sessions"))"
  done
  note "the acceptance steps of early and checks passed in M's architect's session"
}

m_merged_twice() { merges_of "$(dispatch_steps "$issue_m")" | jq -e '[.[].task] | unique | length >= 2' >/dev/null || rest; }
# m-two-merges: two pull requests of M merged into main, early's and checks', each its own.
m_two_merges() {
  local steps merges number github pulls task
  until_true 3600 "M's two merges to pass" m_merged_twice
  steps=$(dispatch_steps "$issue_m" | keep m-two-merges steps.json)
  merges=$(merges_of "$steps" | keep m-two-merges merges.json)
  [ "$(jq -c '[.[].task] | sort' <<<"$merges")" = '["checks","early"]' ] ||
    fail "M's merge runs that passed are $(jq -c '[.[] | .task]' <<<"$merges"), want one of early and one of checks"
  pulls=$(for task in early checks; do jq -cn --arg task "$task" --arg number "$(task_pull "$issue_m" "$task")" '{task: $task, number: $number}'; done | jq -s -c . | keep m-two-merges pulls.json)
  jq -e 'all(.[]; .number != "") and ([.[].number] | unique | length == 2)' <<<"$pulls" >/dev/null ||
    fail "the daemon's record of M does not name two pull requests, one of early and one of checks: $pulls"
  for number in $(jq -r '.[].number' <<<"$pulls"); do
    github=$(pull "$number" | keep m-two-merges "pull-$number.json")
    jq -e '.merged == true and .base == "main"' <<<"$github" >/dev/null ||
      fail "M's pull request #$number is $(jq -c '{merged, base}' <<<"$github"), not merged into main"
  done
  note "M merged twice: $(jq -r 'map("\(.task) as #\(.number)") | join(" and ")' <<<"$pulls")"
}

# m-done: M stands done in Dispatch, closed by the daemon.
m_done() {
  local changes
  until_true 3600 "M to stand done in Dispatch" issue_done "$issue_m"
  changes=$(dispatch_events "$issue_m" | keep m-done events.json | status_changes | keep m-done status-changes.json)
  jq -e --arg daemon "$(daemon_actor)" 'last | .status == "done" and .actor.id == $daemon' <<<"$changes" >/dev/null ||
    fail "M's last status change is $(jq -c last <<<"$changes"), not the daemon's done"
  note "the daemon closed M: $(jq -c last <<<"$changes")"
}

# ---- P, the parent, and its children --------------------------------------------------------------
left_backlog() { dispatch_get "issues/$1" | jq -e '.status != "backlog"' >/dev/null || rest; }
# p-child-started-by-architect: P's architect started C1 itself, by writing `todo` on it in
# Dispatch: the status change that moved C1 out of backlog names a session of P's architect, not
# the daemon, which writes a child's todo for release_children. C2 stays in backlog.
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
# p-own-task-ends: P's own task merged while C2, its child, stays open in backlog. The window
# p-quiet-while-child-open judges starts when that merge run started, read from Dispatch's record of
# the run: a status write the merge brings on lies inside it however late this check reads.
p_own_task_ends() {
  local steps merge started
  until_true 2700 "P's own task to merge" p_own_ended
  steps=$(dispatch_steps "$issue_p" | keep p-own-task-ends steps.json)
  merge=$(merges_of "$steps" | jq -c '[.[] | select(.task == "own")] | first')
  started=$(jq -r '[.tasks[] | select(.task == "own") | .steps[] | select(.kind == "merge" and .result == "passed")] | first | .started_at // empty' <<<"$steps")
  [ -n "$started" ] || fail "P's own merge run records no start: $merge"
  fact p-own-merge-start "$started"
  record "$issue_p" | keep p-own-task-ends record.json >/dev/null
  [ "$(dispatch_get "issues/$issue_c2" | jq -r .status)" = backlog ] || fail "C2 is no longer in backlog, so no child was open when P's own task ended"
  note "P's own task merged ($merge), its merge run started at $started, while C2 stands in backlog"
}

# c1-done: C1 ran to done, its own pull request merged.
c1_done() {
  until_true 3600 "C1 to stand done" issue_done "$issue_c1"
  merges_of "$(dispatch_steps "$issue_c1")" | keep c1-done merges.json | jq -e 'length >= 1' >/dev/null || fail "C1 is done with no merge run that passed"
  note "C1 is done, its merge $(merges_of "$(dispatch_steps "$issue_c1")" | jq -c first)"
}

# p-quiet-while-child-open: from the start of P's own merge run until now, while C2 stands open in
# backlog, the daemon wrote no status of P, and its record of P waits on C2 (closeWait's open
# children).
p_quiet_while_child_open() {
  local started events writes state
  started=$(fact p-own-merge-start)
  [ -n "$started" ] || fail "p-own-task-ends kept no start of P's merge run"
  events=$(dispatch_events "$issue_p" | keep p-quiet-while-child-open events.json) || fail "P's event log could not be read"
  writes=$(status_changes <<<"$events" | jq -c --arg started "$started" --arg daemon "$(daemon_actor)" "$jq_time"'
    [.[] | select(.actor.id == $daemon and (.at | t) >= ($started | t))]' | keep p-quiet-while-child-open daemon-writes.json)
  [ "$writes" = '[]' ] || fail "while C2 was open and P had no open task, the daemon wrote P's status: $writes"
  state=$(record "$issue_p" | keep p-quiet-while-child-open record.json)
  jq -e --arg c2 "$issue_c2" 'any(.closeWait.openChildren[]?; .key == $c2)' <<<"$state" >/dev/null ||
    fail "the daemon's record of P does not wait on C2: $(jq -c .closeWait <<<"$state")"
  note "since P's merge run started at $started the daemon wrote no status of P, and its record of P waits on C2"
}

# c2-done: C2, which the person started, ran to done.
c2_done() {
  until_true 3600 "C2 to stand done" issue_done "$issue_c2"
  note "C2 is done, its merge $(merges_of "$(dispatch_steps "$issue_c2")" | keep c2-done merges.json | jq -c first)"
}

# p-done-once: once C1 and C2 closed, the daemon wrote P `done` once, after both, and since P's own
# merge run started wrote P no status but `testing` after its last child closed and that `done`.
# The merge run's start is read from Dispatch's steps of P here, not from the fact p-own-task-ends
# keeps, since that check can fail before it keeps the start.
p_done_once() {
  local changes merge started closed key last dones
  until_true 1800 "P to stand done" issue_done "$issue_p"
  merge=$(dispatch_steps "$issue_p" | keep p-done-once steps.json |
    jq -c '[.tasks[] | select(.task == "own") | .steps[] | select(.kind == "merge" and .result == "passed")] | first // empty') ||
    fail "P's steps could not be read"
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

# p-tree-closes-at-once: P's done closed its tree at once: the daemon's record of P has no linger
# and its tree runs no more, P is out of admission's trees, and each child still stands in P's tree.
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

# person_issue TITLE SPEC [PARENT] makes an issue of the run's project as the person, with SPEC as
# its primary document, and prints its key. It carries no label: a root is handed to Legion by
# hand_to_legion once everything under it exists, and a child runs in its root's tree.
person_issue() {
  local payload
  payload=$(jq -cn --arg project "$project" --arg title "$1" --arg spec "$2" --arg parent "${3:-}" \
    '{project:$project,title:$title,spec:$spec,force:true} + (if $parent == "" then {} else {parent:$parent} end)')
  dispatch_human POST issues "$payload" | jq -er .key
}
# hand_to_legion KEY moves a root to todo and then labels it `legion`, the status before the label,
# so the root never stands labelled in triage.
hand_to_legion() {
  set_status "$1" todo
  dispatch_human PATCH "issues/$1" '{"labels":["legion"]}' >/dev/null
}

proof_prerequisites
proof_rig

# The person files the parent with its two children in backlog, and M, then hands both roots to
# Legion. P's spec names its children by title, since their keys come after P's.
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

# The checks run in the order their events come: C1's start and M's plan come first, then P's own
# task; then M's walk to done; then C1's close and P's quiet wait. Only then does the person start
# C2, whatever the checks before came to, so P's children both close and P's close is judged.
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
set_status "$issue_c2" todo
note "the person moved C2 to todo"
pass
scenario c2-done -- c2_done
scenario p-done-once c1-done c2-done -- p_done_once
scenario p-tree-closes-at-once p-done-once -- p_tree_closes_at_once
scenario every-launch-endpoint-checked -- every_launch_endpoint_checked

proof_verdict
