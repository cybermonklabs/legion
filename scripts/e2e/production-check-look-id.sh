#!/usr/bin/env bash
# The live proof that a production check's look report gives the look's secret id, which only the
# look's own task text carries, and that the daemon takes the look a report is of from that id and
# never from the turn the report came in (dispatch://INFRA-3518). The whole daemon is booted by the
# function `legion start` calls, over a real PostgreSQL and a real nats-server, afresh for each part
# of late turn, of task ends with its look and of upgrade, and for each other step that drives a
# check, and driven only as production drives it: GitHub's pull request, its merge and Dispatch's
# moves on the ENVOY_NOTIFICATIONS stream, the daemon's own HTTP routes for each role's
# registration, readiness, grants and reports — each report the raw JSON body the plugin's
# handoff_complete sends — and for the operator's suspension and resume and the controller's fresh
# session, the tasks the daemon publishes to each role over Envoy, whose listener the driver plays,
# and its worker stream, which the driver speaks as `legion worker-shim` and Oh My Pi do, the
# message_end of each Envoy card an agent takes included. Every result is read back from GET
# /legion/v1/state, from the record route read_record calls, from the operator's claim listing,
# from the store, from the daemon's log and from what the daemon published — or did not publish —
# to a role (packages/daemon/internal/daemon/production_check_look_id_live_test.go, which this
# script builds with `-tags e2e`). A look's bound and a look's wake are brought forward by SQL on
# the outbox, and a seed the daemon of an earlier release would have left is written by SQL while
# no daemon runs. Each step prints `== <name>`, what it observed and `ok <name>`, or
# `FAIL <name> at <assertion>`; each runs on its own, so one that fails does not keep the next from
# running, and the run fails when any step failed. A step of parts prints each part between
# `-- <part>: <what>` and `ok <part>` or `FAIL <part> at <assertion>`, where <part> is `part <n>`
# or, for the one part no check numbers, its name, and fails naming each part that failed.
# Between looks the checker stays live and its ended look task is retired. The next scheduled
# look goes to that same session unless an independent stop released it.
#
#   late turn                      c-late-turn: a report the checking role makes in the turn of
#                                  the open look's task is recorded against that look, also when
#                                  the turn match fails, and the daemon then stops publishing that
#                                  task and clears the claim's prompt counts. Part 1, the agent
#                                  leaves the look-2 card untaken and works a turn of its own, which
#                                  reports; part 2, the daemon restarts between the look-2 publish
#                                  and the agent's take of its card; part 3, an implementer's check
#                                  seeded as one opened before the rule that the tester checks
#                                  production; part 4, on the wall clock, the agent takes the card
#                                  only after the daemon's wait for its take ran out and the daemon
#                                  published the task again
#   testing turn behind the close  c-no-id: a tester's testing turn that starts while the first
#                                  look's task waits untaken sends a pass with no look id, with a
#                                  look id it made up and with no check_opened_at; each is refused
#                                  and records nothing, and the tester takes the look's card after
#                                  that turn and its report is taken
#   ended look                     c-ended-look: a report of a look its bound ended is taken until
#                                  the next look starts, and one of a look the next look replaced is
#                                  refused CHECK_LOOK_NOT_OPEN, while the same report with the next
#                                  look's id is taken
#   task ends with its look        c-task-ends: the task of a look the turn match fails for ends
#                                  with its look — ended by its report, its bound, an operator's
#                                  hold the next look's start meets, a claim failed once the waits
#                                  for the take of its task ran out, or the next change a todo on a
#                                  merged child starts, whose next merge opens a check of its own
#                                  (parts 1 to 5) — and the next look's task takes its place, also
#                                  where the agent takes the ended look's card late, which confirms
#                                  nothing (part 6); a todo on a
#                                  merged root inside its linger (part 7) and on a merged child under
#                                  its live tree (part 8) starts the issue's next change, which closes
#                                  the open check not_run (D17 and D6 of
#                                  the done-by-checks plan), so the report of the look
#                                  from the session of its turn, after that turn, is refused
#                                  CHECK_NOT_OPEN and records nothing; the change's next merge (part
#                                  9) and a move to backlog (part 10, a child and then a root) leave
#                                  that check as the change closed it, the move queuing the issue
#                                  close and suspension rows a twin with no check queues; and the
#                                  ready after a fresh session publishes nothing of a look that
#                                  ended (fresh session)
#   upgrade                        c-upgrade: each part writes into the store, with the daemon
#                                  stopped, what a daemon of the release before leaves there, its
#                                  tester registered on that release's contract, and boots the daemon
#                                  on it: the boot gives a look id and a new task to the open look of
#                                  each part listed next, none of which has a look id of its own
#                                  (workflow.Engine.RepairOpenChecks says which looks get one),
#                                  keeping its number and the check open — an open look (part 1),
#                                  the last look (part 2), a look whose tester the operator holds and
#                                  resumes after the boot (part 3), an id made for the previous look,
#                                  which the release before's wake leaves in place when it starts the
#                                  next look after a rollback (part 4), a look beside a start row
#                                  of it that release queued, which runs after the boot's row and,
#                                  in the reverse order, before it, and finishes without acting
#                                  (part 6), an id made for the check a later merge replaced (part 7)
#                                  and a task written with no check_opened_at (part 8) — and a look
#                                  that ended at the operator's hold is left to its next look
#                                  (part 5); the daemon publishes no text that release left, the
#                                  look's new task reaches the tester once it registers on this
#                                  change's contract, and a report with its look id is taken, one
#                                  with a stale id refused 409. Parts 9 and 10 run on a root whose
#                                  look id the way
#                                  back kept ("Rolling back the release whose look report gives its
#                                  look id" in docs/rollbacks/20261127171352_production_check_look_id.md): with the root out of the workflow
#                                  and its tester holding this change's task of the look in a
#                                  delivery that holds no look id, the boot gives the look a new id
#                                  and a new task, and a report with the kept id is refused 409 and
#                                  records nothing (part 9); a root that still runs again when the way
#                                  back runs — the state 8a83649a leaves once a person's todo
#                                  re-admits it, which the part writes before the way back — keeps the
#                                  id through the boot, which publishes no task of the look, and the
#                                  tester's report with that id is taken (part 10)
#   id hidden                      c-id-hidden, the last step: no look id the run saw is in any body
#                                  of GET /legion/v1/state, of the record route read_record calls or
#                                  of an answer to a report, each read before a look's task is
#                                  published, while it waits untaken beside a turn, after its report
#                                  and after the next look starts, nor in the daemon's whole log of
#                                  the run; the same search over the task texts Envoy handed the
#                                  sessions finds each id; and at least one body read carries
#                                  check.openedAt, and the log holds the line
#                                  `workflow: production check opened`, which every run writes
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), awk, tar and python3, and patch and sha256sum for --control, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/production-check-look-id.sh [--control no-look-id|route-ignores-look-id]
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on — CI's
# service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback
# address, and this script starts none. That server must be this machine's: prerequisites reads
# the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not
# 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything; with --control the
# same guard runs first, before the checkout is copied, and a refusal of the control's run is this
# script's exit 2 as well.
# The broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned
# one this script builds into a directory of its own, started with JetStream on a
# port of the run's own and stopped on any exit. PRODUCTION_CHECK_LOOK_ID_EVIDENCE_DIR (default a
# fresh directory under TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript,
# the nats-server's log, the daemon's own and the driver's output (proof.log); the run's work
# directory, the driver binary among it, is under TMPDIR too, since a pod's own disk is small and
# its TMPDIR names the issue's volume. It needs no kube context, no tmux, no bun and no agent, so it
# runs in a Legion pod, in CI and on a devbox alike. The run around the driver is
# lib/live-daemon-proof.sh's.
#
# --control <name> makes one of the proof's two negative controls, and an empty or unknown name is
# refused with exit 2. This checkout is copied, without .git, .jj, .codegraph and node_modules,
# into a directory of the run's own under TMPDIR (removed on any exit), the control's patch,
# scripts/e2e/controls/production-check-look-id/<name>.patch, is applied to the copy with
# `patch --batch --forward --fuzz=0 -p1`, and the same run is made there, the driver built from
# the copy. Each patch changes one rule and nothing else, and has a test in the build graph that
# applies it to a copy of the package it mutates and compiles it
# (scripts/e2e/docs/control-patches.md). The control passes when that run fails, reaches the last
# step, and each step its list names fails at the assertion named there, with the words named
# there in that assertion's own line:
#   no-look-id             takes the line that gives the look id out of the look's task
#                          (workflow's checkTask), the one text the daemon gives it in. Every
#                          part of late turn, of task ends with its look and of upgrade, and
#                          testing turn behind the close and ended look, fail at look-id ("the
#                          look's task gives no look id"), and id hidden at ids ("no task Envoy
#                          handed a role's session in the run gave a look id")
#                          (//packages/daemon/internal/workflow:control_production_check_look_id_no_look_id).
#   route-ignores-look-id  makes the completion route take a report's look from the turn match
#                          (supervise.Claim.ServingCheck) and ignore its lookId (api's checkReport),
#                          as the route did before the look id: a claim that serves no look of the
#                          named check is refused CHECK_LOOK_NOT_SERVED, and one that does reports
#                          on the look it serves. The steps that hold a report to its look id over
#                          the turn match fail: late turn at part 1's report (409
#                          HANDOFF_ALREADY_RECORDED, the report taken for look 1, which the claim
#                          was left serving) and at part 3's report, testing turn behind the close
#                          at no-id-refusal, ended look at part 1 report, task ends with its look at
#                          part 1's report and upgrade at part 10's report (each 409
#                          CHECK_LOOK_NOT_SERVED: a turn that took no card serves no look), and
#                          upgrade at part 4's and part 9's old-id-refused and part 7's
#                          replaced-id-refused (a pass with a stale look id, taken: "= 200")
#                          (//packages/daemon/internal/api:control_production_check_look_id_route_ignores_look_id).
# A proof.log an earlier run left in PRODUCTION_CHECK_LOOK_ID_EVIDENCE_DIR is removed before the
# control's run, so only that run's steps are read. Its last line is `production check look id
# negative control: PASS|FAIL …` with the control run's evidence directory.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
control=''
control_given=false
while [ $# -gt 0 ]; do
  case "$1" in
    --control)
      if [ $# -lt 2 ]; then
        echo "FAIL setup: --control takes the name of the control patch to plant: no-look-id or route-ignores-look-id" >&2
        exit 2
      fi
      control=$2
      control_given=true
      shift 2
      ;;
    --control=*)
      control=${1#--control=}
      control_given=true
      shift
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --control <name> alone" >&2
      exit 2
      ;;
  esac
done
if [ "$control_given" = true ]; then
  case "$control" in
    no-look-id | route-ignores-look-id) ;;
    '')
      echo "FAIL setup: --control was given an empty name; it takes the control patch to plant: no-look-id or route-ignores-look-id" >&2
      exit 2
      ;;
    *)
      echo "FAIL setup: unknown control '$control': this script plants no-look-id or route-ignores-look-id" >&2
      exit 2
      ;;
  esac
