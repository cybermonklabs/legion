#!/usr/bin/env bash
# The live proof that an owner's plan of several tasks runs each task once the tasks it needs have
# passed their own steps: the owner of an issue gives Legion a plan whose tasks need each other
# with register_plan, and the whole daemon runs two tasks at one time where neither needs the
# other, holds a step whose agent works a step of another task until that agent is free, takes a
# later version of the plan by the state of each task, and refuses a plan whose needs form a
# cycle; a person reads each task, its needs and the state of each planned step with the real
# `dispatch steps`. Its joined case runs two implementation tasks at one time and a third that
# tests and reviews their joined work, whose attestation of that work gates the merge, across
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
# join and pull request is one git can read; GitHub's opened event of each pull request the fake
# opens, whoever opens it, a person's review and the merge are envelopes on the run's broker. Each
# check prints `== <name>`, what it observed and one line `ok <name>`, `FAIL <name>`, or
# `UNKNOWN <name>: <why>` when it read nothing to judge; the first that does not pass ends the run
# non-zero, naming it:
#   - tasks-at-one-time: the example plan of the spec, a and b `implementer reviewer` needing
#     nothing, c and d `implementer:cd reviewer:r`, c needing b and d needing a and c, and e
#     `tester` needing d; once the gate opens a and b both run, their first steps taken by two
#     agents in two directories, while c, d and e wait; then c starts once b has passed its own
#     steps, d once a and c have, e once d has, e's pull request merges, the issue is done, and
#     every launch of the issue went into its one pod, each agent that took a step launched once,
#     and once more for each time the daemon started it again as a reviewer at a new head in its
#     session;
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
#     change only its text.`, and a keeps the steps it started with;
#   - cycle-refused: on the fourth issue, at admitted, a plan whose a needs b and b needs a is
#     refused 409 PLAN_REFUSED among whose reasons is `task a needs itself: a needs b, b needs a.`,
#     and the issue holds no plan row.
# The joined case's checks, on the plan a and b `implementer`, c needing both `tester reviewer`:
#   - joined-concurrent: the joined issue's run selects the rules of task attestations
#     (run_retros.task_attestations); once the gate opens a and b both run, neither step waiting
#     for its agent, their first steps taken by two agents, both in a turn, in two directories,
#     and every launch of the issue in its one pod with no other pod asked for;
#   - joined-start-after-own-pass: the daemon restarted while a and b run, each implementer passes
#     its own step, and once the driver has drained the daemon's work a and b stand neither done nor
#     at their merge, no merger started, and c's tester was given c's first step;
#   - joined-initial-ancestry: a's and b's final commits are ancestors of c's first joined head, the
#     commit c's tester's working copy stands at;
#   - joined-only-a-returned: c's tester fails a and passes b, naming a alone among its failed
#     inputs, and the store holds c's certificates of a failing and of b passing, each of the
#     input's final commit read at the first joined head; the daemon restarts, and once the driver
#     has drained the daemon's work a alone was given its implementer's step again, to the claim
#     and in the session of a's implementation, telling the tester's report, and b keeps its place,
#     its pass and its count of starts;
#   - joined-fix-ancestry: while a's fix is pending, c's tester's first-attempt delivery sent again
#     and a person's approval of the first joined head start no review and no merge; once a's fix
#     passes its own step, c's tester runs again at a head holding a's fix and b's final commit,
#     and passes there;
#   - joined-tester-session: that second test ran on the claim and in the session of the first,
#     the tester launched once;
#   - joined-review-sequence: no review or merge started before the corrected test passed; the
#     daemon restarts; c's reviewer then starts once, at the corrected head, approves it, and the
#     daemon restarts again;
#   - joined-stale-rejected: the deliveries sent while a's fix was pending start no merge of c,
#     launch no merger and make no merger claim, and they, and c's tester's first-attempt delivery
#     and the approval of the first joined head sent again once the corrected head was approved,
#     change no verdict, no certificate and no merge decision the record holds;
#   - joined-merge-gated: once a's and b's own steps passed, the old workflow package's attestation
#     predicate (workflow.TaskAttested), which the driver asks, answers false for a, whose own-step
#     pass no certificate attests, and no merge of c has started, no merger been launched and no
#     merger claim made; once a's fix passed, before c's corrected test passed, still none has, a's
#     fixed commit recorded and no passing certificate of it read at a head that holds it;
#   - joined-post-fix-unattested: in a fixture of that predicate, the passing certificate of a read
#     at the first joined head qualifies a's final commit and not a's fixed commit, every other
#     certificate, task and step the same;
#   - joined-merge-ready: once c's reviewer approved the corrected head, the merge gate of c (the
#     workflow core's mergeAttested) lets c past it to its retro and merge at that head, c's joined
#     head and its pull request's (c's recorded place): a's fixed commit attested by c's tester and
#     reviewer there, b's final commit by c's tester at a head that holds it and by c's reviewer
#     there, c's tester's and reviewer's rows passed there, and at most one start of c's merge, one
#     merger launch and one merger claim made;
#   - joined-retro-start: c's retro, which its owner, the issue's architect, does (c has no
#     implementation step), is given to the architect's pane on c's branch at the approved head,
#     and its completion is taken;
#   - joined-merger-start: c's merge is given to a merger the daemon launched after the approval,
#     at that head, the gate's opening having made exactly one start of c's merge, one merger
#     launch and one merger claim, and the merge ends the issue at done;
#   - joined-restart-replay: each of the four restarts (while a and b both run, after c's failure,
#     after the corrected test pass, after review approval) kept every task's state and place,
#     every count of starts and every launch of the issue, each judged where it ran, the issue read
#     before the stop and after the boot once the daemon's work for it settled (no join or
#     attestation read on its outbox, each open pull request recorded at GitHub's head);
#   - joined-old-one-task: an issue the release before left in reviewing on its plan of one task,
#     written by the fixture of TestAnIssueOfTheReleaseBeforeKeepsItsBranchAndItsCopy under that
#     release's schema before this release's migrations ran, goes on through its review, its retro
#     and its merge to done under the rules before task attestations, with no certificate
#     recorded, its steps, its claims and their sessions, its branch legion/<KEY>, its working copy
#     and its pull request unchanged.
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
#   joined-needs-attested      (source edit) a need counts for the task that needs it only once it
#                              is done, which its attestation makes it, not at the pass of its own
#                              steps: joined-start-after-own-pass fails, once the driver has
#                              drained the daemon's work, on c, which never starts;
#   joined-first-need-only     the fake GitHub leaves b out of c's join branch, answering the merge
#                              of b's branch or head into it as one the branch holds already and a
#                              compare from b as ahead: joined-initial-ancestry fails on b's final
#                              commit;
#   joined-return-both         (source edit) c's failed test returns every input it attests, b
#                              beside a: joined-only-a-returned fails on b's step;
#   joined-old-rejoin          c's tester's working copy stands at the first joined head for its
#                              second run: joined-fix-ancestry fails on a's fix, which that head
#                              lacks;
#   joined-tester-new-session  (source edit) a tester's later start in a plan of several tasks asks
#                              for a fresh session, naming its step as another agent's, which a
#                              live claim leaves its session behind for: joined-tester-session
#                              fails on the session;
#   joined-review-early        (source edit) once the input a failed test returned passes again,
#                              the task that attests it is not rejoined and moves on as a pass
#                              would, with no test again: joined-fix-ancestry fails, the daemon
#                              refusing a's fixed completion, and c's tester never runs again;
#   joined-review-rejoin       (source edit) a rejoined attester goes back to the step after its
#                              first attesting step, c's reviewer's: joined-review-sequence fails
#                              on c's reviewer, which the daemon starts before c's corrected test
#                              passed;
#   joined-stale-evidence      the driver writes the first attempt's verdict on c's tester's row
#                              once it re-sends it: joined-stale-rejected fails on that verdict;
#   joined-own-pass-is-attested
#                              (source edit) the old workflow package's attestation predicate,
#                              which the driver asks, takes an input's own-step pass, at its
#                              recorded commit, for a missing certificate: joined-merge-gated fails
#                              on a, which its own pass then attests;
#   joined-old-pass-attests    (source edit) that predicate no longer asks that a certificate be of
#                              the input's recorded commit: joined-post-fix-unattested fails on
#                              a's fixed commit, which the certificate read at the first joined
#                              head then qualifies;
#   joined-merge-never         (source edit) the merge gate asks every task of the plan to be done,
#                              the task that merges too, which is not done before it merges:
#                              joined-merge-ready fails on the gate, which never admits the merge;
#   joined-merge-rejoin        (source edit) a rejoined attester that merges is rejoined at its
#                              merge, not at its first attesting step: joined-review-sequence fails
#                              once a's fix passes, the issue standing in merging before c's
#                              corrected test passed;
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
# TASKS_CASE=outside-merge runs the driver TestOutsideMergeLive (outside_merge_live_test.go) in place
# of the four issues and the joined case: INFRA-3570's check v-outside-merge, on one issue whose plan
# holds k, `implementer`, and f, `tester` needing k, which attests k and alone merges, and whose
# Verification document holds no check that k's work fails. Once k's implementer passed, a person
# merges k's pull request to main through the fake GitHub, outside Legion's merge; f's tester then
# fails its step naming only k. It passes when k never returns and no step of k starts again, the
# record of f's step keeps its fail, Legion records one defect of the issue that names k and holds
# f's tester's report, the owner gets one message for that defect (beside one early pr-merged notice
# of k's merge), f's merge alone is taken, and once the issue is verifying the next change starts
# holding that defect. Its failures name the check of the driver's own header that failed. It takes
# no TASKS_CONTROL: its negative controls are edits of the daemon's code made by hand before the run.
# A TASKS_CASE that names no case, or TASKS_CASE=outside-merge with a TASKS_CONTROL, is refused with
# exit 2 before anything is built.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), bun (after `bun install` at the checkout's root), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/tasks.sh
# and each control as
#   LEGION_TEST_PG_DSN=... TASKS_CONTROL=<control> bash scripts/e2e/tasks.sh
# and the outside-merge case as
#   LEGION_TEST_PG_DSN=... TASKS_CASE=outside-merge bash scripts/e2e/tasks.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on; the
# driver also creates Dispatch's database and the joined case's store on the same server (its role
# must be allowed to create and drop databases, and the server must offer the pgvector extension,
# which Dispatch's migrations create) and drops them on exit. That server must be this machine's:
# prerequisites reads the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host
# that is not 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything; a
# TASKS_CONTROL that names no control is refused with exit 2 before that. This script starts no
# database. The broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned one
# built into a directory of the run's own. TASKS_EVIDENCE_DIR (default a fresh directory under
# TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript, the nats-server's log,
# the daemon's, Dispatch's (dispatch.log) and the driver's output. Nothing reaches github.com or a
# deployed Dispatch. The run around the driver is lib/live-daemon-proof.sh's, in a subshell of its
# own, so this script's own EXIT trap puts back a source edit; the driver's deadline is 30m, not
# that run's 20m, since the joined case boots a second daemon and restarts it four times.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
controls='c-needs-nothing, rows-deleted, node-task-deleted, y-own-agent, v3-changes-g, cycle-cut, joined-shared-agent, joined-needs-attested, joined-first-need-only, joined-return-both, joined-old-rejoin, joined-tester-new-session, joined-review-early, joined-review-rejoin, joined-stale-evidence, joined-own-pass-is-attested, joined-old-pass-attests, joined-merge-never, joined-merge-rejoin, joined-retro-start-lost, joined-merger-start-lost, joined-replay-state-lost and joined-one-task-replaced'
case "${TASKS_CONTROL:-}" in
  '' | c-needs-nothing | rows-deleted | node-task-deleted | y-own-agent | v3-changes-g | cycle-cut | \
    joined-shared-agent | joined-needs-attested | joined-first-need-only | joined-return-both | joined-old-rejoin | \
    joined-tester-new-session | joined-review-early | joined-review-rejoin | joined-stale-evidence | \
    joined-own-pass-is-attested | joined-old-pass-attests | joined-merge-never | joined-merge-rejoin | \
    joined-retro-start-lost | joined-merger-start-lost | joined-replay-state-lost | joined-one-task-replaced) ;;
  *)
    echo "FAIL prerequisites: TASKS_CONTROL is \"$TASKS_CONTROL\"; the controls are $controls" >&2
    exit 2
    ;;
