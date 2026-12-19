#!/usr/bin/env bash
# The live proof that each task of an owner's plan of several tasks works in a working copy of its
# own, from the join of the tasks it needs, in the issue's one pod: the owner of an issue gives
# Legion a plan of several tasks with register_plan, and the whole daemon gives each task its own
# branch and working copy, has two agents work at one time in two directories, starts a task that
# needs others from the join of their work, tells the first step of a task whose needs conflict to
# repair that join on its join branch, and makes every launch of an agent of an issue in that
# issue's one pod. The driver
# (packages/daemon/internal/daemon/task_copies_live_test.go, which this script builds with
# `-tags e2e`) builds and starts the real Dispatch server from this checkout's packages/envoy on a
# database of its own, boots the whole daemon with dispatch_url at it under the Kubernetes
# runtime's fake over two issues of one project, gives each issue's plan.md through Dispatch and
# register_plan through the daemon's API as the issue's architect does, and plays each agent of
# each step over the fake runtime. Each issue's pod is a directory of the driver's own: its start
# makes the issue's clone and the issue's own working copy, each agent whose task opens with
# `legion working-copy --branch <task branch>` runs it, which makes that task's working copy beside
# the issue's from the branch as GitHub holds it, as that command does in the issue's pod, and each
# agent works in the directory its task names with the real git. GitHub is a
# fake API over a real git repository, so each task's branch, the join of its needs and each pull
# request is one git can read; a person's review is an envelope on the run's broker. Each check
# prints `== <name>`, what it observed and one line `ok <name>`, `FAIL <name>`, or
# `UNKNOWN <name>: <why>` when it read nothing to judge; the first that does not pass ends the run
# non-zero, naming it:
#   - two-tasks-two-copies: the example plan of the spec, a and b `implementer reviewer` needing
#     nothing, c and d `implementer:cd reviewer:r`, c needing b and d needing a and c, and e
#     `tester` needing d; once the gate opens, a's and b's first steps are taken by two agents,
#     both in a turn at one time, a's in the issue's own working copy, on legion/<KEY>, and b's in
#     the one of legion/<KEY>.b, which b's agent's `legion working-copy --branch legion/<KEY>.b`
#     made: two directories; each implementer then commits in the directory its task names;
#   - d-starts-from-the-join: the walk of every step the daemon gives until e's first step; the
#     last commits of a, of b and of c are each an ancestor of the commit d's working copy started
#     at, the join of a's work and c's, which started from b's, and the last commit of each other
#     task of the commit e's started at;
#   - join-conflict-repaired: on the second issue, given the example plan, a and c each change the
#     one line of x.txt main holds, so GitHub refuses to join c into d's join branch
#     legion/<KEY>.d.join; d's first step is told so and how to repair the join, its agent repairs
#     it as told in d's working copy and pushes its own work, and the join branch then holds a's
#     and c's last commits and x.txt with both lines and no conflict marker, and d's own work
#     starts from it;
#   - one-pod: on each issue, every launch of an agent went into the issue's one pod, Legion asked
#     for no other pod, and each agent that took a step of the issue was launched once, and once
#     more for each time the daemon started it again as a reviewer at a new head in its session,
#     so every `legion working-copy` its tasks named ran in that pod.
# TASK_COPIES_CONTROL names one control, a change of the driver's input that one check must fail
# on; a run with a control never passes, and ends at that check:
#   rows-deleted           the example issue's plan rows deleted once its plan is given:
#                          two-tasks-two-copies reads no task and ends UNKNOWN;
#   working-copy-drops-branch
#                          every role runs `legion working-copy` naming no branch, so it makes the
#                          issue's own working copy alone: two-tasks-two-copies fails on b's step,
#                          told a directory no run of the command made;
#   no-needs               c needs nothing, and e needs b and d: d-starts-from-the-join fails on
#                          b's last commit, which d's start lacks;
#   starts-unrecorded      the commit d's working copy started at forgotten before the read:
#                          d-starts-from-the-join reads no start and ends UNKNOWN;
#   no-repair              the agent of d's first step acts on its task with the repair taken out
#                          of it: join-conflict-repaired fails on c's last commit, which the join
#                          branch lacks;
#   lasts-unrecorded       the last commits of the second issue's a and c forgotten before the
#                          read: join-conflict-repaired reads no need's commit and ends UNKNOWN;
#   implementer-gone       the process of the second issue's implementer of d ends while it works
#                          d's first step, before it completes it, the runtime reports it gone,
#                          and the daemon launches it again with the task it held, which that
#                          agent then works in its session: one-pod fails on its second launch;
#   calls-unread           the check reads no call of the runtime: one-pod reads no launch and
#                          ends UNKNOWN.
# A check that passes under the control naming it ends the run with `FAIL control
# TASK_COPIES_CONTROL=<control>`.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/task-copies.sh
# and each control as
#   LEGION_TEST_PG_DSN=... TASK_COPIES_CONTROL=<control> bash scripts/e2e/task-copies.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on; the
# driver also creates Dispatch's database on the same server (its role must be allowed to create
# and drop databases, and the server must offer the pgvector extension, which Dispatch's migrations
# create) and drops it on exit. That server must be this machine's: prerequisites reads the DSN
# with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not 127.0.0.1,
# localhost or ::1 with exit 2, before it builds or starts anything; a TASK_COPIES_CONTROL that
# names no control is refused with exit 2 before that. This script starts no database. The broker
# is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned one built into a
# directory of the run's own. TASK_COPIES_EVIDENCE_DIR (default a fresh directory under TMPDIR, or
# /tmp when it is unset, kept and printed) keeps the transcript, the nats-server's log, the
# daemon's, Dispatch's (dispatch.log) and the driver's output. Nothing reaches github.com or a
# deployed Dispatch. The run around the driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
case "${TASK_COPIES_CONTROL:-}" in
  '' | rows-deleted | working-copy-drops-branch | no-needs | starts-unrecorded | no-repair | lasts-unrecorded | implementer-gone | calls-unread) ;;
  *)
    echo "FAIL prerequisites: TASK_COPIES_CONTROL is \"$TASK_COPIES_CONTROL\"; the controls are rows-deleted, working-copy-drops-branch, no-needs, starts-unrecorded, no-repair, lasts-unrecorded, implementer-gone and calls-unread" >&2
    exit 2
    ;;
esac
# The driver binary runs from the caller's directory, not the package's, so it is told the checkout
# it builds Dispatch from.
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'task copies' task-copies TestTaskCopiesLive "${TASK_COPIES_EVIDENCE_DIR:-}"
