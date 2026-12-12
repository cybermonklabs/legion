#!/usr/bin/env bash
# The live proof that a phase task a claim's reported background work holds is named on the held
# claim's record, that the holder is told once for each hold, and that a report saying no
# background work runs makes each claim it held decide its task at once, on the daemon's rig
# (packages/daemon/internal/daemon/RIG.md). The drivers are
# packages/daemon/internal/daemon/background_hold_live_test.go, one test for each case, which this
# script builds with `-tags e2e` and runs on lib/live-rig.sh's run, every pane's turns answered by
# the driver's scripted stand-in:
#
#   hold-named     TestBackgroundHoldIsNamedLive: (a) a tester's running async job holds the
#                  implementer's phase task, and the implementer's pendingTask, read through the
#                  plugin's own daemon client (scripts/e2e/background-hold-client.ts), names the
#                  hold, the tester, the kind async-job and the report's time; (b) the
#                  implementer's own running subagent holds its own task, and the hold names the
#                  implementer; (c) the tester's report that nothing runs, while another turn still
#                  holds the task, leaves the task pending and the hold gone from it; (d) the client
#                  of the contract before the hold's entry, from the tree of older_client below
#                  with its own `bun install --frozen-lockfile`, is served the task without the hold
#                  and parses it.
#   holder-told    TestBackgroundHoldHolderIsToldLive: (a) one plain message reaches the tester's
#                  role topic for its job's hold, naming the implementer's task, the kind and what
#                  ends the wait; none more for (b) later decisions and a daemon restart, or (c) a
#                  refreshed report; one more for (d) new kinds and for (e) a hold that clears and
#                  comes back; (f) the implementer's own subagent holding its own task says so; (g)
#                  a turn whose report is owed holds the task for the grace and sends nothing.
#   clear-resends  TestBackgroundHoldClearDecidesLive, every report posted by the driver as the
#                  claim's session, with every worker idle and past its report grace and no
#                  observation sweep or probe in the window: (a) within 5 s of a clearing report's
#                  receipt one decision line names the holder, the receipt and the held claim, and
#                  its task is sent; (b) one clearing report decides both claims it held; (c) a
#                  clear under another claim's turn decides, sends nothing, and the task goes at
#                  that turn's end; (d) a report of a claim that held nothing decides nothing.
#
# Each step prints `== <step>`, what it read and `ok <step> (<s>s)`, or `FAIL <step> at
# <assertion> (<s>s)`, and the next step runs. Each case's first step reads the daemon's line that
# its task holds on background activity before its own assertion, so a task that never reached the
# hold fails there, at `gate`.
#
# The proof's boundary: the daemon is `run`, the function `legion start` calls, inside the
# driver's process, and the rig's runtime adopts no working copy (localRuntime.AdoptWorkingCopy is
# nothing to do), so this proof claims nothing about jj's adoption of the working copy an issue's
# roles share.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), awk, tar, python3 and bun, after `bun install --frozen-lockfile` at the
# checkout's root, with no model key named (the panes take the stand-in, and lib/live-rig.sh
# refuses a stand-in run that names one), as
#   LEGION_OMP_PATH=/opt/omp/bin/omp \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/background-hold.sh [--case <case> [--control-commit <sha>]]
# Its inputs are live-rig-smoke.sh's (LEGION_TEST_PG_DSN, LEGION_OMP_PATH, LEGION_E2E_NATS_BIN,
# LIVE_RIG_TEST_TIMEOUT), and BACKGROUND_HOLD_EVIDENCE_DIR, the evidence directory (default a
# fresh one under TMPDIR), which the hosted row names. The run fetches each commit it needs from
# the checkout's git when it holds it, else from the public repository, into a git repository of
# its own, and writes nothing to the checkout's git.
#
# --case <case> runs that case on this checkout: one run of lib/live-rig.sh, whose last line is
# `background hold <case> e2e: PASS|FAIL …`. hold-named first takes the tree of the commit this
# change began from (older_client, below) for its row (d)'s client.
#
# --case <case> --control-commit <sha> is that case's negative control: the tree of <sha>, a full
# commit, fetched one commit deep (live_rig_fetch, which fetches from the public repository a
# commit a hosted checkout one commit deep lacks), with this checkout's files of control_files
# laid over it and its own `bun install --frozen-lockfile`. No production file of the change is
# laid: the daemon, `legion` and both plugins are that commit's, and only the rig's files this
# proof changes, this driver and the client are this checkout's; the tree pins the listener and
# the grants this checkout pins, so the driver checks the same ones. The run is lib/live-rig.sh's
# over that tree, expecting the driver to fail: its last line, `background hold <case> control at
# <sha> e2e: PASS …`, says only that the driver ran there, past every prerequisite, the pinned
# listener's build, its own build and the teardown, and was not skipped. Whether it failed where
# the control must is read from its proof.log by the run with no --case.
#
# With no argument, the script runs itself again, in a child process with an evidence directory of
# its own under the evidence directory, once for each case on this checkout and once for each
# case's control at baseline. It prints `ok <case>` for each case whose run passed, and
# `ok <case>-control` for each control whose driver ran, failed, and failed first at its first
# step's named assertion (control_row), on the listener and grants this checkout pins; a control
# that failed at a build, a pin check, a sign-in, a skip, a pattern that matched no test or any
# other step or assertion fails. Its last line is `background hold e2e: PASS in <n>s (evidence:
# <dir>)` only when all six hold, and otherwise `background hold e2e: FAIL at <check> …`. Any
# other argument is refused with exit 2.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

