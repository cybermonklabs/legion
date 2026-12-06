# shellcheck shell=bash disable=SC2154 # root and the sw_ settings are the caller's (see below)
# What the behaviour drivers of dispatch://INFRA-6331's rebuilt-role checks do alike around the
# rig's run (lib/live-rig.sh): one-queue-trip.sh, stalled-work.sh, third-round.sh and one-provider.sh.
# Sourced, never run. Each driver is a Go live test on the scratch world
# (packages/daemon/internal/daemon/scratch_world_live_test.go), which reads its arm from
# LEGION_E2E_WORLD_ARM.
#
# The entry script sets `set -euo pipefail` and root, sources this file, and sets:
#
#   sw_name      the script's name without .sh, which names its evidence and work
#   sw_var       the prefix of its variables: <sw_var>_EVIDENCE_DIR and <sw_var>_PREBUILT
#   sw_pattern   the driver's -test.run
#   sw_arms      an associative array: each control's name and the line its run must fail at
#                ("FAIL <step> at <assertion>"); the check is `check` and needs no entry
#   sw_daemon    the controls whose driver is built from a scratch copy of the checkout carrying
#                one mutation of the daemon's code (scratch-world/mutate.mjs <control>), space
#                separated, "" for none
#   sw_reader    the controls of a fresh reader's read (the driver's judge), which keep the gateway's
#                key for that reader and run every pane on the stand-in, space separated; the run
#                refuses such a control with no key (exit 2)
#   sw_timeout   optional Go test timeout; defaults to live-rig.sh's 90m
#
# and calls scratch_world_main "$@" as its last command. It takes `--control <name>` or nothing.
#
# Each run exits 0 only when its expectation holds: the check passes every step of its driver, and
# a control's driver fails at the line its sw_arms entry names. The check runs on the model gateway
# where the run names a key (LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE, with
# LEGION_E2E_MODEL_BASE_URL), and on the driver's stand-in otherwise, which proves the run's
# plumbing and reads and never the check; every control runs every pane on the stand-in, so the
# run unsets the key for it.
#
# Prebuilt binaries: <sw_var>_PREBUILT, or the shared LIVE_RIG_PREBUILT, names a directory a build
# Job filled from this same checkout, as controller-scratch.sh takes one: driver, legion, dispatch,
# envoy-listener and grants.json, and driver-<control> for each control of sw_daemon, the driver
# built from the mutated copy (scratch-world/mutate.mjs). The run then builds nothing in Go. A
# control of sw_daemon runs from a scratch copy of the checkout carrying its mutation, whose driver
# the run builds there when no build Job's directory is named.

