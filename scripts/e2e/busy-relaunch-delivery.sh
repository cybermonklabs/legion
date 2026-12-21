#!/usr/bin/env bash
# The live proof that a task given to a worker in a turn reaches it once, that the turn which takes
# a task settles it, that a newer task takes the place of one a turn took, and that a relaunched
# process reads what the relaunch ended in the first task it takes.
# The whole daemon is booted by the function `legion start` calls, over a real PostgreSQL and
# a real nats-server, and five real `omp --mode rpc` panes run under it — the real `legion
# worker-shim`, this checkout's `legion`, and this checkout's @sjawhar/pi-envoy and
# @sjawhar/pi-legion in an Oh My Pi profile of the run's own — against HTTP model stand-ins of the
# driver's own. The daemon publishes each task to the claim's role over Envoy: each pane takes it
# as a card from this checkout's Envoy listener, on a natsd of the run's own, and Oh My Pi writes
# the card's take on the worker stream (packages/daemon/internal/daemon/busy_relaunch_live_test.go,
# which this script builds with `-tags e2e`, live_agent_proof_test.go's paneEnvoy, and
# localruntime_live_test.go, the runtime that starts a pane with no tmux). Each step prints
# `== <name>`, what it observed and `ok <name>`, or `FAIL <name> at <assertion>`; each runs on its
# own, so one that fails does not keep the next from running, and the run fails when any step
# failed.
#
#   busy-late-turn               a phase worker's task whose turn runs past the daemon's bound for
#                                the take of a published task: the task reads confirmed while the
#                                turn runs, nothing is charged, it is published once, one turn
#                                carries it, and that turn's end retires it
#   busy-own-turn                a task queued while a turn of Oh My Pi's own runs — the one an
#                                `async` bash job's result starts — is published once, read once at
#                                that turn's next step, and retired
#   newer-task                   a task `legion claims deliver` queues during a late turn is taken,
#                                is published naming the task that turn took as the one it
#                                replaces, and is read once
#   idle-control                 a worker in no turn takes its task at once, with one publish and
#                                nothing charged
#   relaunch-subagent-worker     a phase worker holding no task dies while a `task` subagent runs:
#                                the first task the relaunched process takes names the subagent and
#                                the death, and the claim row's ended_work records it
#   relaunch-subagent-architect  the same for a root architect, holding no task and then holding
#                                one in its turn, with the catch-up notice opening with the sentence
#   relaunch-task                a worker dies in its task's turn with an `async` bash job running:
#                                the claim row records the turn and the job, and the task is
#                                published again behind the sentence naming both
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), awk, bash, tar, bun and python3, and patch and sha256sum for --control, as
#   LEGION_OMP_PATH=/opt/omp/bin/omp \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/busy-relaunch-delivery.sh [--control]
# LEGION_OMP_PATH is required and names the Oh My Pi every pane runs, an absolute executable: this
# proof launches real agents, and no pin is guessed for it. In a Legion worker pod that binary is
# the fleet's build rather than the branch's fetch, and the driver prints which build it ran.
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on — CI's
# service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback
# address, and this script starts none. That server must be this machine's: prerequisites reads
# the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not
# 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything; with --control the
# same guard runs first, before the checkout is copied, and a refusal of the control's run is this
# script's exit 2 as well.
# The broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned
# one this script builds into a directory of its own, started with JetStream on a
# port of the run's own and stopped on any exit. BUSY_RELAUNCH_DELIVERY_EVIDENCE_DIR (default a
# fresh directory under TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript,
# the nats-server's log, the daemon's own, the Envoy listener's and natsd's, each pane's output and
# the driver's output; the run's work directory, the driver binary among it, is under TMPDIR too,
# since a pod's own disk is small and its TMPDIR names the issue's volume. The driver builds
# `legion`, the Envoy listener and natsd, and packs the two plugins from the checkout this script
# names it (LEGION_E2E_REPO_ROOT), so it needs bun and that checkout's node_modules. It needs no
# kube context and no tmux — the panes are child process groups of the driver — so it runs in a
# Legion pod and on a devbox alike. The run around the driver is lib/live-daemon-proof.sh's.
#
# --control is the negative control. This checkout is copied, without .git, .jj, .codegraph and
# node_modules, into a directory of the run's own under TMPDIR (removed on any exit), `bun install
# --frozen-lockfile --ignore-scripts` gives the copy node_modules of its own, and each planted patch
# of scripts/e2e/controls/busy-relaunch-delivery/ is applied to the copy with `patch --batch
# --forward --fuzz=0 -p1`, each breaking the one rule a step proves:
#   newer-waits     the daemon holds a newer task behind a task a turn took, so newer-task fails at
#                   accepted (`a delivery is already pending`)
#   no-kind-words   the relaunch sentence names no kind of background work, so
#                   relaunch-subagent-worker and relaunch-subagent-architect fail at sentence
#   no-ended-work   the store writes no claim row's ended_work, so relaunch-task fails at claim-row,
#                   which it reads before its sentence
# The same run is then made there, the driver, `legion`, the listener and both plugins built from
# the copy. The control passes when that run fails, reaches the last step, and each of those four
# steps fails at its assertion; what busy-late-turn, busy-own-turn and idle-control did there is
# printed as it came. A proof.log an earlier run left in BUSY_RELAUNCH_DELIVERY_EVIDENCE_DIR is
# removed before the control's run, so only that run's steps are read. Its last line is `busy
# relaunch delivery negative control: PASS|FAIL …` with that run's evidence directory.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
control=false
while [ $# -gt 0 ]; do
  case "$1" in
    --control)
      control=true
      shift
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --control alone" >&2
      exit 2
      ;;
  esac