esac
case "${TASKS_CASE:-}" in
  '') driver_test=TestTasksLive ;;
  outside-merge)
    if [ -n "${TASKS_CONTROL:-}" ]; then
      echo "FAIL prerequisites: TASKS_CONTROL=$TASKS_CONTROL is a control of TestTasksLive, and TASKS_CASE=outside-merge takes none" >&2
      exit 2
    fi
    driver_test=TestOutsideMergeLive
    ;;
  *)
    echo "FAIL prerequisites: TASKS_CASE is \"$TASKS_CASE\"; the one case is outside-merge" >&2
    exit 2
    ;;
esac

# The table of source edits: control_edit CONTROL sets, for a control that changes the daemon's own
# code, the file it edits (edit_file, from the checkout's root), the function it changes
# (edit_function), the exact old text, which must stand in that file once (edit_old), and the text
# it becomes (edit_new). Every other control sets none of them.
control_edit() {
  edit_file='' edit_function='' edit_old='' edit_new=''
  case "$1" in
    joined-needs-attested)
      # workflow's needsDone, which startReady asks before it starts a waiting task: a need counts
      # only once it is done, as under the rules before task attestations, not at the pass of its
      # own steps, so c, whose attestation alone makes a and b done, never starts.
      edit_file=packages/daemon/internal/workflow/tasks.go edit_function=needsDone
      edit_old=$'\t\tif row, ok := stored.TaskOf(need); !ok || row.State != record.TaskDone && !(stored.TaskAttestations && row.State == record.TaskPassed) {'
      edit_new=$'\t\tif row, ok := stored.TaskOf(need); !ok || row.State != record.TaskDone {'
      ;;
    joined-return-both)
      # workflow's returnAttested, the return of the inputs a failed step of a task that attests
      # them names (failedInputs): once one input failed, every input the step attests returns,
      # so b returns beside a.
      edit_file=packages/daemon/internal/workflow/attestation.go edit_function=returnAttested
      edit_old=$'\tif len(failed) == 0 {'
      edit_new=$'\tif len(failed) > 0 {\n\t\tfailed = s.plan.AttestedInputs(task.Task, task.Place.Position)\n\t} else {'
      ;;
    joined-tester-new-session)
      # workflow's started, which writes every start of a phase worker (startRequest builds it): a
      # tester's later start in a plan of several tasks asks for a fresh session. The start's own
      # FreshSession is taken only by a claim that failed or retired (the outbox's startRetry), and
      # c's tester is live in its session at its second start, so the start names its step as
      # another agent's instead: the outbox suspends the live claim for that agent's step
      # (prepareClaimForStep), and the resume leaves its session behind for a new one (supervise's
      # revive).
      edit_file=packages/daemon/internal/workflow/effects_start_requests.go edit_function=started
      edit_old=$'\tstart := startRequest(s, role, worker, task, entry, marks)'
      edit_new=$'\tstart := startRequest(s, role, worker, task, entry, marks)\n\tif role == claim.RoleTester && entry > 1 && s.plan != nil && len(s.plan.Tasks) > 1 {\n\t\tstart.Agent += "#fresh-session"\n\t}'
      ;;
    joined-review-early)
      # the workflow core's settlePass (settleAttestations repeats it), which rejoins a task that
      # attests its inputs once the inputs its failed step returned pass again, so that step reads
      # them anew: a failed tester is not rejoined, and its task moves on as a pass would, so the
      # daemon refuses a's fixed completion and c's tester never runs again.
      edit_file=packages/daemon/internal/core/workflow/attest.go edit_function=settlePass
      edit_old=$'\t\tif !implements(t) && (rejected || unreported(row) || !joinedCurrent(settled.Tasks, t)) {'
      edit_new=$'\t\tif !implements(t) && row.Verdict != VerdictFail && (rejected || unreported(row) || !joinedCurrent(settled.Tasks, t)) {'
      ;;
    joined-review-rejoin)
      # the workflow core's rejoinAttester, which sends a task that attests back to its first
      # attesting step: it goes back to the step after it, so c's reviewer is given once a's fix
      # passes, before c's corrected test passed.
      edit_file=packages/daemon/internal/core/workflow/attest.go edit_function=rejoinAttester
      edit_old=$'\tplace := firstAttesting(t)\n\tstep, ok := stepAt(t, place)\n'
      edit_new=$'\tplace := firstAttesting(t) + 1\n\tstep, ok := stepAt(t, place)\n'
      ;;
    joined-own-pass-is-attested)
      # the old workflow package's attesterCovered, under its taskAttested, which the driver asks
      # (workflow.TaskAttested): an input with no certificate of an attesting step counts as passed
      # at its recorded implementation commit, so a's own-step pass attests a.
      edit_file=packages/daemon/internal/workflow/attestation.go edit_function=attesterCovered
      edit_old=$'\t\t\ta, ok := evidenceOf(evidence, id, task, step.Position)'
      edit_new=$'\t\t\ta, ok := evidenceOf(evidence, id, task, step.Position)\n\t\t\tif !ok {\n\t\t\t\ta, ok = record.Attestation{SourceHead: input.PassedHead, ReadHead: input.PassedHead, Verdict: "pass"}, true\n\t\t\t}'
      ;;
    joined-old-pass-attests)
      # workflow's attesterCovered: a certificate counts whatever implementation commit of its
      # input it is of, so the one read at the first joined head attests a's fixed commit.
      edit_file=packages/daemon/internal/workflow/attestation.go edit_function=attesterCovered
      edit_old=$'\t\t\t\ta.SourceHead != input.PassedHead || a.Verdict != "pass" || a.ReadHead == "" {'
      edit_new=$'\t\t\t\ta.Verdict != "pass" || a.ReadHead == "" {'
      ;;
    joined-merge-never)
      # the workflow core's mergeAttested, the gate of the move of the task that merges into its
      # retro and merge, with which the daemon decides that move: it asks that task to be done too,
      # which it is not before it merges, so the gate never opens.
      edit_file=packages/daemon/internal/core/workflow/attest.go edit_function=mergeAttested
      edit_old=$'\t\tif u.ID != t.ID && !inputDone(u) {'
      edit_new=$'\t\tif !inputDone(u) {'
      ;;
    joined-merge-rejoin)
      # the workflow core's rejoinAttester: a task that merges is rejoined at its merge, not at its
      # first attesting step, so once a's fix passes c joins again at its merge and its merge
      # starts before c's corrected test passed.
      edit_file=packages/daemon/internal/core/workflow/attest.go edit_function=rejoinAttester
      edit_old=$'\tplace := firstAttesting(t)\n\tstep, ok := stepAt(t, place)\n'
      edit_new=$'\tplace := firstAttesting(t)\n\tif Merges(t) {\n\t\tplace = int64(len(t.Line))\n\t}\n\tstep, ok := stepAt(t, place)\n'
      ;;
    joined-retro-start-lost)
      # workflow's handRetroTask, which enqueues the start of a retro of no phase: the owner's
      # retro beside the merge of a plan of several tasks is not enqueued, while the move into
      # merging and the run's retro row are written as before.
      edit_file=packages/daemon/internal/workflow/retro.go edit_function=handRetroTask
      edit_old=$'\treturn e.enqueue(ctx, tx, issue.Key, start)'
      edit_new=$'\tif plan.besideMerge && ownersRetro(rs.walk) && rs.plan != nil && len(rs.plan.Tasks) > 1 {\n\t\treturn nil\n\t}\n\treturn e.enqueue(ctx, tx, issue.Key, start)'
      ;;
    joined-merger-start-lost)
      # workflow's started, which enqueues every start of a phase worker: no merger's start of a
      # plan of several tasks is enqueued, while the move into merging is written as before.
      edit_file=packages/daemon/internal/workflow/effects_start_requests.go edit_function=started
      edit_old=$'\tstart.StartAt = startAtOf(s)'
      edit_new=$'\tstart.StartAt = startAtOf(s)\n\tif role == claim.RoleMerger && s.plan != nil && len(s.plan.Tasks) > 1 {\n\t\treturn nil\n\t}'
      ;;
    joined-replay-state-lost)
      # workflow's booted, the boot's replay: each boot counts one more start of each running step
      # of a plan of several tasks, as a boot that started that step again would.
      edit_file=packages/daemon/internal/workflow/resume.go edit_function=booted
      edit_old=$'\tif err := e.correctStatuses(ctx, tx, owners.issues, owners.running, "boot"); err != nil {'
      edit_new=$'\tfor _, issue := range owners.issues {\n\t\tstored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)\n\t\tif err != nil {\n\t\t\treturn intake.Result{}, err\n\t\t}\n\t\tif stored == nil || len(stored.Tasks) <= 1 {\n\t\t\tcontinue\n\t\t}\n\t\truns, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})\n\t\tif err != nil {\n\t\t\treturn intake.Result{}, err\n\t\t}\n\t\tfor _, run := range runs {\n\t\t\tif _, _, err := e.store.EndRun(ctx, tx, run.Ref, ""); err != nil {\n\t\t\t\treturn intake.Result{}, err\n\t\t\t}\n\t\t\tat := e.now()\n\t\t\tif _, err := e.store.StartRun(ctx, tx, run.Ref.Task(), record.TaskPlace{Kind: run.Ref.Kind(), Position: run.Ref.Position()}, record.RunStart{\n\t\t\t\tClaim: run.Claim, StartedAt: at, Entry: run.Entry,\n\t\t\t\tRecord: func(ref record.StepRef) record.StepRecord {\n\t\t\t\t\tkept := run.Kept\n\t\t\t\t\tkept.ID, kept.StartedAt = StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()), &at\n\t\t\t\t\treturn kept\n\t\t\t\t},\n\t\t\t}); err != nil {\n\t\t\t\treturn intake.Result{}, err\n\t\t\t}\n\t\t}\n\t}\n\tif err := e.correctStatuses(ctx, tx, owners.issues, owners.running, "boot"); err != nil {'
      ;;
  esac
}

# restore_control_edit puts the edited file back as the checkout holds it, on every exit, and prints
# nothing, so the run's verdict (lib/run-verdict.sh) stays its last line.
restore_control_edit() {
  git -C "$root" checkout --quiet -- "$edit_file"
}

# apply_control_edit makes the run's control's source edit (control_edit), where it names one: it
# refuses with exit 2 a checkout that is no git checkout or whose file holds changes of its own,
# and an old text that does not stand in the file exactly once, each naming the control, before
# anything is built.
apply_control_edit() {
  local control=$1 count
  control_edit "$control"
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
(
  live_daemon_proof 'tasks' tasks "$driver_test" "${TASKS_EVIDENCE_DIR:-}" 30m
)