# scratch_world_main ARGS runs the arm ARGS name.
scratch_world_main() {
  local arm=check
  while [ $# -gt 0 ]; do
    case $1 in
      --control)
        if [ -z "${2:-}" ] || [ -z "${sw_arms[${2:-}]+set}" ]; then
          echo "FAIL setup: --control takes one of ${!sw_arms[*]}, not '${2:-}'" >&2
          exit 2
        fi
        arm=$2
        shift 2
        ;;
      *)
        echo "FAIL setup: unknown argument '$1': $sw_name.sh takes --control <name> or nothing" >&2
        exit 2
        ;;
    esac
  done
  local evidence_var=${sw_var}_EVIDENCE_DIR prebuilt_var=${sw_var}_PREBUILT
  local evidence=${!evidence_var:-}
  [ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/$sw_name-$arm-evidence.XXXXXXXX")
  mkdir -p "$evidence"
  local prebuilt=${!prebuilt_var:-${LIVE_RIG_PREBUILT:-}}
  local daemon_mutation=no
  [[ " ${sw_daemon:-} " != *" $arm "* ]] || daemon_mutation=yes
  sw_kit=$(mktemp -d "${TMPDIR:-/tmp}/$sw_name-kit.XXXXXXXX")
  sw_copy=''
  trap scratch_world_finish EXIT
  sw_log=$evidence/run.log
  local started_at
  started_at=$(date +%s)
  if [ -n "$prebuilt" ]; then
    local driver=driver
    [ "$daemon_mutation" = no ] || driver=driver-$arm
    for name in "$driver" legion dispatch envoy-listener grants.json; do
      [ -s "$prebuilt/$name" ] || scratch_world_die "$prebuilt_var or LIVE_RIG_PREBUILT names $prebuilt, which holds no $name" 2
    done
    # lib/live-rig.sh takes the driver from LIVE_RIG_PREBUILT/driver: the arm's own, in a kit of
    # links to the rest.
    mkdir -p "$sw_kit/prebuilt"
    for name in legion dispatch envoy-listener grants.json; do
      ln -s "$prebuilt/$name" "$sw_kit/prebuilt/$name"
    done
    ln -s "$prebuilt/$driver" "$sw_kit/prebuilt/driver"
    prebuilt=$sw_kit/prebuilt
  fi
  scratch_world_say "arm $arm; evidence $evidence; head $(git -C "$root" rev-parse HEAD 2>/dev/null || echo unknown); prebuilt ${prebuilt:-none}"
  # shellcheck source-path=SCRIPTDIR source=controller-rig.sh
  . "$root/scripts/e2e/lib/controller-rig.sh"
  # controller_rig_omp_binary reports through the entry script's `say`.
  say() { scratch_world_say "$@"; }
  controller_rig_omp_binary

  local run_root=$root
  if [ "$daemon_mutation" = yes ]; then
    # The control's checkout: a scratch copy of this one (its files as they stand, with no
    # node_modules and no version-control directory) carrying the control's one mutation. The run
    # builds the control's driver there, or takes the build Job's driver-<control>, built from a
    # copy carrying the same mutation; either way a driver that reads its checkout's files reads the
    # mutated ones.
    sw_copy=$sw_kit/copy
    mkdir -p "$sw_copy"
    (cd "$root" && tar --exclude=./node_modules --exclude='*/node_modules' --exclude=./.git --exclude=./.jj -cf - .) |
      tar -C "$sw_copy" -xf - || scratch_world_die "could not make the scratch copy"
    (cd "$sw_copy" && bun install --frozen-lockfile) >>"$sw_log" 2>&1 || scratch_world_die "bun install in the scratch copy failed"
    bun "$root/scripts/e2e/scratch-world/mutate.mjs" "$sw_copy" "$arm" | tee -a "$sw_log" || scratch_world_die "the $arm mutation did not apply"
    diff -ru "$root/packages" "$sw_copy/packages" -x node_modules >"$evidence/mutation.diff" || true
    scratch_world_say "the scratch copy $sw_copy carries the $arm mutation ($(grep -c '^[-+][^-+]' "$evidence/mutation.diff") changed lines; $evidence/mutation.diff)"
    run_root=$sw_copy
    [ -z "$prebuilt" ] || scratch_world_say "the $arm control's driver is $prebuilt_var's driver-$arm, built from a copy carrying scratch-world/mutate.mjs $arm"
  fi

  local expect=pass model=either
  local reader=no
  [[ " ${sw_reader:-} " != *" $arm "* ]] || reader=yes
  if [ "$arm" != check ]; then
    expect=fail model=standin
    if [ "$reader" = yes ]; then
      # A control of a fresh reader's read takes the gateway's reader: a scripted reader could only
      # echo the verdict the driver scripted for it. Its panes run on the stand-in all the same.
      [ -n "${LEGION_E2E_MODEL_KEY_COMMAND:-}${LEGION_E2E_MODEL_KEY_FILE:-}" ] ||
        scratch_world_die "the control $arm is a control of a fresh reader's read and needs the gateway's reader: set LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE, and LEGION_E2E_MODEL_BASE_URL" 2
      model=gateway
    fi
  fi
  local status=0
  (
    controller_rig_unset_session
    if [ "$arm" != check ] && [ "$reader" = no ]; then
      unset LEGION_E2E_MODEL_KEY_COMMAND LEGION_E2E_MODEL_KEY_FILE
    fi
    export GOMAXPROCS=${GOMAXPROCS:-2} GOFLAGS=${GOFLAGS:--p=1}
    export LEGION_E2E_WORLD_ARM=$arm
    export LIVE_RIG_TEST_TIMEOUT=${sw_timeout:-${LIVE_RIG_TEST_TIMEOUT:-90m}}
    if [ -n "$prebuilt" ]; then
      export LIVE_RIG_PREBUILT=$prebuilt LEGION_E2E_LEGION_BINARY=$prebuilt/legion LEGION_E2E_PREBUILT_ENVOY=$prebuilt
      export LEGION_E2E_CHECKOUT_ROOT=$run_root LEGION_E2E_NATS_BIN=${LEGION_E2E_NATS_BIN:-$(command -v nats-server)}
    fi
    # lib/live-daemon-proof.sh, which lib/live-rig.sh sources, empties `evidence` as it loads.
    root=$run_root rig_evidence=$evidence
    export LEGION_E2E_REPO_ROOT=$run_root
    # shellcheck source-path=SCRIPTDIR source=live-rig.sh
    . "$root/scripts/e2e/lib/live-rig.sh"
    live_rig_proof "$sw_name $arm" "$sw_name-$arm" "$sw_pattern" "$rig_evidence" "$expect" "$model"
  ) || status=$?
  scratch_world_say "the rig's run exited $status (its transcript: $evidence/transcript.log)"
  local steps
  steps=$(grep -E '^(ok|FAIL) [a-z0-9-]+ ' "$evidence/proof.log" 2>/dev/null || true)
  scratch_world_say "the driver's steps: ${steps//$'\n'/; }"
  if [ "$arm" != check ]; then
    local want=${sw_arms[$arm]}
    if grep -qF -- "$want (" "$evidence/proof.log" 2>/dev/null; then
      scratch_world_say "PASS ($arm): the run failed where the control must: $(grep -F -- "$want (" "$evidence/proof.log" | head -1)"
      exit 0
    fi
    scratch_world_die "the control $arm did not fail where it must: no line \"$want\" in $evidence/proof.log"
  fi
  [ "$status" -eq 0 ] || scratch_world_die "the rig's run failed ($status); see $evidence/proof.log" "$status"
  scratch_world_say "PASS (check) in $(($(date +%s) - started_at))s; evidence $evidence"
}

scratch_world_finish() {
  local status=$?
  [ -z "${sw_kit:-}" ] || rm -rf "$sw_kit"
  exit "$status"
}

scratch_world_say() { echo "$sw_name: $*" | tee -a "$sw_log"; }

scratch_world_die() {
  scratch_world_say "FAIL $1"
  exit "${2:-1}"
}
