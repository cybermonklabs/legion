#!/usr/bin/env bash
# The live proof that the whole daemon keeps a prompt its agent parks behind a run of its own as
# the task's held prompt, and settles the task from that prompt's turn (dispatch://INFRA-7662). The
# whole daemon is booted by the function `legion start` calls, over a real PostgreSQL and a real
# nats-server, afresh for each step, with the machines on the wall clock and
# worker_rpc_timeout_seconds at 3 s, and driven only as production drives it: the operator's
# deliver route (POST /legion/v1/operator/claims/<token>/deliver) gives the architect of a root in
# accepting, whose claim holds no other task, the pending task and the newer task, and the
# daemon's worker stream carries the architect's agent, a raw shim of the driver's own that answers
# the protocol negotiation and get_state as the real shim and Oh My Pi do, answers no prompt by
# itself, and carries a delivery as the real shim's dedupe does. Every result is read back from the
# operator's claim listing, from the daemon's log, read by the lines' text, and from what the
# daemon sent — or did not send — to the shim's connection
# (packages/daemon/internal/daemon/parked_prompt_live_test.go, which this script builds with
# `-tags e2e`). Each step prints `== <name>`, what it observed and `ok <name>`, or
# `FAIL <name> at <assertion>` beside one record `ASSERTION <name>|<assertion>|<words>`; each runs
# on its own, so one that fails does not keep the next from running, and the run fails when any
# step failed. Steps 1 to 5 share a setup that asserts nothing: the pending task's prompt reaches
# the shim, which starts a run of its own at once and gives the prompt no answer.
#
#   the newer task during the send  before the send's wait runs out, a newer operator's task is
#                                   refused 409 `a delivery is already pending`, and the pending
#                                   task keeps its id
#   the hold                        the send's wait runs out with the run still going: the log
#                                   holds the held line for the delivery and no lost line, the
#                                   claim counts no failed send, and a newer task is still refused
#   the turn that settles the task  the run ends, the shim answers the prompt and runs its turn,
#                                   whose result retires the task as served, charged nothing, from
#                                   one prompt; last, the hold-end line names the end `result`
#   the turn that never starts      the run ends and no turn starts: nothing is sent within one wait
#                                   of the run's end; the daemon then asks get_state, the shim
#                                   answers not streaming, and only then does the task go again,
#                                   under the same delivery id
#   the late busy refusal           during the run the shim refuses the prompt with code
#                                   session_busy: the hold-end line names the end `refusal`, and the
#                                   task goes again when the run ends, charged nothing
#   the lost connection             a setup of its own with no run: the prompt reaches the idle
#                                   shim, which closes its connection; the lost line and one failed
#                                   send are recorded, and the task goes again at the next hello
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), awk, tar and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/parked-prompt.sh [--base-commit <rev>]
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on — CI's
# service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback
# address, and this script starts none. That server must be this machine's: prerequisites reads
# the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not
# 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything; with
# --base-commit the same guard runs first, before the base tree is taken, and a refusal of the base
# run is this script's exit 2 as well.
# The broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned
# one this script installs with `go install` into a GOBIN of its own, started with JetStream on a
# port of the run's own and stopped on any exit. PARKED_PROMPT_EVIDENCE_DIR (default a fresh
# directory under TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript, the
# nats-server's log, the daemon's own and the driver's output (proof.log); the run's work
# directory, the driver binary among it, is under TMPDIR too, since a pod's own disk is small and
# its TMPDIR names the issue's volume. It needs no kube context, no tmux, no bun and no agent, so it
# runs in a Legion pod, in CI and on a devbox alike. The run around the driver is
# lib/live-daemon-proof.sh's.
#
# --base-commit <rev> is the negative control, and an empty <rev> is refused with exit 2. The tree
# of <rev> is taken with `git archive` into a directory of the run's own under TMPDIR (removed on
# any exit), this checkout's driver file is laid over it, and the same run is made there: the
# driver is built from that tree. The driver names no Go symbol the base lacks — it reads the
# daemon's lines by their text and the claim through the operator's claim listing — so it builds
# there. The control passes when that run fails and each step but the last fails at its own
# assertion, with the words the record of that assertion must hold: the newer task during the
# send at replaced-during-send (the newer task answered 200 and the pending task), the hold at
# held-line (the lost line and one failed send), the turn that settles the task at
# hold-end-result alone (no hold-end line, the task having settled), the turn that never starts at
# sent-at-run-end (a prompt frame at the run's end, before any get_state) and the late busy
# refusal at hold-end-refusal (no hold-end line within the step's wait); and when the lost
# connection passes there too. It reads the base run's proof.log for the `FAIL` lines and the
# `ASSERTION` records alone, both the driver's own, and no `go test` text. A proof.log an earlier
# run left in PARKED_PROMPT_EVIDENCE_DIR is removed before the base run, so only that run's steps
# are read. Its last line is `parked prompt negative control: PASS|FAIL …` with the base run's
# evidence directory.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
base_commit=''
base_given=false
while [ $# -gt 0 ]; do
  case "$1" in
    --base-commit)
      if [ $# -lt 2 ]; then
        echo "FAIL setup: --base-commit takes the commit the negative control's tree is taken from" >&2
        exit 2
      fi
      base_commit=$2
      base_given=true
      shift 2
      ;;
    --base-commit=*)
      base_commit=${1#--base-commit=}
      base_given=true
      shift
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --base-commit <rev> alone" >&2
      exit 2
      ;;
  esac
done
if [ "$base_given" = true ] && [ -z "$base_commit" ]; then
  echo "FAIL setup: --base-commit was given an empty commit; it takes the commit the negative control's tree is taken from" >&2
  exit 2
fi
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

test_name=TestParkedPromptLive
driver_file=packages/daemon/internal/daemon/parked_prompt_live_test.go

# The steps the base must fail, each as `<step>|<assertion>|<words>`: the assertion it must fail
# at, which its `FAIL <step> at <assertion>` line names, and words the driver's record of that
# assertion, `ASSERTION <step>|<assertion>|<record's words>`, must hold.
base_failures=(
  'the newer task during the send|replaced-during-send|the newer task was answered 200, and the pending task is the newer task'
  'the hold|held-line|the log holds no held line and one lost line, and the pending task counts sendFailures 1'
  'the turn that settles the task|hold-end-result|the log holds no hold-end line for delivery'
  'the turn that never starts|sent-at-run-end|a prompt frame of the task came before any get_state question'
  'the late busy refusal|hold-end-refusal|no hold-end line with the end refusal came within'
)

# The step the base must pass: the head keeps today's path there.
base_passes='the lost connection'

# The negative control's own state, global because its EXIT trap reads it.
base_work=''
base_evidence=''

# control_cleanup prints the negative control's last line through lib/run-verdict.sh, which
# lib/live-daemon-proof.sh sources: PASS only for a control that reached run_end, negative_control's
# last statement, once every step failed or passed where it must. A control a signal ended reads
# FAIL, never the control biting.
control_cleanup() {
  local status=$?
  [ -z "$base_work" ] || rm -rf "$base_work"
  run_verdict "$status" \
    "parked prompt negative control: PASS in $((SECONDS - started))s (evidence: $base_evidence)" \
    "parked prompt negative control: FAIL at $check after $((SECONDS - started))s (evidence: $base_evidence)"
}

# outcome_line is the step's own outcome line in the base run's proof.log, `ok <step> (` or
# `FAIL <step> at `, whichever the first argument names.
outcome_line() {
  awk -v want="$1 $2" 'index($0, want) == 1 { print; exit }' "$base_evidence/proof.log"
}

# assertion_record is the words of the driver's record of the step's assertion in the base run's
# proof.log, `ASSERTION <step>|<assertion>|<words>`: what follows the second bar.
assertion_record() {
  awk -v want="ASSERTION $1|$2|" 'index($0, want) == 1 { print substr($0, length(want) + 1); exit }' "$base_evidence/proof.log"
}

# negative_control makes the run over the base tree in a subshell of its own — live_daemon_proof
# ends the shell it runs in, and its EXIT trap and its end mark are that subshell's — and then reads
# the base run's proof.log for each step's own outcome.
negative_control() {
  local base_sha status expected step assertion words line failed_at record tool db_host
  started=$SECONDS
  base_evidence=${PARKED_PROMPT_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-parked-prompt-base-evidence.XXXXXXXX")}
  mkdir -p "$base_evidence"
  trap control_cleanup EXIT
  transcript_to "$base_evidence/negative-control.log"

  begin base-tree
  # The base run's own prerequisites read the DSN too, but only after the archive below; a DSN it
  # would refuse is refused here first, with the same guard and the same exit 2.
  [ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
    refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon migrates and runs on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
  for tool in git tar python3; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  # require_loopback_dsn in lib/loopback-dsn.sh says why a caller of the loopback guard clears
  # these three, and why the call comes after the tool check above. The call names the variable
  # and not its value (require_loopback_env), so a run under `bash -x` traces no DSN.
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE
  require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops a database there" ||
    refuse "$db_host"
  base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null) ||
    refuse "--base-commit '$base_commit' names no commit of this repository"
  base_work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-parked-prompt-base.XXXXXXXX")
  git -C "$root" archive "$base_sha" | tar -x -C "$base_work" ||
    fail "could not take the tree of $base_sha"
  cp "$root/$driver_file" "$base_work/$driver_file" ||
    fail "could not lay $driver_file over the tree of $base_sha"
  note "the tree of $base_sha in $base_work, with this checkout's $driver_file laid over it"
  pass

  # The evidence directory may be one an earlier run used: its proof.log would answer for steps
  # this run never reached.
  rm -f "$base_evidence/proof.log"
  set +e
  (
    set -e
    root=$base_work
    live_daemon_proof "parked prompt at ${base_sha:0:12}" parked-prompt-base "$test_name" "$base_evidence"
  )
  status=$?
  set -e
  # A refusal of the caller's input inside the base run is this script's refusal too, not a
  # failure of the base; the refusal's own line is in the base run's transcript.
  if [ "$status" -eq 2 ]; then
    check=base-run
    exit 2
  fi

  begin negative-control
  [ "$status" -ne 0 ] || fail "the run over $base_sha passed every step, so this proof tells it from this checkout in nothing"
  grep -qxF "== $base_passes" "$base_evidence/proof.log" 2>/dev/null ||
    fail "the run over $base_sha reached no last step: it failed before its proof; see $base_evidence/transcript.log"
  for expected in "${base_failures[@]}"; do
    IFS='|' read -r step assertion words <<<"$expected"
    line=$(outcome_line FAIL "$step at ")
    [ -n "$line" ] || fail "$step passed over $base_sha; it was to fail at $assertion"
    failed_at=${line#"FAIL $step at "}
    failed_at=${failed_at% (*}
    [ "$failed_at" = "$assertion" ] || fail "$step failed over $base_sha elsewhere than at $assertion: $line"
    record=$(assertion_record "$step" "$assertion")
    case "$record" in
      *"$words"*) ;;
      *) fail "$step failed over $base_sha at $assertion, but its record does not say '$words': ${record:-no ASSERTION record of it}" ;;
    esac
    note "$line"
    note "  ASSERTION $step|$assertion|$record"
  done
  line=$(outcome_line ok "$base_passes (")
  [ -n "$line" ] || fail "$base_passes did not pass over $base_sha: $(outcome_line FAIL "$base_passes at ")"
  note "$line"
  pass
  run_end
}

if [ -z "$base_commit" ]; then
  live_daemon_proof 'parked prompt' parked-prompt "$test_name" "${PARKED_PROMPT_EVIDENCE_DIR:-}"
else
  negative_control
fi
