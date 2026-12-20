#!/usr/bin/env bash
# A claim's current process takes its worker stream from an older process, which is told to stop.
# The driver, packages/daemon/internal/daemon/lockout_live_test.go, runs the whole daemon on the
# rig (packages/daemon/internal/daemon/RIG.md), three real Oh My Pi implementers and the daemon's
# controller, each under legion worker-shim, on the model gateway:
#   step1  A reported gone while running: shutdown at B's first hello, A ends within its grace,
#          B binds after A closes and answers get_state, A's stale close causes no process probe.
#   step2  C with B's token is refused, sent nothing and stays running; B's registration stays.
#   step3  stubborn A2 holds the stream for ten minutes: A2's reported end charges one launch
#          failure before the newer's first hello, and none after it; no newer generation,
#          the registration deadline held, one fleet alert at five minutes, no controller notice.
#   step4  A2's redials held and connection cut: newer binds; released A2 is refused as stale,
#          receives shutdown before closing and ends within its grace; newer stays bound.
#   step5  the same lock-out with a daemon restart between cut and release: newer binds after
#          restart, A3 is refused as stale and stopped, with no unknown-boot-token refusal.
#   step6  a never-minted token: at least three refusals within twenty seconds, nothing sent,
#          shim still running.
#
# Needs Linux, go, git, jj 0.38 or later, awk, tar, python3 and bun, after bun install
# --frozen-lockfile; the pinned Oh My Pi at LEGION_OMP_PATH; a loopback PostgreSQL at
# LEGION_TEST_PG_DSN; the model gateway at LEGION_E2E_MODEL_BASE_URL (else ANTHROPIC_BASE_URL)
# and its key via LEGION_E2E_MODEL_KEY_FILE or LEGION_E2E_MODEL_KEY_COMMAND. No container or tmux.
# LOCKOUT_GENERATIONS_EVIDENCE_DIR names the kept evidence directory, default a fresh one under
# TMPDIR. lib/live-rig.sh describes the remaining inputs and the checks around the proof.
#
# --base-commit <rev> makes a temporary worktree with this checkout's rig and driver laid over
# the base's production code and plugins, and runs step 1 alone, then step 5 alone, each on a rig
# of its own. The control passes only if each step fails at stop-frame: step 1 saying both "got no
# stop frame" and "already bound to a live stream", through its ninety-second window or until A's
# connection ends; step 5 saying that after the daemon restart A3's redials were refused
# "unknown boot token" and A3 was still running. Evidence is kept and named.
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
base_commit=''
base_given=false
while [ $# -gt 0 ]; do
  case "$1" in
    --base-commit)
      [ $# -ge 2 ] || { echo "usage: $0 [--base-commit <rev>]" >&2; exit 2; }
      base_commit=$2
      base_given=true
      shift 2
      ;;
    *) echo "usage: $0 [--base-commit <rev>]" >&2; exit 2 ;;
  esac
done
if [ "$base_given" = true ] && [ -z "$base_commit" ]; then
  echo "--base-commit names no commit" >&2
  exit 2
fi
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

test_name=TestTheCurrentProcessWinsItsWorkerStreamLive
step1='step1-the-older-process-is-told-to-stop-and-the-newer-binds'
step5='step5-after-a-daemon-restart-the-older-process-is-still-refused-and-told'
rig_files=(
  "$root"/packages/daemon/internal/testenvoy
  "$root"/packages/daemon/internal/daemon/rig_*_test.go
  "$root"/packages/daemon/internal/daemon/localruntime_live_test.go
  "$root"/packages/daemon/internal/daemon/lockout_live_test.go
  "$root"/packages/daemon/internal/daemon/testdata/rig
  "$root"/scripts/e2e/lib/live-rig-grants.go
)
base_work=''
base_tree=''
base_evidence=''

control_cleanup() {
  local status=$?
  if [ -n "$base_tree" ]; then
    git -C "$root" worktree remove --force "$base_tree" >/dev/null 2>&1 || status=1
  fi
  [ -z "$base_work" ] || rm -rf "$base_work"
  run_verdict "$status" \
    "lockout generations negative control: PASS in $((SECONDS - started))s (evidence: $base_evidence)" \
    "lockout generations negative control: FAIL at $check after $((SECONDS - started))s (evidence: $base_evidence)"
}