fi
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

test_name=TestProductionCheckLookIDLive

# What each control mutates and the steps its run must fail, each as `<step>|<assertion>|<words>`:
# the assertion it must fail at (the driver's `fails`, which a step of parts names `part <n>
# <assertion>`, or, for the one part no check numbers, `fresh session <assertion>`), and the words
# of that failure, which the assertion's own line must hold. control_file is the file the patch
# mutates, whose hash the evidence keeps.
control_file=''
control_what=''
control_failures=()
case "$control" in
  no-look-id)
    # Each step and each part reads the look id from a look's task before anything else the patch
    # could change, so each fails there.
    control_file=packages/daemon/internal/workflow/check.go
    control_what="the look's task gives no look id"
    no_look_id="the look's task gives no look id"
    control_failures=(
      "late turn|part 1 look-id|$no_look_id"
      "late turn|part 2 look-id|$no_look_id"
      "late turn|part 3 look-id|$no_look_id"
      "late turn|part 4 look-id|$no_look_id"
      "testing turn behind the close|look-id|$no_look_id"
      "ended look|look-id|$no_look_id"
      "task ends with its look|part 1 look-id|$no_look_id"
      "task ends with its look|part 2 look-id|$no_look_id"
      "task ends with its look|part 3 look-id|$no_look_id"
      "task ends with its look|part 4 look-id|$no_look_id"
      "task ends with its look|part 5 look-id|$no_look_id"
      "task ends with its look|part 6 look-id|$no_look_id"
      "task ends with its look|part 7 look-id|$no_look_id"
      "task ends with its look|part 8 look-id|$no_look_id"
      "task ends with its look|part 9 look-id|$no_look_id"
      "task ends with its look|part 10 look-id|$no_look_id"
      "task ends with its look|fresh session look-id|$no_look_id"
      "upgrade|part 1 look-id|$no_look_id"
      "upgrade|part 2 look-id|$no_look_id"
      "upgrade|part 3 look-id|$no_look_id"
      "upgrade|part 4 look-id|$no_look_id"
      "upgrade|part 5 look-id|$no_look_id"
      "upgrade|part 6 look-id|$no_look_id"
      "upgrade|part 7 look-id|$no_look_id"
      "upgrade|part 8 look-id|$no_look_id"
      "upgrade|part 9 look-id|$no_look_id"
      "upgrade|part 10 look-id|$no_look_id"
      "id hidden|ids|no task Envoy handed a role's session in the run gave a look id"
    )
    ;;
  route-ignores-look-id)
    # The steps whose report is held to its look id over the turn match. A report from a turn that
    # took no card of its look's task serves no look (CHECK_LOOK_NOT_SERVED); a claim left serving
    # look 1 has look 2's report taken for look 1, the pending already recorded
    # (HANDOFF_ALREADY_RECORDED); and a pass with a stale look id from the turn of the current
    # look's task is taken (200). Every other step reports from the turn that took its look's card,
    # or on a closed check, which the patch leaves as it was.
    control_file=packages/daemon/internal/api/handoff.go
    control_what="the completion route takes a report's look from the turn match and ignores its lookId"
    control_failures=(
      "late turn|part 1 report|409 HANDOFF_ALREADY_RECORDED"
      "late turn|part 3 report|409 CHECK_LOOK_NOT_SERVED"
      "testing turn behind the close|no-id-refusal|409 CHECK_LOOK_NOT_SERVED"
      "ended look|part 1 report|409 CHECK_LOOK_NOT_SERVED"
      "task ends with its look|part 1 report|409 CHECK_LOOK_NOT_SERVED"
      "upgrade|part 4 old-id-refused|= 200"
      "upgrade|part 7 replaced-id-refused|= 200"
      "upgrade|part 9 old-id-refused|= 200"
      "upgrade|part 10 report|409 CHECK_LOOK_NOT_SERVED"
    )
    ;;