# The commit before the change, the head of main this branch last merged: the controls' tree. A
# merge of main moves it to the merged head, so a control's tree differs from this checkout's by
# the change alone.
baseline=398b70c60159342a5175dc81bf6a27d3dfde8aac

# The commit this change began from, whose client states a contract below the hold's entry
# whichever order a build numbers the entries in: an unstamped driver numbers them by id, and
# entries main merged after this commit can carry later ids than the hold's.
older_client=213d0c339d6b936cf04434e3537654369fa8be38

cases=(hold-named holder-told clear-resends)

# The files a control lays over its tree: the drivers, the rig's files this proof changes, the
# untagged reader they read with, and the client. The tree's own pins are the ones this checkout
# names, so the control's driver checks the same listener and grants.
control_files=(
  packages/daemon/internal/daemon/background_hold_live_test.go
  packages/daemon/internal/daemon/rig_live_test.go
  packages/daemon/internal/daemon/rig_runtime_live_test.go
  packages/daemon/internal/daemon/localruntime_live_test.go
  packages/daemon/internal/daemon/rig_role_message_test.go
  scripts/e2e/background-hold-client.ts
)

# case_test CASE prints the driver's test of CASE.
case_test() {
  case $1 in
    hold-named) echo TestBackgroundHoldIsNamedLive ;;
    holder-told) echo TestBackgroundHoldHolderIsToldLive ;;
    clear-resends) echo TestBackgroundHoldClearDecidesLive ;;
  esac
}

# control_row CASE prints the first step of CASE and the assertion its control must fail at: the
# record names no hold, no message reaches any role topic, no decision line comes.
control_row() {
  case $1 in
    hold-named) echo 'the-testers-async-job-is-named-on-the-implementers-task pending-hold' ;;
    holder-told) echo 'the-testers-async-job-tells-the-tester-once one-message' ;;
    clear-resends) echo 'a-clearing-report-sends-the-held-task decision-line' ;;
  esac
}

check=setup
case_name=''
control_commit=''
control_given=false
while [ $# -gt 0 ]; do
  case "$1" in
    --case)
      [ $# -ge 2 ] || refuse "--case takes one of: ${cases[*]}"
      case_name=$2
      shift 2
      ;;
    --case=*)
      case_name=${1#--case=}
      shift
      ;;
    --control-commit)
      [ $# -ge 2 ] || refuse "--control-commit takes the full commit the control's tree is taken from"
      control_commit=$2
      control_given=true
      shift 2
      ;;
    --control-commit=*)
      control_commit=${1#--control-commit=}
      control_given=true
      shift
      ;;
    *) refuse "unknown argument '$1': this script takes --case <case> and --control-commit <sha>, or nothing" ;;
  esac
done
if [ -n "$case_name" ] && [ -z "$(case_test "$case_name")" ]; then
  refuse "--case '$case_name' is none of: ${cases[*]}"
fi
if [ "$control_given" = true ]; then
  [ -n "$case_name" ] || refuse "--control-commit runs one case's control: name the case with --case"
  [[ $control_commit =~ ^[0-9a-f]{40}$ ]] ||
    refuse "--control-commit '$control_commit' is no full commit: a checkout one commit deep resolves no other name"
fi

# The tree a case takes, and its work directory, global because the EXIT trap reads it.
tree=''
tree_work=''

# case_cleanup removes the tree a case took and keeps the run's status: lib/live-rig.sh's own run,
# in its subshell, has printed the run's last line already.
case_cleanup() {
  local status=$?
  if [ -n "$tree_work" ]; then
    rm -rf -- "$tree_work" || echo "the run could not remove its tree's work directory $tree_work" >&2
  fi
  exit "$status"
}