done
if [ -z "${LEGION_OMP_PATH:-}" ]; then
  echo "FAIL setup: LEGION_OMP_PATH is required: it names the Oh My Pi every pane of this proof runs (an absolute executable path). This proof launches real agents and guesses no build." >&2
  exit 1
fi
if [ ! -x "$LEGION_OMP_PATH" ]; then
  echo "FAIL setup: LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an executable file" >&2
  exit 1
fi
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

test_name=TestABusyAgentIsSentItsTaskOnceAndARelaunchSaysWhatItEndedLive

# The planted patches the control applies, and the steps they must fail, each with the assertion
# it must fail at (the driver's `fails`).
control_patches=(newer-waits no-kind-words no-ended-work)
control_failures=(
  'newer-task accepted'
  'relaunch-subagent-worker sentence'
  'relaunch-subagent-architect sentence'
  'relaunch-task claim-row'
)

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
    "busy relaunch delivery negative control: PASS in $((SECONDS - started))s (evidence: $control_evidence)" \
    "busy relaunch delivery negative control: FAIL at $check after $((SECONDS - started))s (evidence: $control_evidence)"
}

# negative_control makes the run over a copy of this checkout with every planted patch applied, in
# a subshell of its own — live_daemon_proof ends the shell it runs in, and its EXIT trap and its end
# mark are that subshell's — and then reads that run's proof.log for each step's own failure.
negative_control() {
  local name patch_file status expected step assertion line detail tool db_host
  started=$SECONDS
  control_evidence=${BUSY_RELAUNCH_DELIVERY_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-busy-relaunch-delivery-control-evidence.XXXXXXXX")}
  mkdir -p "$control_evidence"
  trap control_cleanup EXIT
  transcript_to "$control_evidence/negative-control.log"

  begin control-tree
  # The control run's own prerequisites read the DSN too, but only after the copy and the install
  # below; a DSN it would refuse is refused here first, with the same guard and the same exit 2.
  [ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
    refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon migrates and runs on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
  for tool in tar bun patch sha256sum python3; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  # require_loopback_dsn in lib/loopback-dsn.sh says why a caller of the loopback guard clears
  # these three, and why the call comes after the tool check above. The call names the variable
  # and not its value (require_loopback_env), so a run under `bash -x` traces no DSN.
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE
  require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops a database there" ||
    refuse "$db_host"
  control_work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-busy-relaunch-delivery-control.XXXXXXXX")
  (set -o pipefail; tar -C "$root" --exclude=.git --exclude=.jj --exclude=.codegraph --exclude=node_modules -cf - . | tar -x -C "$control_work") ||
    fail "could not copy this checkout into $control_work"
  : >"$control_evidence/control-source.sha256"
  for name in "${control_patches[@]}"; do
    patch_file=$root/scripts/e2e/controls/busy-relaunch-delivery/$name.patch
    [ -f "$patch_file" ] || fail "the control patch $patch_file is missing from this checkout"
    patch --batch --forward --fuzz=0 -p1 -d "$control_work" <"$patch_file" ||
      fail "the control patch $name does not apply to this checkout"
    cp "$patch_file" "$control_evidence/$name.patch"
    sha256sum "$patch_file" >>"$control_evidence/control-source.sha256"
  done
  (cd "$control_work" && bun install --frozen-lockfile --ignore-scripts) >"$control_evidence/bun-install.log" 2>&1 ||
    fail "bun install in the copy failed; see $control_evidence/bun-install.log"
  note "this checkout copied to $control_work with node_modules of its own, and the control patches ${control_patches[*]} applied"
  pass

  # The evidence directory may be one an earlier run used: its proof.log would answer for steps
  # this run never reached.
  rm -f "$control_evidence/proof.log"
  set +e
  (
    set -e
    root=$control_work
    export LEGION_E2E_REPO_ROOT="$control_work"
    live_daemon_proof "busy relaunch delivery with its control patches" busy-relaunch-delivery-control "$test_name" "$control_evidence"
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
  [ "$status" -ne 0 ] || fail "the run with the control patches planted passed every step, so this proof tells them from this checkout in nothing"
  grep -q '^== relaunch-task$' "$control_evidence/proof.log" 2>/dev/null ||
    fail "the run with the control patches planted reached no last step: it failed before its proof; see $control_evidence/transcript.log"
  for expected in "${control_failures[@]}"; do
    step=${expected% *}
    assertion=${expected#* }
    line=$(grep -m1 -E "^FAIL $step at " "$control_evidence/proof.log") ||
      fail "$step passed with the control patches planted; it was to fail at $assertion"
    case "$line" in
      "FAIL $step at $assertion ("*) ;;
      *) fail "$step failed with the control patches planted elsewhere than at $assertion: $line" ;;
    esac
    # The assertion's own sentence is the driver's t.Fatalf line inside that step's own output,
    # between its `== <step>` and its `FAIL <step>` lines: two steps can fail one assertion.
    detail=$(awk -v step="$step" -v said=": $assertion: " '
      $0 == "== " step { inside = 1; next }
      inside && index($0, "FAIL " step " at ") == 1 { exit }
      inside && $0 ~ /busy_relaunch_live_test\.go:[0-9]+: / && index($0, said) { print; exit }
    ' "$control_evidence/proof.log")
    note "$line"
    note "  ${detail#"${detail%%[![:space:]]*}"}"
  done
  for step in busy-late-turn busy-own-turn idle-control; do
    line=$(grep -m1 -E "^(ok|FAIL) $step " "$control_evidence/proof.log") || line="no outcome for $step"
    note "as it came: $line"
  done
  pass
  run_end
}

if [ "$control" = false ]; then
  live_daemon_proof 'busy relaunch delivery' busy-relaunch-delivery "$test_name" \
    "${BUSY_RELAUNCH_DELIVERY_EVIDENCE_DIR:-}"
else
  negative_control
fi