esac

# The negative control's own state, global because its EXIT trap reads it.
control_work=''
control_evidence=''

# control_cleanup prints the negative control's last line through lib/run-verdict.sh, which
# lib/live-daemon-proof.sh sources: PASS only for a control that reached run_end, negative_control's
# last statement, once every step failed where it must. A control a signal ended reads FAIL, never
# the control biting.
control_cleanup() {
  local status=$?
  [ -z "$control_work" ] || rm -rf "$control_work"
  run_verdict "$status" \
    "production check look id negative control: PASS in $((SECONDS - started))s (evidence: $control_evidence)" \
    "production check look id negative control: FAIL at $check after $((SECONDS - started))s (evidence: $control_evidence)"
}

# failed_line is the step's own outcome line in the control run's proof.log: `FAIL <step> at …`.
failed_line() {
  grep -m1 -E "^FAIL $1 at " "$control_evidence/proof.log" || true
}

# assertion_line is the driver's t.Fatalf line of assertion inside step's own output, between its
# `== <step>` and `FAIL <step>` lines; for an assertion `part <n> <name>` or `fresh session <name>`
# of a step of parts, it is the line of <name> inside that part's own output, between its
# `-- <part>:` and `FAIL <part>` lines. Two steps, and two parts, can fail one assertion; for a
# label two parts share (the halves of part 6 of upgrade, of part 10 of task ends with its look),
# it is the line of the first.
assertion_line() {
  awk -v step="$1" -v assertion="$2" '
    BEGIN {
      part = ""; name = assertion
      if (match(assertion, /^(part [0-9]+|fresh session) /)) { part = substr(assertion, 1, RLENGTH - 1); name = substr(assertion, RLENGTH + 1) }
    }
    $0 == "== " step { inside = 1; in_part = 0; next }
    !inside { next }
    index($0, "FAIL " step " at ") == 1 { exit }
    part != "" && index($0, "-- " part ": ") == 1 { in_part = 1; next }
    part != "" && in_part && index($0, "FAIL " part " at ") == 1 { in_part = 0; next }
    $0 ~ /production_check_look_id_live_test\.go:[0-9]+: / {
      if ((part != "" && in_part && index($0, ": " name ": ")) || index($0, ": " assertion ": ")) { print; exit }
    }
  ' "$control_evidence/proof.log"
}

