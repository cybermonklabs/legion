#!/usr/bin/env bash
# The live proof that an owner's plan of several tasks runs each task once the tasks it needs are
# done: the owner of an issue gives Legion a plan whose tasks need each other with register_plan,
# and the whole daemon runs two tasks at one time where neither needs the other, holds a step whose
# agent works a step of another task until that agent is free, takes a later version of the plan by
# the state of each task, and refuses a plan whose needs form a cycle; a person reads each task, its
# needs and the state of each planned step with the real `dispatch steps`. Its joined case runs two
# implementation tasks at one time and a third that tests and reviews their joined work, across
# restarts of the daemon, beside an issue of one task the release before left. The driver
# (packages/daemon/internal/daemon/tasks_live_test.go and tasks_joined_live_test.go, which this
# script builds with `-tags e2e`) builds and starts the real Dispatch server from this checkout's
# packages/envoy on a database of its own, boots the whole daemon with dispatch_url at it under the
# Kubernetes runtime's fake over four issues of one project, gives each issue's plan.md through
# Dispatch and register_plan through the daemon's API as the issue's architect does, plays each
# agent of each step over the fake runtime, every launch going into its issue's one pod, and runs
# the real `dispatch` CLI (packages/envoy-client/bin/dispatch.ts under bun) as a person of the
# project. The joined case runs on a second daemon of its own, booted on the same broker and
# Dispatch once the first has stopped, over a store that held the schema of the release before when
# its old issue was written. GitHub is a fake API over a real git repository, so each task's branch,
# join and pull request is one git can read; a person's review and the merge are envelopes on the
# run's broker. Each check prints `== <name>`, what it observed and one line `ok <name>`,
# `FAIL <name>`, or `UNKNOWN <name>: <why>` when it read nothing to judge; the first that does not
# pass ends the run non-zero, naming it:
#   - tasks-at-one-time: the example plan of the spec, a and b `implementer reviewer` needing
#     nothing, c and d `implementer:cd reviewer:r`, c needing b and d needing a and c, and e
#     `tester` needing d; once the gate opens a and b both run, their first steps taken by two
#     agents in two directories, while c, d and e wait; then c starts once b is done, d once a and c
#     are, e once d is, e's pull request merges, the issue is done, and every launch of the issue
#     went into its one pod, each agent that took a step launched once, and once more for each
#     time the daemon started it again as a reviewer at a new head in its session;
#   - steps-read: `dispatch steps --issue <KEY>` as the person, read while a's and b's first steps
#     both run, each agent in the turn the driver holds open, prints the line of each of the five
#     tasks with its needs, a's and b's first steps running and every other step not started, as
#     `task c needs [b]: 1 implementer:cd not started, 2 reviewer:r not started`, and two runs of
#     two agents, running; read again once the issue is done, it prints each task with each planned
#     step passed, as `task d needs [a,c]: 1 implementer:cd passed, 2 reviewer:r passed`, a passed
#     run of each step, and e's retro and merge;
#   - step-waits-for-agent: on the second issue, x and y each one step `implementer:k` and z
#     `tester` needing both; once the gate opens x and y run, and y's step waits for its agent with
#     no start of its own; x's step is given to k; once it passes, y's step is given to k's claim in
#     its one session, the implementer was launched once, and once y's step passes z runs;
#   - later-version: on the third issue, while a (`implementer:a reviewer:ar`) runs its first step,
#     version 2 adds f, which needs nothing, changes the steps of g, which waits for a, and removes
#     k, which waits for a: Legion takes it, f's first step is given to its agent, g waits with its
#     new steps, and k is gone, never started; version 3, which changes the steps of the running a,
#     is refused 409 PLAN_REFUSED with the one reason `task a is running, so a later version can
#     change only its text. Stop it with stop_task before you change any other part of it or
#     remove it.`, and a keeps the steps it started with;
#   - cycle-refused: on the fourth issue, at admitted, a plan whose a needs b and b needs a is
#     refused 409 PLAN_REFUSED among whose reasons is `task a needs itself: a needs b, b needs a.`,
#     and the issue holds no plan row.
# The joined case's checks, on the plan a and b `implementer`, c needing both `tester reviewer`:
#   - joined-concurrent: once the gate opens a and b both run, neither step waiting for its agent,
#     their first steps taken by two agents, both in a turn, in two directories, and every launch
#     of the issue in its one pod with no other pod asked for;
#   - joined-start-after-own-pass: the daemon restarted while a and b run, each implementer passes
#     its own step, and once the driver has drained the daemon's work a and b stand neither done nor
#     at their merge, no merger started, and c's tester was given c's first step;
#   - joined-initial-ancestry: a's and b's final commits are ancestors of c's first joined head, the
#     commit c's tester's working copy stands at;
#   - joined-only-a-returned: c's tester fails a and passes b, the daemon restarts, and once the
#     driver has drained the daemon's work a alone was given its implementer's step again, to the
#     claim and in the session of a's implementation, telling the tester's report, and b keeps its
#     place, its pass and its count of starts;
#   - joined-fix-ancestry: while a's fix is pending, c's tester's first-attempt delivery sent again
#     and a person's approval of the first joined head start no review and no merge; once a's fix
#     passes its own step, c's tester runs again and passes at a head holding a's fix and b's final
#     commit;
#   - joined-tester-session: that second test ran on the claim and in the session of the first,
#     the tester launched once;
#   - joined-review-sequence: no review or merge started before the corrected test passed; the
#     daemon restarts; c's reviewer then starts once, at the corrected head, approves it, and the
#     daemon restarts again;
#   - joined-stale-rejected: the deliveries sent while a's fix was pending, and c's tester's
#     first-attempt delivery and the approval of the first joined head sent again once the
#     corrected head was approved, change no verdict and no merge decision the record holds;
#   - joined-retro-start: c's retro, which its owner, the issue's architect, does (c has no
#     implementation step), is given to the architect's pane on c's branch at the approved head,
#     and its completion is taken;
#   - joined-merger-start: c's merge is given to a merger the daemon launched after the approval,
#     at that head, and the merge ends the issue at done;
#   - joined-restart-replay: each of the four restarts (while a and b both run, after c's failure,
#     after the corrected test pass, after review approval) kept every task's state and place,
#     every count of starts and every launch of the issue, each judged where it ran;
#   - joined-old-one-task: an issue the release before left in reviewing on its plan of one task,
#     written by the fixture of TestAnIssueOfTheReleaseBeforeKeepsItsBranchAndItsCopy under that
#     release's schema before this release's migrations ran, goes on through its review, its retro
#     and its merge to done, with its steps, its claims and their sessions, its branch legion/<KEY>,
#     its working copy and its pull request unchanged.
# joined-merge-gated, joined-post-fix-unattested and joined-merge-ready, with their controls
# joined-own-pass-is-attested, joined-old-pass-attests and joined-merge-never, need the attestation
# predicate this tree does not hold yet: the driver runs none of them and prints nothing for them.
# TASKS_CONTROL names one control a check must fail on; a run with a control never passes, and ends
# at that check. A control is a change of the driver's input, or, where the table of source edits
# below names it, one exact edit of the daemon's own code that this script makes before it builds:
#   c-needs-nothing            c needs nothing and d needs a, b and c: tasks-at-one-time fails on
#                              c, which runs at the gate beside a and b;
#   rows-deleted               the example issue's plan rows deleted once its plan is given:
#                              tasks-at-one-time reads no task and ends UNKNOWN;
#   node-task-deleted          task e deleted from the example issue's plan node in Dispatch's
#                              store before the read once the issue is done: steps-read fails on
#                              the line of task e;
#   y-own-agent                the key k taken off y's step, which then has an agent of its own:
#                              step-waits-for-agent fails on y's step, which does not wait for k;
#   v3-changes-g               version 3 changes only the waiting g: later-version fails on its
#                              answer, 200;
#   cycle-cut                  a needs nothing: cycle-refused fails on its answer, 200;
#   joined-shared-agent        a and b given the one key k: joined-concurrent fails on b's step,
#                              which waits for k;
#   joined-needs-attested      (source edit) a need is done for the task that needs it only once a
#                              step of its own of the type testing or review attests it:
#                              joined-start-after-own-pass fails, once the driver has drained the
#                              daemon's work, on c, which never starts;
#   joined-first-need-only     the fake GitHub merges nothing of b's branch into c's join branch:
#                              joined-initial-ancestry fails on b's final commit;
#   joined-return-both         (source edit) c's failed test returns b beside a:
#                              joined-only-a-returned fails on b's step; refused at this commit, as
#                              the table says;
#   joined-old-rejoin          c's tester tests again at the first joined head:
#                              joined-fix-ancestry fails on a's fix, which that head lacks;
#   joined-tester-new-session  (source edit) a tester's later start in a plan of several tasks asks
#                              for a fresh session: joined-tester-session fails on the session;
#   joined-review-early        (source edit) a failed test no earlier step of its task can take back
#                              moves its task on to its next step: joined-review-sequence fails on
#                              c's reviewer, started before a corrected test passed;
#   joined-stale-evidence      the driver writes the first attempt's verdict on c's tester's row
#                              once it re-sends it: joined-stale-rejected fails on that verdict;
#   joined-retro-start-lost    (source edit) the owner's retro beside the merge of a plan of several
#                              tasks is never enqueued: joined-retro-start fails, once the driver has
#                              drained the daemon's work, on no retro given;
#   joined-merger-start-lost   (source edit) no merger's start of a plan of several tasks is
#                              enqueued: joined-merger-start fails, once the driver has drained the
#                              daemon's work, on no merge given;
#   joined-replay-state-lost   (source edit) each boot counts one more start of each running step of
#                              a plan of several tasks: joined-restart-replay fails at the restart
#                              while a and b both run;
#   joined-one-task-replaced   the old issue's task given a branch of its own in the store:
#                              joined-old-one-task fails on that branch.
# A check that passes under the control naming it ends the run with `FAIL control
# TASKS_CONTROL=<control>`. A run with a control of the joined case walks the joined case before the
# four issues, since a source edit reaches their plans too. A source edit's old text must stand in
# its file exactly once, and the file must hold no change of the checkout's own, or the script
# prints `FAIL prerequisites` naming the control and exits 2 before it builds anything; on every
# exit it puts the file back with `git checkout -- <file>`, so the run needs a git checkout of the
# commit under test.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), bun (after `bun install` at the checkout's root), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/tasks.sh
# and each control as
#   LEGION_TEST_PG_DSN=... TASKS_CONTROL=<control> bash scripts/e2e/tasks.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on; the
# driver also creates Dispatch's database and the joined case's store on the same server (its role
# must be allowed to create and drop databases, and the server must offer the pgvector extension,
# which Dispatch's migrations create) and drops them on exit. That server must be this machine's:
# prerequisites reads the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host
# that is not 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything; a
# TASKS_CONTROL that names no control is refused with exit 2 before that. This script starts no
# database. The broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned one
# installed with `go install`. TASKS_EVIDENCE_DIR (default a fresh directory under TMPDIR, or /tmp
# when it is unset, kept and printed) keeps the transcript, the nats-server's log, the daemon's,
# Dispatch's (dispatch.log) and the driver's output. Nothing reaches github.com or a deployed
# Dispatch. The run around the driver is lib/live-daemon-proof.sh's, in a subshell of its own, so
# this script's own EXIT trap puts back a source edit; the driver's deadline is 30m, not that run's
# 20m, since the joined case boots a second daemon and restarts it four times.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
controls='c-needs-nothing, rows-deleted, node-task-deleted, y-own-agent, v3-changes-g, cycle-cut, joined-shared-agent, joined-needs-attested, joined-first-need-only, joined-return-both, joined-old-rejoin, joined-tester-new-session, joined-review-early, joined-stale-evidence, joined-retro-start-lost, joined-merger-start-lost, joined-replay-state-lost and joined-one-task-replaced'
case "${TASKS_CONTROL:-}" in
  '' | c-needs-nothing | rows-deleted | node-task-deleted | y-own-agent | v3-changes-g | cycle-cut | \
    joined-shared-agent | joined-needs-attested | joined-first-need-only | joined-return-both | joined-old-rejoin | \
    joined-tester-new-session | joined-review-early | joined-stale-evidence | joined-retro-start-lost | \
    joined-merger-start-lost | joined-replay-state-lost | joined-one-task-replaced) ;;
  *)
    echo "FAIL prerequisites: TASKS_CONTROL is \"$TASKS_CONTROL\"; the controls are $controls" >&2
    exit 2
    ;;