# archived_tree SHA LAY LOG takes the tree of SHA into a work directory of the run's own: SHA
# fetched one commit deep into a git repository there (live_rig_fetch) and checked out detached
# at "$tree_work/tree"; with LAY `lay`, this checkout's control_files laid over it; and its own
# `bun install --frozen-lockfile`. Every fetch and install is logged to LOG. It sets tree.
archived_tree() {
  local sha=$1 lay=$2 log=$3 file from
  tree_work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-background-hold-tree.XXXXXXXX")
  tree=$tree_work/tree
  : >"$log"
  git init -q "$tree_work/repo" >>"$log" 2>&1 || fail "could not make the run's own git repository in $tree_work"
  from=$(live_rig_fetch "$tree_work/repo" "$root" "$sha" "$tree" 2>>"$log") ||
    fail "could not fetch $sha from $(live_rig_fetch_source "$root" "$sha"); see $log"
  note "fetched $sha (from: $from) and checked it out detached at $tree"
  if [ "$lay" = lay ]; then
    for file in "${control_files[@]}"; do
      [ -f "$root/$file" ] || fail "this checkout has no $file to lay over the tree of $sha"
      if ! mkdir -p "$(dirname "$tree/$file")" || ! cp "$root/$file" "$tree/$file"; then
        fail "could not lay $file over the tree of $sha"
      fi
    done
    note "laid this checkout's ${#control_files[@]} files over it: ${control_files[*]}"
  fi
  (cd "$tree" && bun install --frozen-lockfile) >>"$log" 2>&1 ||
    fail "bun install --frozen-lockfile in the tree of $sha failed; see $log"
  note "gave it node_modules of its own (bun install --frozen-lockfile); see $log"
}