# negative_control makes the run over a copy of this checkout with the control's patch applied, in
# a subshell of its own — live_daemon_proof ends the shell it runs in, and its EXIT trap and its end
# mark are that subshell's — and then reads that run's proof.log for each step's own failure.
negative_control() {
  local patch_file status expected step assertion words line detail failed_at tool db_host
  started=$SECONDS
  control_evidence=${PRODUCTION_CHECK_LOOK_ID_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-production-check-look-id-control-evidence.XXXXXXXX")}
  mkdir -p "$control_evidence"
  trap control_cleanup EXIT
  transcript_to "$control_evidence/negative-control.log"

  begin control-tree
  # The control run's own prerequisites read the DSN too, but only after the copy below; a DSN it
  # would refuse is refused here first, with the same guard and the same exit 2.
  [ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
    refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon migrates and runs on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
  for tool in tar patch sha256sum python3; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  # require_loopback_dsn in lib/loopback-dsn.sh says why a caller of the loopback guard clears
  # these three, and why the call comes after the tool check above. The call names the variable
  # and not its value (require_loopback_env), so a run under `bash -x` traces no DSN.
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE
  require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops a database there" ||
    refuse "$db_host"
  patch_file=$root/scripts/e2e/controls/production-check-look-id/$control.patch
  [ -f "$patch_file" ] || fail "the control patch $patch_file is missing from this checkout"
  control_work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-production-check-look-id-control.XXXXXXXX")
  (set -o pipefail; tar -C "$root" --exclude=.git --exclude=.jj --exclude=.codegraph --exclude=node_modules -cf - . | tar -x -C "$control_work") ||
    fail "could not copy this checkout into $control_work"
  patch --batch --forward --fuzz=0 -p1 -d "$control_work" <"$patch_file" ||
    fail "the control patch $control does not apply to this checkout"
  cp "$patch_file" "$control_evidence/control.patch"
  sha256sum "$patch_file" "$control_work/$control_file" >"$control_evidence/control-source.sha256"
  note "this checkout copied to $control_work, the control patch $control applied: $control_what"
  pass

  # The evidence directory may be one an earlier run used: its proof.log would answer for steps
  # this run never reached.
  rm -f "$control_evidence/proof.log"
  set +e
  (
    set -e
    root=$control_work
    live_daemon_proof "production check look id with the control $control" production-check-look-id-control "$test_name" "$control_evidence"
  )
  status=$?
  set -e
  # A refusal of the caller's input inside the control's run is this script's refusal too, not a
  # failure the control planted; the refusal's own line is in that run's transcript.
  if [ "$status" -eq 2 ]; then
    check='control-run'
    exit 2
  fi

  begin negative-control
  [ "$status" -ne 0 ] || fail "the run with the control $control planted passed every step, so this proof tells that mutant ($control_what) from this checkout in nothing"
  grep -q '^== id hidden$' "$control_evidence/proof.log" 2>/dev/null ||
    fail "the run with the control $control planted reached no last step: it failed before its proof; see $control_evidence/transcript.log"
  for expected in "${control_failures[@]}"; do
    IFS='|' read -r step assertion words <<<"$expected"
    line=$(failed_line "$step")
    [ -n "$line" ] || fail "$step passed with the control $control planted; it was to fail at $assertion"
    failed_at=${line#"FAIL $step at "}
    failed_at=${failed_at% (*}
    case ", $failed_at, " in
      *", $assertion, "*) ;;
      *) fail "$step failed with the control $control planted, but not at $assertion: $line" ;;
    esac
    detail=$(assertion_line "$step" "$assertion")
    case "$detail" in
      *"$words"*) ;;
      *) fail "$step failed with the control $control planted at $assertion, but not with \"$words\": ${detail:-no line of that assertion}" ;;
    esac
    note "$step: $assertion"
    note "  ${detail#"${detail%%[![:space:]]*}"}"
  done
  pass
  run_end
}

if [ -z "$control" ]; then
  live_daemon_proof 'production check look id' production-check-look-id "$test_name" \
    "${PRODUCTION_CHECK_LOOK_ID_EVIDENCE_DIR:-}"
else
  negative_control
fi