# stop_frame_failure STEP LABEL LOG holds that STEP failed at its stop frame in LOG, and sets
# stop_line to its outcome line and stop_detail to its stop-frame sentence.
stop_frame_failure() {
  local step=$1 label=$2 log=$3
  grep -q "^== $step\$" "$log" 2>/dev/null ||
    fail "the run over $base_sha reached no $label; see $(dirname "$log")/transcript.log"
  stop_line=$(grep -m1 -E "^(ok|FAIL) $step( |$)" "$log") ||
    fail "$label over $base_sha came to no outcome; see $log"
  case "$stop_line" in
    "FAIL $step at stop-frame ("*) ;;
    "ok $step "*) fail "$label passed over $base_sha, so the control did not distinguish the base" ;;
    *) fail "$label failed over $base_sha elsewhere than at its stop frame: $stop_line" ;;
  esac
  stop_detail=$(grep -m1 -E 'lockout_live_test\.go:[0-9]+: stop-frame: ' "$log") ||
    fail "$label's failure carries no stop-frame sentence; see $log"
  note "$stop_line"
  note "${stop_detail#"${stop_detail%%[![:space:]]*}"}"
}

negative_control() {
  local base_sha file
  started=$SECONDS
  base_evidence=${LOCKOUT_GENERATIONS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-lockout-generations-base-evidence.XXXXXXXX")}
  mkdir -p "$base_evidence"
  trap control_cleanup EXIT
  transcript_to "$base_evidence/negative-control.log"

  begin base-tree
  base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null) ||
    refuse "--base-commit '$base_commit' names no commit of this repository"
  base_work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-lockout-generations-base.XXXXXXXX")
  base_tree=$base_work/tree
  git -C "$root" worktree add --detach "$base_tree" "$base_sha" >"$base_evidence/base-tree.log" 2>&1 ||
    fail "could not make a worktree of $base_sha; see $base_evidence/base-tree.log"
  for file in "${rig_files[@]}"; do
    file=${file#"$root/"}
    rm -rf "${base_tree:?}/$file"
    mkdir -p "$(dirname "$base_tree/$file")"
    cp -R "$root/$file" "$base_tree/$file" || fail "could not lay $file over the tree of $base_sha"
  done
  (cd "$base_tree" && bun install --frozen-lockfile) >>"$base_evidence/base-tree.log" 2>&1 ||
    fail "bun install in the tree of $base_sha failed; see $base_evidence/base-tree.log"
  note "worktree $base_sha in $base_tree, with this checkout's rig and driver: ${rig_files[*]}"
  pass

  base_proof "$step1" lockout-generations-base "$base_evidence"
  begin negative-control
  stop_frame_failure "$step1" 'step 1' "$base_evidence/proof.log"
  case "$stop_detail" in
    *"got no stop frame"*"already bound to a live stream"*"until A's connection ended at"*) ;;
    *"got no stop frame"*"already bound to a live stream"*"through the window, and A's connection had not ended"*) ;;
    *) fail "step 1's stop-frame sentence does not describe the expected lock-out: $stop_detail" ;;
  esac
  pass

  mkdir -p "$base_evidence/step5"
  base_proof "$step5" lockout-generations-base-step5 "$base_evidence/step5"
  begin negative-control-step5
  stop_frame_failure "$step5" 'step 5' "$base_evidence/step5/proof.log"
  case "$stop_detail" in
    *"got no stop frame"*"redials were refused \`unknown boot token\`"*"A3 was still running at the window's end"*) ;;
    *) fail "step 5's stop-frame sentence does not describe the expected restart: $stop_detail" ;;
  esac
  pass
  run_end
}

# base_proof STEP SLUG EVIDENCE runs STEP alone over the base tree, ending the control where the
# run itself failed.
base_proof() {
  local step=$1 slug=$2 evidence=$3 status
  set +e
  (
    set -e
    root=$base_tree
    live_rig_proof "lockout generations at ${base_sha:0:12}" "$slug" "^$test_name\$/^$step\$" "$evidence" fail gateway
  )
  status=$?
  set -e
  if [ "$status" -ne 0 ]; then
    check='base-run'
    exit "$status"
  fi
}

if [ -z "$base_commit" ]; then
  live_rig_proof 'lockout generations' lockout-generations "^TestTheCurrentProcessWinsItsWorkerStreamLive\$" "${LOCKOUT_GENERATIONS_EVIDENCE_DIR:-}" pass gateway
else
  negative_control
fi