# run_case runs case_name once: on this checkout, or on the tree of control_commit. lib/live-rig.sh's
# run is made in a subshell of its own, whose EXIT trap prints the run's last line, so this shell's
# own trap removes the tree after it (run-verdict.sh says why such a run marks its own end).
run_case() {
  local test evidence
  test=$(case_test "$case_name")
  evidence=${BACKGROUND_HOLD_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-background-hold-$case_name-evidence.XXXXXXXX")}
  mkdir -p "$evidence"
  trap case_cleanup EXIT
  if [ -z "$control_commit" ]; then
    if [ "$case_name" = hold-named ]; then
      begin older-client
      archived_tree "$older_client" bare "$evidence/older-client.log"
      export BACKGROUND_HOLD_OLDER_CLIENT_ROOT="$tree"
      pass
    fi
    (
      live_rig_proof "background hold $case_name" "background-hold-$case_name" "^$test\$" "$evidence" pass standin
    )
  else
    begin control-tree
    archived_tree "$control_commit" lay "$evidence/control-tree.log"
    export BACKGROUND_HOLD_OLDER_CLIENT_ROOT="$tree"
    pass
    (
      root=$tree
      live_rig_proof "background hold $case_name control at ${control_commit:0:12}" "background-hold-$case_name-control" "^$test\$" "$evidence" fail standin
    )
  fi
}

# The run's own state, global because its EXIT trap reads it.
started=$SECONDS
evidence=''
why=''
child_status=0

# orchestrate_cleanup prints the run's last line through lib/run-verdict.sh: PASS only for a run
# that reached run_end, orchestrate's last statement, once every case and control held.
orchestrate_cleanup() {
  local status=$?
  run_verdict "$status" \
    "background hold e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "background hold e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}

# run_child DIR CASE [CONTROL] runs this script again, in a child process, with `--case CASE` and,
# where CONTROL is given, `--control-commit CONTROL`, and DIR as its evidence directory, its output
# kept as DIR/run.log and shown under the check. A proof.log an earlier run left in DIR is removed
# first, so only this run's driver is read. It sets child_status, and why where the child failed.
# `line` is local: the start-settings reader (lib/start-settings.test.ts) gives a variable that a
# `read` fills from a shell's output the taint of a word that may name a shell, and a global
# `line` would carry that taint into every scanned script that reads a `line` of its own.
run_child() {
  local dir=$1 name=$2 control=${3:-} line
  mkdir -p "$dir"
  rm -f -- "$dir/proof.log" "$dir/run.log"
  set +e
  BACKGROUND_HOLD_EVIDENCE_DIR=$dir bash "$root/scripts/e2e/background-hold.sh" --case "$name" \
    ${control:+--control-commit} ${control:+"$control"} 2>&1 |
    tee "$dir/run.log" | while IFS= read -r line; do printf '   | %s\n' "$line"; done
  child_status=${PIPESTATUS[0]}
  set -e
  if [ "$child_status" -ne 0 ]; then
    local run="the run of $name"
    [ -z "$control" ] || run="the run of $name's control at $control"
    why="$run exited $child_status; its last line: $(tail -n 1 "$dir/run.log")"
    return 1
  fi
}

# control_held CASE DIR holds that the control run in DIR failed where CASE's control must: its
# driver ran (not skipped, the pattern matched), failed, reached its first step, and that step
# failed first at its named assertion (control_row), the assertion's own line inside the step's
# output; and the run built the listener and the grants this checkout pins. It sets why where it
# did not.
control_held() {
  local name=$1 dir=$2 test row step assertion line detail pinned
  test=$(case_test "$name")
  row=$(control_row "$name")
  step=${row% *}
  assertion=${row#* }
  if [ ! -f "$dir/proof.log" ]; then
    why="the control wrote no proof.log: it stopped before its driver ran; see $dir/transcript.log"
    return 1
  fi
  for pinned in "listener: $(live_rig_pin PinnedRelease) $(live_rig_pin PinnedRevision)" \
    "grants: $(live_rig_pin PinnedGrantsRelease) $(live_rig_pin PinnedGrantsRevision)"; do
    if ! grep -qxF "$pinned" "$dir/listener.txt" 2>/dev/null; then
      why="the control did not build what this checkout pins ($pinned); see $dir/listener.txt"
      return 1
    fi
  done
  if ! grep -qxF "=== RUN   $test" "$dir/proof.log"; then
    why="the control's driver ran no $test: the pattern matched nothing; see $dir/proof.log"
    return 1
  fi
  if grep -q -- "^--- SKIP: $test (" "$dir/proof.log"; then
    why="the control's driver skipped $test, so it proved nothing; see $dir/proof.log"
    return 1
  fi
  if ! grep -q -- "^--- FAIL: $test (" "$dir/proof.log"; then
    why="the control's driver did not fail over $baseline, so the proof tells that commit from this checkout in nothing"
    return 1
  fi
  if ! grep -qxF "== $step" "$dir/proof.log"; then
    why="the control's driver failed before its first step $step, at its setup (a build, a sign-in, a pin check or a pane that never came up); see $dir/proof.log"
    return 1
  fi
  if ! line=$(grep -m1 -E "^(ok|FAIL) $step " "$dir/proof.log"); then
    why="the control's first step $step printed no outcome; see $dir/proof.log"
    return 1
  fi
  case "$line" in
    "FAIL $step at $assertion ("*) ;;
    *)
      why="the control's first step $step was to fail at $assertion, and printed: $line"
      return 1
      ;;
  esac
  # The assertion's own sentence is the driver's t.Fatalf line inside the step's own output, between
  # its `== <step>` and its `FAIL <step>` lines.
  detail=$(awk -v step="$step" -v said=": $assertion: " '
    $0 == "== " step { inside = 1; next }
    inside && index($0, "FAIL " step " at ") == 1 { exit }
    inside && $0 ~ /_test\.go:[0-9]+: / && index($0, said) { print; exit }
  ' "$dir/proof.log")
  if [ -z "$detail" ]; then
    why="the control's first step printed $line, and its output holds no line of that assertion; see $dir/proof.log"
    return 1
  fi
  note "$line"
  note "  ${detail#"${detail%%[![:space:]]*}"}"
}

# orchestrate runs every case on this checkout and every case's control at baseline, each in a
# child of its own (run_child), and judges each: a case by its run's own verdict, a control by
# control_held. Every one runs whatever the one before did; the run fails at the first that did not
# hold, once all have run.
orchestrate() {
  local name
  local -a failed=()
  evidence=${BACKGROUND_HOLD_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-background-hold-evidence.XXXXXXXX")}
  mkdir -p "$evidence"
  trap orchestrate_cleanup EXIT
  transcript_to "$evidence/transcript.log"
  begin setup
  note "every case on this checkout ($(git -C "$root" rev-parse HEAD 2>/dev/null || echo 'a checkout git names no HEAD of')), then each case's control on the tree of $baseline"
  note "the listener this checkout pins: $(live_rig_pin PinnedRelease) ($(live_rig_pin PinnedRevision)); the grants: $(live_rig_pin PinnedGrantsRelease) ($(live_rig_pin PinnedGrantsRevision))"
  pass
  for name in "${cases[@]}"; do
    begin "$name"
    if run_child "$evidence/$name" "$name"; then
      pass
    else
      [ "$child_status" -ne 2 ] || refuse "$why"
      echo "FAIL $check: $why" >&2
      failed+=("$check")
    fi
  done
  for name in "${cases[@]}"; do
    begin "$name-control"
    if run_child "$evidence/$name-control" "$name" "$baseline" &&
      control_held "$name" "$evidence/$name-control"; then
      pass
    else
      [ "$child_status" -ne 2 ] || refuse "$why"
      echo "FAIL $check: $why" >&2
      failed+=("$check")
    fi
  done
  if [ "${#failed[@]}" -gt 0 ]; then
    note "did not hold: ${failed[*]}"
    check=${failed[0]}
    exit 1
  fi
  run_end
}

if [ -z "$case_name" ]; then
  orchestrate
else
  run_case
fi