esac

# The table of source edits: control_edit CONTROL sets, for a control that changes the daemon's own
# code, the file it edits (edit_file, from the checkout's root), the function whose scheduling it
# changes (edit_function), the exact old text, which must stand in that file once (edit_old), and
# the text it becomes (edit_new); or, for a control whose transition the code of this commit does
# not make, why it has no edit here (edit_refused). Every other control sets none of them.
control_edit() {
  edit_file='' edit_function='' edit_old='' edit_new='' edit_refused=''
  case "$1" in
    joined-needs-attested)
      # workflow's needsDone, which startReady asks before it starts a waiting task: a need is
      # done only once a step of its own of the type testing or review attests it.
      edit_file=packages/daemon/internal/workflow/tasks.go edit_function=needsDone
      edit_old=$'\t\tif row, ok := stored.TaskOf(need); !ok || row.State != record.TaskDone {'
      edit_new=$'\t\tif row, ok := stored.TaskOf(need); !ok || row.State != record.TaskDone || !slices.ContainsFunc(stored.Steps[need], func(step record.PlanStep) bool { return step.Type == "testing" || step.Type == "review" }) {'
      ;;
    joined-return-both)
      # workflow's Walk.returnOf (line.go) answers a failed test of a task with no implementation
      # step before it by stopping that task (Engine.stopUnreturned); no code of this commit
      # returns a need of the failed task, so none can return b beside a.
      edit_refused="the code of this commit returns no need of a failed joined test (workflow's Walk.returnOf stops c through Engine.stopUnreturned), so it holds no scheduling of a's return to extend to b"
      ;;
    joined-tester-new-session)
      # workflow's startRequest, the one builder of a phase worker's start: a tester's later entry
      # on a plan of several tasks asks for a session of its own.
      edit_file=packages/daemon/internal/workflow/effects.go edit_function=startRequest
      edit_old=$'\t\tFreshSession: marks.freshSession, Agent: stepAgent(s.walk, issue), Readmission: marks.readmission}'
      edit_new=$'\t\tFreshSession: marks.freshSession || role == claim.RoleTester && entry > 1 && record.ClaimsByTask(s.plan), Agent: stepAgent(s.walk, issue), Readmission: marks.readmission}'
      ;;
    joined-review-early)
      # workflow's Walk.returnOf: a failed test that no earlier step of its task can take back
      # moves its task on as a pass would, so the next step, c's reviewer, starts.
      edit_file=packages/daemon/internal/workflow/line.go edit_function=Walk.returnOf
      edit_old=$'\t\treturn Row{}, true, nil'
      edit_new=$'\t\tif forward, ok := w.row(issue.Phase, TriggerTesterPassed, record.TaskPlace{}, snapshot); ok && trigger == TriggerTesterFailed {\n\t\t\treturn forward, false, nil\n\t\t}\n\t\treturn Row{}, true, nil'
      ;;
    joined-retro-start-lost)
      # workflow's handRetroTask, which enqueues the start of a retro of no phase: the owner's
      # retro beside the merge of a plan of several tasks is not enqueued, while the move into
      # merging and the run's retro row are written as before.
      edit_file=packages/daemon/internal/workflow/retro.go edit_function=handRetroTask
      edit_old=$'\treturn e.enqueue(ctx, tx, issue.Key, start)'
      edit_new=$'\tif plan.besideMerge && ownersRetro(rs.walk) && record.ClaimsByTask(rs.plan) {\n\t\treturn nil\n\t}\n\treturn e.enqueue(ctx, tx, issue.Key, start)'
      ;;
    joined-merger-start-lost)
      # workflow's started, which enqueues every start of a phase worker: no merger's start of a
      # plan of several tasks is enqueued, while the move into merging is written as before.
      edit_file=packages/daemon/internal/workflow/effects.go edit_function=started
      edit_old=$'\tstart.StartAt = startAtOf(s)'
      edit_new=$'\tstart.StartAt = startAtOf(s)\n\tif role == claim.RoleMerger && record.ClaimsByTask(s.plan) {\n\t\treturn nil\n\t}'
      ;;
    joined-replay-state-lost)
      # workflow's booted, the boot's replay: each boot counts one more start of each running step
      # of a plan of several tasks, as a boot that started that step again would.
      edit_file=packages/daemon/internal/workflow/resume.go edit_function=booted
      edit_old=$'\tif err := e.correctStatuses(ctx, tx, owners.issues, owners.running, "boot"); err != nil {'
      edit_new=$'\tif _, err := tx.Exec(ctx, `update step_starts s set starts = s.starts + 1 from plan_tasks t, issues i\n\t\twhere i.key = t.issue and t.generation = i.generation and t.issue = s.issue and t.task = s.task\n\t\tand t.state = \'running\' and t.running_kind = s.kind and t.position = s.place\n\t\tand (select count(*) from plan_tasks o where o.issue = t.issue and o.generation = t.generation) > 1`); err != nil {\n\t\treturn intake.Result{}, err\n\t}\n\tif err := e.correctStatuses(ctx, tx, owners.issues, owners.running, "boot"); err != nil {'
      ;;
  esac
}

