# shellcheck shell=bash disable=SC2154 # root and the sw_ settings are the caller's (see below)
# What one-provider.sh, the driver of dispatch://INFRA-6331's check c-one-provider, does around the
# rig's run (lib/live-rig.sh). Sourced, never run. The driver is a Go live test on the rig
# (packages/daemon/internal/daemon/one_provider_live_test.go), which reads its arm from
# LEGION_E2E_WORLD_ARM.
#
# The entry script sets `set -euo pipefail` and root, sources this file, and sets:
#
#   sw_name      the script's name without .sh, which names its evidence and work
#   sw_var       the prefix of its variables: <sw_var>_EVIDENCE_DIR and <sw_var>_PREBUILT
#   sw_pattern   the driver's -test.run
#   sw_daemon    the controls, space separated: each one's driver is built from a scratch copy of
#                the checkout carrying one mutation of the daemon's code (scratch-world/mutate.mjs
#                <control>)
#
# and calls scratch_world_main "$@" as its last command. It takes `--control <name>` or nothing.
#
# Each run captures what no model reads: the person or agent who runs the check reads it. The
# check's run captures it from this checkout, and a control's run from its mutated copy. A run
# exits 0 when its driver passed every step, and its last line says CAPTURED, never PASS. The
# driver runs no pane on a model, so the run unsets any model key it is given.
#
# Prebuilt binaries: <sw_var>_PREBUILT, or the shared LIVE_RIG_PREBUILT, names a directory a build
# Job filled from this same checkout: driver, legion, dispatch, envoy-listener and grants.json, and
# driver-<control> for each control, the driver built from the mutated copy
# (scratch-world/mutate.mjs). The run then builds nothing in Go. A control runs from a scratch copy
# of the checkout carrying its mutation, whose driver the run builds there when no build Job's
# directory is named.

# scratch_world_main ARGS runs the arm ARGS name.
scratch_world_main() {
  local arm=check
  while [ $# -gt 0 ]; do
    case $1 in
      --control)
        if [ -z "${2:-}" ] || [[ " ${sw_daemon} " != *" $2 "* ]]; then
          echo "FAIL setup: --control takes one of ${sw_daemon}, not '${2:-}'" >&2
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
  sw_kit=$(mktemp -d "${TMPDIR:-/tmp}/$sw_name-kit.XXXXXXXX")
  sw_copy=''
  trap scratch_world_finish EXIT
  sw_log=$evidence/run.log
  local started_at
  started_at=$(date +%s)
  if [ -n "$prebuilt" ]; then
    local driver=driver
    [ "$arm" = check ] || driver=driver-$arm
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
  if [ "$arm" != check ]; then
    # The control's checkout: a scratch copy of this one (its files as they stand, with no
    # node_modules and no version-control directory) carrying the control's one mutation. The run
    # builds the control's driver there, or takes the build Job's driver-<control>, built from a
    # copy carrying the same mutation; either way a driver that reads its checkout's files reads the
    # mutated ones.
    sw_copy=$sw_kit/copy
    controller_rig_scratch_copy "$sw_copy" || scratch_world_die "could not make the scratch copy"
    (cd "$sw_copy" && bun install --frozen-lockfile) >>"$sw_log" 2>&1 || scratch_world_die "bun install in the scratch copy failed"
    bun "$root/scripts/e2e/scratch-world/mutate.mjs" "$sw_copy" "$arm" | tee -a "$sw_log" || scratch_world_die "the $arm mutation did not apply"
    diff -ru "$root/packages" "$sw_copy/packages" -x node_modules >"$evidence/mutation.diff" || true
    scratch_world_say "the scratch copy $sw_copy carries the $arm mutation ($(grep -c '^[-+][^-+]' "$evidence/mutation.diff") changed lines; $evidence/mutation.diff)"
    run_root=$sw_copy
    [ -z "$prebuilt" ] || scratch_world_say "the $arm control's driver is $prebuilt_var's driver-$arm, built from a copy carrying scratch-world/mutate.mjs $arm"
  fi

  local status=0
  (
    controller_rig_unset_session
    unset LEGION_E2E_MODEL_KEY_COMMAND LEGION_E2E_MODEL_KEY_FILE
    export GOMAXPROCS=${GOMAXPROCS:-2} GOFLAGS=${GOFLAGS:--p=1}
    export LEGION_E2E_WORLD_ARM=$arm
    export LIVE_RIG_TEST_TIMEOUT=${LIVE_RIG_TEST_TIMEOUT:-90m}
    controller_rig_prebuilt "$prebuilt" "$run_root"
    # lib/live-daemon-proof.sh, which lib/live-rig.sh sources, empties `evidence` as it loads.
    root=$run_root rig_evidence=$evidence
    export LEGION_E2E_REPO_ROOT=$run_root
    # shellcheck source-path=SCRIPTDIR source=live-rig.sh
    . "$root/scripts/e2e/lib/live-rig.sh"
    live_rig_proof "$sw_name $arm capture" "$sw_name-$arm" "$sw_pattern" "$rig_evidence" pass standin
  ) || status=$?
  scratch_world_say "the rig's run exited $status (its transcript: $evidence/transcript.log)"
  local steps
  steps=$(grep -E '^(ok|FAIL) [a-z0-9-]+ ' "$evidence/proof.log" 2>/dev/null || true)
  scratch_world_say "the driver's steps: ${steps//$'\n'/; }"
  [ "$status" -eq 0 ] || scratch_world_die "the rig's run failed ($status); see $evidence/proof.log" "$status"
  scratch_world_say "CAPTURED ($arm) in $(($(date +%s) - started_at))s: the kept lines and report.json are in $evidence, for the person or agent who runs the check to read; no model read them"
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
