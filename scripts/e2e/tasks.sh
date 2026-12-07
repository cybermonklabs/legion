#!/usr/bin/env bash
# The live proof that an owner's plan of several tasks runs each task once the tasks it needs are
# done: the owner of an issue gives Legion a plan whose tasks need each other with register_plan,
# and the whole daemon runs two tasks at one time where neither needs the other, holds a step whose
# agent works a step of another task until that agent is free, takes a later version of the plan by
# the state of each task, and refuses a plan whose needs form a cycle; a person reads each task, its
# needs and the state of each planned step with the real `dispatch steps`. The driver
# (packages/daemon/internal/daemon/tasks_live_test.go, which this script builds with `-tags e2e`)
# builds and starts the real Dispatch server from this checkout's packages/envoy on a database of
# its own, boots the whole daemon with dispatch_url at it under the Kubernetes runtime's fake over
# four issues of one project, gives each issue's plan.md through Dispatch and register_plan through
# the daemon's API as the issue's architect does, plays each agent of each step over the fake
# runtime, every launch going into its issue's one pod, and runs the real `dispatch` CLI
# (packages/envoy-client/bin/dispatch.ts under bun) as a person of the project. GitHub is a fake API
# over a real git repository, so each task's branch, join and pull request is one git can read; a
# person's review and the merge are envelopes on the run's broker. Each check prints `== <name>`,
# what it observed and one line `ok <name>`, `FAIL <name>`, or `UNKNOWN <name>: <why>` when it read
# nothing to judge; the first that does not pass ends the run non-zero, naming it:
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
# TASKS_CONTROL names one control, a change of the driver's input that one check must fail on; a
# run with a control never passes, and ends at that check:
#   c-needs-nothing    c needs nothing and d needs a, b and c: tasks-at-one-time fails on c, which
#                      runs at the gate beside a and b;
#   rows-deleted       the example issue's plan rows deleted once its plan is given:
#                      tasks-at-one-time reads no task and ends UNKNOWN;
#   node-task-deleted  task e deleted from the example issue's plan node in Dispatch's store before
#                      the read once the issue is done: steps-read fails on the line of task e;
#   y-own-agent        the key k taken off y's step, which then has an agent of its own:
#                      step-waits-for-agent fails on y's step, which does not wait for k;
#   v3-changes-g       version 3 changes only the waiting g: later-version fails on its answer, 200;
#   cycle-cut          a needs nothing: cycle-refused fails on its answer, 200.
# A check that passes under the control naming it ends the run with `FAIL control
# TASKS_CONTROL=<control>`.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), bun (after `bun install` at the checkout's root), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/tasks.sh
# and each control as
#   LEGION_TEST_PG_DSN=... TASKS_CONTROL=<control> bash scripts/e2e/tasks.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on; the
# driver also creates Dispatch's database on the same server (its role must be allowed to create
# and drop databases, and the server must offer the pgvector extension, which Dispatch's migrations
# create) and drops it on exit. That server must be this machine's: prerequisites reads the DSN
# with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not 127.0.0.1,
# localhost or ::1 with exit 2, before it builds or starts anything; a TASKS_CONTROL that names no
# control is refused with exit 2 before that. This script starts no database. The broker is the
# run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned one installed with `go install`.
# TASKS_EVIDENCE_DIR (default a fresh directory under TMPDIR, or /tmp when it is unset, kept and
# printed) keeps the transcript, the nats-server's log, the daemon's, Dispatch's (dispatch.log)
# and the driver's output. Nothing reaches github.com or a deployed Dispatch. The run around the
# driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
case "${TASKS_CONTROL:-}" in
  '' | c-needs-nothing | rows-deleted | node-task-deleted | y-own-agent | v3-changes-g | cycle-cut) ;;
  *)
    echo "FAIL prerequisites: TASKS_CONTROL is \"$TASKS_CONTROL\"; the controls are c-needs-nothing, rows-deleted, node-task-deleted, y-own-agent, v3-changes-g and cycle-cut" >&2
    exit 2
    ;;
esac
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
live_daemon_proof 'tasks' tasks TestTasksLive "${TASKS_EVIDENCE_DIR:-}"