# restore_control_edit puts the edited file back as the checkout holds it, on every exit, and prints
# nothing, so the run's verdict (lib/run-verdict.sh) stays its last line.
restore_control_edit() {
  git -C "$root" checkout --quiet -- "$edit_file"
}

# apply_control_edit makes the run's control's source edit (control_edit), where it names one: it
# refuses with exit 2 a control with no edit at this commit, a checkout that is no git checkout or
# whose file holds changes of its own, and an old text that does not stand in the file exactly
# once, each naming the control, before anything is built.
apply_control_edit() {
  local control=$1 count
  control_edit "$control"
  if [ -n "$edit_refused" ]; then
    echo "FAIL prerequisites: TASKS_CONTROL=$control has no source edit at this commit: $edit_refused" >&2
    exit 2
  fi
  [ -n "$edit_file" ] || return 0
  command -v git >/dev/null && command -v python3 >/dev/null || {
    echo "FAIL prerequisites: TASKS_CONTROL=$control edits $edit_file, which needs git and python3 on PATH" >&2
    exit 2
  }
  git -C "$root" rev-parse --git-dir >/dev/null 2>&1 || {
    echo "FAIL prerequisites: TASKS_CONTROL=$control edits $edit_file and puts it back with git, and $root is no git checkout" >&2
    exit 2
  }
  git -C "$root" diff --quiet -- "$edit_file" || {
    echo "FAIL prerequisites: TASKS_CONTROL=$control edits $edit_file, which holds changes of the checkout's own; commit them or set them aside first" >&2
    exit 2
  }
  trap restore_control_edit EXIT
  count=$(EDIT_OLD=$edit_old EDIT_NEW=$edit_new python3 - "$root/$edit_file" <<'PY'
import os
import sys

path = sys.argv[1]
with open(path, encoding="utf-8") as source:
    text = source.read()
old, new = os.environ["EDIT_OLD"], os.environ["EDIT_NEW"]
count = text.count(old)
if count == 1:
    with open(path, "w", encoding="utf-8") as source:
        source.write(text.replace(old, new, 1))
print(count)
PY
  )
  if [ "$count" != 1 ]; then
    echo "FAIL prerequisites: TASKS_CONTROL=$control: $edit_file holds the old text of its edit of $edit_function $count times, want once: $edit_old" >&2
    exit 2
  fi
  echo "   control $control: edited $edit_function in $edit_file before the build" >&2
}

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
apply_control_edit "${TASKS_CONTROL:-}"
(live_daemon_proof 'tasks' tasks TestTasksLive "${TASKS_EVIDENCE_DIR:-}" 30m)
